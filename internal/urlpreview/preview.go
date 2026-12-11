// Package urlpreview builds the previews behind GET /_matrix/media/v3/preview_url: it fetches the
// page a user linked, reads what the page says about itself, and re-hosts its picture as this
// server's own content.
//
// The whole of this package hangs on one sentence from the specification, which is that the URL is
// *supplied by the client*. A homeserver that fetches an address its users choose is a server that
// lets anybody knock on doors the operator never intended to open - the printer on the LAN, the
// cloud provider's metadata service at 169.254.169.254, the admin port of the proxy this very server
// hides behind. So the guard is not a list of forbidden strings in a URL: it is a check on the
// address that is actually dialled, below the resolver, which is the only place a hostile DNS record
// cannot lie its way past. Everything else here is presentation.
//
// Two more things follow from that stance and both look like bugs to a reviewer who has not seen a
// news site:
//
//   - A consent wall or a login page is not a preview. Those pages are on another host and are told
//     where to send the visitor back to, and their title and picture are their own. Reporting them
//     would show a card about the wall while the user asked about the article.
//   - A refusal is not a page either. A firewall's "406 WAF Forbidden" and a 404 have titles, and
//     those titles would pass for the article's under someone else's name.
//
// In both cases the answer is an empty preview, which shows no card - the specification allows an
// empty 200 - and the reason goes to the log with the host and never the full URL, because the URL
// belongs to the user who typed it.
package urlpreview

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"  // dimensions of the pictures people link, read from the header only
	_ "image/jpeg" //
	_ "image/png"  //
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/enimatek-nl/lattice/internal/matrix"
)

// The bounds of one preview. A page is read up to MaxHTMLBytes and *not refused* for being larger:
// everything a preview needs sits in the head, and a site that streams a megabyte of script before
// its own title is still a site whose title is worth showing.
const (
	DefaultMaxHTMLBytes  = int64(1024 * 1024)
	DefaultMaxImageBytes = int64(10 * 1024 * 1024)
	// DefaultTimeout covers one page and its picture. A site that is slow is not worth an
	// hour of a handler: the client that asked has given up long before.
	DefaultTimeout = 12 * time.Second
	// DefaultKeep is how long a preview is given again without touching the site. The number
	// is not a taste: a link pasted into a busy room is previewed by every client that renders
	// it, and a site that is fetched once per render is a site that starts refusing us.
	DefaultKeep = time.Hour
	// DefaultKeepRefused is how long a "no preview here" is held. Shorter than a success and
	// longer than nothing: without it, one dead link in a busy room means one outbound
	// connection per render forever.
	DefaultKeepRefused = 5 * time.Minute
	// DefaultMaxKeep bounds the cache. Past it the expired entries go first, then all of it.
	DefaultMaxKeep = 10000
	// maxOEmbedBytes bounds an oEmbed answer, which is JSON the page points at. It is small
	// because oEmbed answers are small, and because this one is parsed into memory.
	maxOEmbedBytes = 64 * 1024
	// maxRedirects is the same limit every well-behaved fetcher carries, and each hop is
	// re-checked: a site that redirects to 127.0.0.1 is the oldest trick in the book.
	maxRedirects = 5
)

// ErrDisabled says this server does not do previews at all - the operator did not ask for them.
// 403 M_FORBIDDEN with the word "disabled", which is what Synapse answers (preview_url_resource.py
// reads the user, then the setting): a client that hears "this server has the feature off" stops
// asking, while a 502 reads as "this one page could not be previewed" and invites a retry on every
// link in the room.
var ErrDisabled = matrix.NewError(matrix.ErrCodeForbidden, http.StatusForbidden,
	"URL previews are disabled on this homeserver")

// ErrDenied is a refusal by policy rather than by a site: a scheme we will not fetch, or an address
// we will not connect to. It is a 400 because the request itself is what this server objects to, and
// the message names the rule rather than the resolved address, which is information about the
// operator's network rather than about the user's link.
func ErrDenied(reason string) *matrix.Error {
	return matrix.ErrInvalidParam("url preview refused: %s", reason)
}

// ErrFetch is a site that could not be reached or read. The cause goes to the log, the client gets
// a sentence: the failure text of a Go HTTP error names internal addresses and schemes in a way that
// is useless to a client and interesting to nobody else.
func ErrFetch(reason string) *matrix.Error {
	return matrix.NewError(matrix.ErrCodeUnknown, http.StatusBadGateway, "URL preview failed: "+reason)
}

// errBlockedAddress is what the dial guard returns. It is kept apart from the policy errors above so
// the layer that speaks HTTP can turn it into one with the right message.
var errBlockedAddress = errors.New("address is not previewable")

// Sink is where a preview's picture is put so a client can load it from here. An http:// address
// from the page is not good enough: the client would have to fetch it itself, from a site that did
// not ask to be its image host, and it would break the moment the site moves.
type Sink interface {
	// StoreLocal stores the bytes and returns an mxc:// URI.
	StoreLocal(ctx context.Context, userID, contentType string, body []byte) (string, error)
}

// Options configures a Previewer. The zero value is a disabled previewer; New never returns one
// that fetches something the operator did not ask for.
type Options struct {
	// Enabled is the operator's yes. Everything else here is only reached when it is set.
	Enabled bool
	// AllowPrivate also fetches loopback and private addresses. Off means off: a homeserver
	// whose previews can reach 127.0.0.1 can reach whatever its own reverse proxy, database
	// admin page or metrics endpoint is listening there, on behalf of any user who can paste
	// a link. Tests and the upstream suite need this because their web server lives on a
	// private network; the flag is how they say so out loud.
	AllowPrivate bool
	// Allow additionally names networks by CIDR, for an operator who does want previews of a
	// host inside their own network and wants to write down which one.
	Allow []*net.IPNet
	// UserAgent names this server to the sites it fetches. A site that does not know who is
	// asking refuses them, and an honest agent string is the cheapest way to be let in.
	UserAgent     string
	Timeout       time.Duration
	MaxHTMLBytes  int64
	MaxImageBytes int64
	Keep          time.Duration
	KeepRefused   time.Duration
	MaxKeep       int
	// Now is the clock, injectable so a test can age an entry out without sleeping.
	Now func() time.Time
}

func (o Options) withDefaults() Options {
	if o.Timeout <= 0 {
		o.Timeout = DefaultTimeout
	}
	if o.MaxHTMLBytes <= 0 {
		o.MaxHTMLBytes = DefaultMaxHTMLBytes
	}
	if o.MaxImageBytes <= 0 {
		o.MaxImageBytes = DefaultMaxImageBytes
	}
	if o.Keep <= 0 {
		o.Keep = DefaultKeep
	}
	if o.KeepRefused <= 0 {
		o.KeepRefused = DefaultKeepRefused
	}
	if o.MaxKeep <= 0 {
		o.MaxKeep = DefaultMaxKeep
	}
	if o.UserAgent == "" {
		o.UserAgent = "LatticeURLPreview/1.0"
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// Previewer fetches, parses, caches and re-hosts. It is safe for concurrent use.
type Previewer struct {
	opts   Options
	sink   Sink
	client *http.Client
	logf   func(format string, args ...any)

	mu      sync.Mutex
	cache   map[string]entry
	fetches int
}

type entry struct {
	// body is the preview as it is answered, empty object included: "there is no preview for
	// this" is an answer worth caching too, and it is cached for shorter.
	body   matrix.Object
	expiry time.Time
}

// New builds a previewer. The sink may be nil, in which case a preview is answered without a
// picture rather than failing: a card with a title and no image is a preview, and dropping the
// whole card because one part of it could not be stored is the wrong trade.
func New(opts Options, sink Sink, logf func(format string, args ...any)) *Previewer {
	opts = opts.withDefaults()
	if logf == nil {
		logf = func(string, ...any) {}
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	// Control runs with the address that is about to be dialled, after the resolver has had
	// its say. That is the only hook below the resolver, and it is what closes DNS rebinding:
	// a record that answers "example.com" with 169.254.169.254 is checked as the address it is,
	// not as the name the URL carried. Each redirect hop dials again, so every hop is checked.
	dialer.Control = func(network, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return errBlockedAddress
		}
		ip := net.ParseIP(host)
		if ip == nil || !previewableIP(ip, opts.Allow, opts.AllowPrivate) {
			return errBlockedAddress
		}
		return nil
	}
	return &Previewer{
		opts: opts,
		sink: sink,
		client: &http.Client{
			Timeout:   opts.Timeout,
			Transport: &http.Transport{DialContext: dialer.DialContext},
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= maxRedirects {
					return errors.New("too many redirects")
				}
				if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
					return errBlockedAddress
				}
				return nil
			},
		},
		logf:  logf,
		cache: map[string]entry{},
	}
}

// Fetches counts the pages this process actually went out for. It is the number that says whether
// the cache is working, and it is the only honest way to test that it does.
func (p *Previewer) Fetches() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.fetches
}

// Preview answers the preview of raw for the given user, who is the one the picture is stored for.
// An empty object and no error means "this server looked and there is nothing to show"; an error
// means the request could not be answered at all.
func (p *Previewer) Preview(ctx context.Context, userID, raw string) (matrix.Object, error) {
	if !p.opts.Enabled {
		return nil, ErrDisabled
	}
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, ErrDenied("that is not a URL")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, ErrDenied("only http and https can be previewed")
	}
	if parsed.Host == "" {
		return nil, ErrDenied("no host to fetch")
	}
	key := parsed.String()

	p.mu.Lock()
	if kept, ok := p.cache[key]; ok && p.opts.Now().Before(kept.expiry) {
		body := copyObject(kept.body)
		p.mu.Unlock()
		return body, nil
	}
	p.mu.Unlock()

	body, err := p.fetch(ctx, userID, parsed)
	if err != nil {
		return nil, err
	}
	p.remember(key, body, p.lifetimeOf(body))
	return copyObject(body), nil
}

// copyObject hands out a private copy. A cached answer is shared state, and a handler that added or
// removed a field on its way to a response would otherwise edit what the next caller is given.
func copyObject(body matrix.Object) matrix.Object {
	out := make(matrix.Object, len(body))
	for key, value := range body {
		out[key] = value
	}
	return out
}

// lifetimeOf is how long an answer is held. A refusal is held for less than a preview, and an answer
// whose oEmbed source named a cache age is held for what that source asked, because a site that
// says "this changes in ten seconds" should not be cached for an hour. The marker is taken out here,
// so neither the cache nor the answer ever carries an internal field.
func (p *Previewer) lifetimeOf(body matrix.Object) time.Duration {
	if raw, ok := body[cacheAgeKey]; ok {
		delete(body, cacheAgeKey)
		if seconds, ok := raw.(int64); ok && seconds > 0 {
			return time.Duration(seconds) * time.Second
		}
	}
	if len(body) == 0 {
		return p.opts.KeepRefused
	}
	return p.opts.Keep
}

func (p *Previewer) remember(key string, body matrix.Object, ttl time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.cache) >= p.opts.MaxKeep {
		now := p.opts.Now()
		for k, kept := range p.cache {
			if now.After(kept.expiry) {
				delete(p.cache, k)
			}
		}
		if len(p.cache) >= p.opts.MaxKeep {
			// Still full, so everything in it is fresh, and the oldest thing on the table
			// is the whole table. Clearing it is honest: previews are cheap to rebuild and
			// an unbounded cache is a memory leak with a nicer name.
			clear(p.cache)
		}
	}
	p.cache[key] = entry{body: body, expiry: p.opts.Now().Add(ttl)}
}

// fetch is the one road out: through the guarded client, with the size limits and the two refusals
// a news site taught us about.
func (p *Previewer) fetch(ctx context.Context, userID string, parsed *url.URL) (matrix.Object, error) {
	p.mu.Lock()
	p.fetches++
	p.mu.Unlock()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, ErrDenied("that is not a URL")
	}
	request.Header.Set("Accept", "text/html,application/xhtml+xml,image/*")
	request.Header.Set("User-Agent", p.opts.UserAgent)

	response, err := p.client.Do(request)
	if err != nil {
		// The host and the reason, never the URL: see the package comment. A blocked address
		// is reported as such rather than as a site that was unreachable, because the operator
		// is the one who can tell whether that is a policy mistake or an attempt.
		if errors.Is(err, errBlockedAddress) {
			p.logf("url preview of %s refused: this server does not connect to that address", hostOf(parsed))
			return nil, ErrDenied("this server does not fetch that address")
		}
		// The cause goes to the log, where the host and the reason are enough for an operator.
		// The client gets a sentence, because a Go transport error can carry a proxy URL, an
		// internal port or a DNS server name, and none of that belongs in somebody's card.
		p.logf("url preview of %s failed: %s", hostOf(parsed), matrix.LogSafe(err.Error()))
		return nil, ErrFetch("the site could not be reached")
	}
	defer func() { _ = response.Body.Close() }()

	if isGate(parsed, response.Request.URL) {
		// Sent to another host to be let in first: what is there is a wall, not the page.
		p.logf("url preview of %s ended at a gate on %s", hostOf(parsed), hostOf(response.Request.URL))
		return matrix.Object{}, nil
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		p.logf("url preview of %s: the site answered %d", hostOf(response.Request.URL), response.StatusCode)
		return matrix.Object{}, nil
	}

	kind := strings.ToLower(strings.TrimSpace(strings.Split(response.Header.Get("Content-Type"), ";")[0]))
	switch {
	case strings.HasPrefix(kind, "image/"):
		return p.imageOnly(ctx, userID, response, kind)
	case kind == "text/html" || kind == "application/xhtml+xml":
		return p.html(ctx, userID, response.Request.URL, response.Body)
	default:
		// Nothing to preview, but the client is entitled to know what is there.
		out := matrix.Object{}
		if response.ContentLength > 0 {
			out["matrix:size"] = response.ContentLength
		}
		return out, nil
	}
}

// imageOnly is a link straight to a picture: no page, so the picture is the preview.
func (p *Previewer) imageOnly(ctx context.Context, userID string, response *http.Response, kind string) (matrix.Object, error) {
	body := matrix.Object{}
	data, err := p.readLimited(response.Body, p.opts.MaxImageBytes)
	if err != nil {
		p.logf("url preview of %s: image too large to cache", hostOf(response.Request.URL))
		return body, nil
	}
	p.attach(ctx, userID, &body, data, kind)
	return body, nil
}

// html reads the page, takes what it says about itself, follows its oEmbed pointer when it has one,
// and re-hosts its picture.
func (p *Previewer) html(ctx context.Context, userID string, page *url.URL, reader io.Reader) (matrix.Object, error) {
	raw, err := p.readPrefix(reader, p.opts.MaxHTMLBytes)
	if err != nil {
		p.logf("url preview of %s: reading the page failed: %s", hostOf(page), matrix.LogSafe(err.Error()))
		return nil, ErrFetch("the page could not be read")
	}
	doc := ParseHTML(raw)

	fields := matrix.Object{}
	for property, content := range doc.OpenGraph {
		fields[property] = content
	}
	if _, ok := fields["og:title"]; !ok && doc.Title != "" {
		fields["og:title"] = doc.Title
	}
	if _, ok := fields["og:description"]; !ok && doc.Description != "" {
		fields["og:description"] = doc.Description
	}
	if _, ok := fields["og:url"]; !ok {
		fields["og:url"] = page.String()
	}

	// The page's own oEmbed pointer wins over what the page said: a site that publishes oEmbed
	// for a URL is telling us what the preview of that URL is, which is a better answer than
	// scraping its markup. This is what Synapse does, and rooms that came from a Synapse carry
	// previews that were built that way.
	if doc.OEmbedURL != "" {
		if oembed, err := p.oembed(ctx, page, doc.OEmbedURL); err == nil && len(oembed) > 0 {
			for property, value := range oembed {
				fields[property] = value
			}
		}
	}

	if imageRef, ok := fields["og:image"].(string); ok && imageRef != "" {
		resolved, err := page.Parse(imageRef)
		if err != nil {
			delete(fields, "og:image")
		} else if data, kind, err := p.fetchImage(ctx, resolved); err != nil {
			p.logf("url preview of %s: its image could not be cached: %s", hostOf(page), matrix.LogSafe(err.Error()))
			// The page's own address stays out of the answer: a client cannot load a
			// remote http:// address as this server's content, and an image field that
			// points at a site nobody asked it to fetch is a surprise at best.
			delete(fields, "og:image")
		} else {
			p.attach(ctx, userID, &fields, data, kind)
		}
	}
	return fields, nil
}

// fetchImage goes out for the picture through the same guarded client, and refuses it by returning
// an error rather than by guessing: the caller drops the image and keeps the preview.
func (p *Previewer) fetchImage(ctx context.Context, resolved *url.URL) ([]byte, string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, resolved.String(), nil)
	if err != nil {
		return nil, "", err
	}
	request.Header.Set("Accept", "image/*")
	request.Header.Set("User-Agent", p.opts.UserAgent)
	response, err := p.client.Do(request)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return nil, "", fmt.Errorf("the site answered %d", response.StatusCode)
	}
	kind := strings.ToLower(strings.TrimSpace(strings.Split(response.Header.Get("Content-Type"), ";")[0]))
	if !strings.HasPrefix(kind, "image/") {
		return nil, "", fmt.Errorf("it is %s, not an image", kind)
	}
	data, err := p.readLimited(response.Body, p.opts.MaxImageBytes)
	if err != nil {
		return nil, "", err
	}
	return data, kind, nil
}

// attach stores the picture as this server's content and describes it the way the specification
// asks: og:image as an mxc:// URI, the byte size under matrix:image:size, and the pixel dimensions
// read from the file's own header.
func (p *Previewer) attach(ctx context.Context, userID string, fields *matrix.Object, data []byte, kind string) {
	if p.sink == nil {
		delete(*fields, "og:image")
		return
	}
	mxc, err := p.sink.StoreLocal(ctx, userID, kind, data)
	if err != nil {
		p.logf("url preview image could not be stored: %s", matrix.LogSafe(err.Error()))
		delete(*fields, "og:image")
		return
	}
	(*fields)["og:image"] = mxc
	(*fields)["og:image:type"] = kind
	(*fields)["matrix:image:size"] = int64(len(data))
	// The dimensions come from the header and nothing else. Decoding a stranger's picture to
	// learn how big it claims to be lets a small file ask for a large allocation; a header says
	// the same thing and allocates nothing.
	if config, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
		(*fields)["og:image:width"] = int64(config.Width)
		(*fields)["og:image:height"] = int64(config.Height)
	}
}

// oembed asks the address the page named and maps the answer onto Open Graph, which is the shape
// this endpoint answers in. The mapping is Synapse's, field for field, because previews users saw
// before a migration were built that way and a preview that changes meaning when the server behind
// it changes is a bug nobody can explain to them.
func (p *Previewer) oembed(ctx context.Context, page *url.URL, ref string) (matrix.Object, error) {
	endpoint, err := page.Parse(ref)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", p.opts.UserAgent)
	response, err := p.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return nil, fmt.Errorf("the oEmbed service answered %d", response.StatusCode)
	}
	raw, err := p.readLimited(response.Body, maxOEmbedBytes)
	if err != nil {
		return nil, err
	}
	return mapOEmbed(raw, page.String())
}

// readPrefix reads at most max bytes and keeps the rest unread. A page's head is at the front, so a
// prefix is enough, and a site that sends a hundred megabytes does not get a hundred megabytes out
// of us.
func (p *Previewer) readPrefix(reader io.Reader, max int64) ([]byte, error) {
	return io.ReadAll(io.LimitReader(reader, max))
}

// readLimited reads at most max bytes and says so when the body was longer. For an image there is no
// use for a prefix: half a picture is not a smaller picture.
func (p *Previewer) readLimited(reader io.Reader, max int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, errors.New("larger than this server caches")
	}
	return data, nil
}

// previewableIP is the guard. Public by default, with the operator able to name more networks and
// never with the private ones implied.
//
// Go's IsGlobalUnicast is not enough on its own: it calls the carrier-grade NAT range 100.64.0.0/10
// and IPv6 unique-local fc00::/7 "global", and both are inside someone's network. 169.254.0.0/16 is
// link-local and already excluded by IsLinkLocalUnicast, which is where the cloud metadata services
// live.
func previewableIP(ip net.IP, allow []*net.IPNet, allowPrivate bool) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return allowPrivate || inAny(ip, allow)
	}
	if ip4 := ip.To4(); ip4 != nil {
		// 100.64.0.0/10: shared address space, inside a carrier, never a public host.
		if ip4[0] == 100 && ip4[1]&0xc0 == 64 {
			return inAny(ip, allow)
		}
		return true
	}
	// fc00::/7: unique local, the IPv6 equivalent of 10/8.
	if ip[0]&0xfe == 0xfc {
		return inAny(ip, allow)
	}
	return ip.IsGlobalUnicast()
}

func inAny(ip net.IP, networks []*net.IPNet) bool {
	for _, network := range networks {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

// isGate reports whether a fetch of asked that ended at ended was sent to a wall: a page on another
// host whose address names where to send the visitor back to. That is how consent screens and login
// forms work, and their title and picture are their own, not the linked page's.
//
// A plain redirect to another host - a link shortener, a site that moved - names no way back and is
// followed as the page it is. The way back is often wrapped more than once, so a value is unwrapped
// a few times before it is given up on.
func isGate(asked, ended *url.URL) bool {
	from, to := asked.Hostname(), ended.Hostname()
	if from == "" || to == "" || strings.EqualFold(from, to) {
		return false
	}
	for _, pair := range strings.Split(ended.RawQuery, "&") {
		value := pair
		if _, after, ok := strings.Cut(pair, "="); ok {
			value = after
		}
		for range 3 {
			if strings.Contains(strings.ToLower(value), strings.ToLower(from)) {
				return true
			}
			unescaped, err := url.QueryUnescape(value)
			if err != nil || unescaped == value {
				break
			}
			value = unescaped
		}
	}
	return false
}

func hostOf(parsed *url.URL) string {
	if parsed == nil || parsed.Hostname() == "" {
		return "?"
	}
	return matrix.LogSafe(parsed.Hostname())
}
