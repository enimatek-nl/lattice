package compat

import (
	"bytes"
	"encoding/base64"
	"image"
	_ "image/png" // the fixture picture this test is built around
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/enimatek-nl/lattice/internal/api"
)

// previewPNG is a real 279x129 PNG in the same size Complement's TestUrlPreview asserts, so this
// file proves the same contract the upstream suite will. It is base64 because Go source is not a
// good place for a picture, and its length appears nowhere as a literal: the test reads
// len(previewPNG) and asks for that number back, which is the only way to test matrix:image:size
// that cannot drift from the bytes it describes.
var previewPNG = mustDecodeBase64(
	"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")

// previewHTML is the page Complement serves, word for word: a title, four Open Graph properties and
// an image named by a relative address, which is what most real pages do.
const previewHTML = `<html prefix="og: http://ogp.me/ns#">
<head>
<title>The Rock (1996)</title>
<meta property="og:title" content="The Rock" />
<meta property="og:type" content="video.movie" />
<meta property="og:url" content="http://www.imdb.com/title/tt0117500/" />
<meta property="og:image" content="test.png" />
</head>
<body></body>
</html>`

// previewSite starts a site with a page and its picture, and counts every request: the cache tests
// are only worth anything if something can be seen not to happen twice.
type previewSite struct {
	t        *testing.T
	requests int32
	// body overrides the page, for the cases where the interesting thing is what the site answers.
	body   func(path string) (status int, contentType string, payload []byte)
	server *httptest.Server
}

func newPreviewSite(t *testing.T) *previewSite {
	t.Helper()
	site := &previewSite{t: t}
	site.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&site.requests, 1)
		if site.body != nil {
			status, kind, payload := site.body(r.URL.Path)
			w.Header().Set("Content-Type", kind)
			w.WriteHeader(status)
			_, _ = w.Write(payload)
			return
		}
		switch r.URL.Path {
		case "/test.html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(previewHTML))
		case "/test.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(previewPNG)
		default:
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(site.server.Close)
	return site
}

func (s *previewSite) url(path string) string { return s.server.URL + path }

// count is how many times the site was asked for something.
func (s *previewSite) count() int { return int(atomic.LoadInt32(&s.requests)) }

func mustDecodeBase64(value string) []byte {
	decoded, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		panic("the preview fixture is not base64: " + err.Error())
	}
	return decoded
}

func previewServer(t *testing.T, allowPrivate bool) *Server {
	t.Helper()
	return NewServerWith(t, api.Config{
		AllowGuests:            true,
		URLPreviews:            true,
		URLPreviewAllowPrivate: allowPrivate,
	})
}

// previewOf asks for a preview as an authenticated user and returns the JSON body. The account is
// registered once per name per server, because a test that asks three times is the same person
// asking three times - and registering them again is a different bug report than a refused preview.
func previewOf(t *testing.T, server *Server, who, target string) Response {
	t.Helper()
	session, ok := server.Sessions()[who]
	if !ok {
		session = server.Register(who, "wonderland")
	}
	return previewAs(t, server, session, target)
}

// previewAs asks for one preview with a session that is created once per test.
func previewAs(t *testing.T, server *Server, session *Session, target string) Response {
	t.Helper()
	return server.Do(http.MethodGet,
		"/_matrix/media/v3/preview_url?url="+url.QueryEscape(target), session.Token, nil)
}

// TestPreviewRequiresASignedInCaller is the reason this endpoint is not one of the media paths that
// answer anonymously. A download needs no token because the content is already here; a preview is
// the one media call that goes out to an address the caller typed. Left open, any visitor on the
// internet could use this homeserver as their fetcher - to wear down a site that limits per address,
// to have this box knock on the same door repeatedly, and to have the fetched picture stored under
// nobody's name. The specification names an access token for both spellings, and Synapse reads the
// user before it even looks at whether previews are switched on.
func TestPreviewRequiresASignedInCaller(t *testing.T) {
	site := newPreviewSite(t)
	server := previewServer(t, true)

	for _, path := range []string{
		"/_matrix/media/v3/preview_url",
		"/_matrix/client/v1/media/preview_url",
	} {
		response := server.Do(http.MethodGet, path+"?url="+url.QueryEscape(site.url("/test.html")), "", nil)
		if response.Status != http.StatusUnauthorized || response.ErrCode() != "M_MISSING_TOKEN" {
			t.Errorf("unsigned %s = %d %s, want 401 M_MISSING_TOKEN", path, response.Status, response.Raw)
		}
	}
	if got := site.count(); got != 0 {
		t.Errorf("an unsigned caller made this server go out %d time(s), want 0: the answer must not cost a fetch", got)
	}

	// And the same question with a token is still answered, so the gate is a gate and not a wall.
	session := server.Register("curious", "wonderland")
	if response := previewAs(t, server, session, site.url("/test.html")); response.Status != http.StatusOK {
		t.Fatalf("signed preview = %d %s, want 200", response.Status, response.Raw)
	}
}

// TestPreviewReadsWhatAPageSaysAboutItself is the upstream contract, carried here so it is debugged
// in two seconds rather than in a container: the page's own Open Graph properties come back, its
// picture comes back as this server's content with the byte size and pixel dimensions of the real
// file, and the relative image address is resolved against the page rather than answered as text.
func TestPreviewReadsWhatAPageSaysAboutItself(t *testing.T) {
	site := newPreviewSite(t)
	server := previewServer(t, true)

	config, _, err := image.DecodeConfig(bytes.NewReader(previewPNG))
	if err != nil {
		t.Fatalf("the fixture picture cannot be decoded: %v", err)
	}

	response := previewOf(t, server, "alice", site.url("/test.html"))
	if response.Status != http.StatusOK {
		t.Fatalf("preview of a page with Open Graph tags = %d %s, want 200", response.Status, response.Raw)
	}
	for property, want := range map[string]string{
		"og:title": "The Rock",
		"og:type":  "video.movie",
		"og:url":   "http://www.imdb.com/title/tt0117500/",
	} {
		if got := response.String(property); got != want {
			t.Errorf("%s = %q, want %q (%s)", property, got, want, response.Raw)
		}
	}
	imageRef := response.String("og:image")
	if !strings.HasPrefix(imageRef, "mxc://") {
		t.Fatalf("og:image = %q, want an mxc:// URI: a client must be able to load the picture from here (%s)",
			imageRef, response.Raw)
	}
	if got := response.Int("matrix:image:size"); got != int64(len(previewPNG)) {
		t.Errorf("matrix:image:size = %d, want the %d bytes of the file itself", got, len(previewPNG))
	}
	if got := response.Int("og:image:width"); got != int64(config.Width) {
		t.Errorf("og:image:width = %d, want %d", got, config.Width)
	}
	if got := response.Int("og:image:height"); got != int64(config.Height) {
		t.Errorf("og:image:height = %d, want %d", got, config.Height)
	}
	if got := response.String("og:image:type"); got != "image/png" {
		t.Errorf("og:image:type = %q, want image/png", got)
	}

	// The stored picture has to be readable, not merely named: a preview card whose image 404s
	// is a broken card with a confident answer attached.
	mediaID := strings.TrimPrefix(imageRef, "mxc://test.server/")
	download := server.Do(http.MethodGet, "/_matrix/media/v3/download/test.server/"+mediaID, "", nil)
	if download.Status != http.StatusOK {
		t.Fatalf("the previewed picture is not downloadable: %d %s", download.Status, download.Raw)
	}
	if !bytes.Equal(download.Raw, previewPNG) {
		t.Errorf("the previewed picture came back different from the bytes the site served")
	}
}

// TestPreviewIsAnsweredOncePerPage pins the cache. A link pasted into a busy room is rendered by
// every client that sees it, and a server that fetches the page per render is a server that gets its
// own address blocked by the site it linked.
func TestPreviewIsAnsweredOncePerPage(t *testing.T) {
	site := newPreviewSite(t)
	server := previewServer(t, true)

	alice := server.Register("alice", "wonderland")
	for range 3 {
		response := previewAs(t, server, alice, site.url("/test.html"))
		if response.Status != http.StatusOK {
			t.Fatalf("preview = %d %s, want 200", response.Status, response.Raw)
		}
	}
	if got := site.count(); got != 2 {
		t.Errorf("three previews asked the site %d times, want 2 (one page and its picture)", got)
	}
}

// TestPreviewRefusesAPrivateAddressIsThe reason the feature is off by default. The URL is chosen by
// whoever can paste a link, and behind an ordinary homeserver proxy is the operator's own network:
// a database admin port, a metrics endpoint, a printer with a default password. This server does not
// connect there, and says so - even though the test's own site is on 127.0.0.1, which is the point.
func TestPreviewRefusesAPrivateAddress(t *testing.T) {
	site := newPreviewSite(t)
	server := previewServer(t, false)

	response := previewOf(t, server, "alice", site.url("/test.html"))
	if response.Status != http.StatusBadRequest {
		t.Fatalf("preview of a loopback address with the private door shut = %d %s, want 400",
			response.Status, response.Raw)
	}
	if response.ErrCode() != "M_INVALID_PARAM" {
		t.Errorf("errcode = %q, want M_INVALID_PARAM (%s)", response.ErrCode(), response.Raw)
	}
	if site.count() != 0 {
		t.Errorf("the site was asked %d times although the policy refuses it", site.count())
	}
}

// TestPreviewRefusesASchemeThatIsNotHTTP stops the file:// family. A fetcher that accepts any scheme
// is a file reader: `file:///etc/passwd` is a valid URL and a perfectly ordinary preview request.
func TestPreviewRefusesASchemeThatIsNotHTTP(t *testing.T) {
	server := previewServer(t, true)
	alice := server.Register("alice", "wonderland")
	for _, target := range []string{"file:///etc/passwd", "gopher://example.org:70/1", "http://"} {
		response := previewAs(t, server, alice, target)
		if response.Status != http.StatusBadRequest || response.ErrCode() != "M_INVALID_PARAM" {
			t.Errorf("preview of %q = %d %s, want 400 M_INVALID_PARAM", target, response.Status, response.Raw)
		}
	}
}

// TestPreviewSwitchedOffSaysSo is what a client hears when the operator did not ask for this
// feature. It follows Synapse: 403 M_FORBIDDEN with the word "disabled".
// instead of treating it as a server that is broken.
func TestPreviewSwitchedOffSaysSo(t *testing.T) {
	site := newPreviewSite(t)
	server := NewServerWith(t, api.Config{AllowGuests: true})

	response := previewOf(t, server, "alice", site.url("/test.html"))
	// Synapse answers 403 M_FORBIDDEN "URL Previews are disabled" (its preview_url_resource reads
	// the user first and then the setting), and a client that meets 403 stops asking. A 502 reads as
	// "this page could not be previewed", which is a different sentence and invites retries.
	if response.Status != http.StatusForbidden {
		t.Fatalf("preview with the feature off = %d %s, want 403", response.Status, response.Raw)
	}
	if response.ErrCode() != "M_FORBIDDEN" {
		t.Errorf("the refusal carries %s, want M_FORBIDDEN like the server this one replaces: %s",
			response.ErrCode(), response.Raw)
	}
	if !strings.Contains(strings.ToLower(response.String("error")), "disabled") {
		t.Errorf("the refusal says %q, which does not tell anyone that this is a setting", response.Raw)
	}
	if site.count() != 0 {
		t.Errorf("a disabled server asked the site %d times", site.count())
	}
}

// TestPreviewOfAPageThatSendsUsToAWall is the rule that keeps a consent screen from becoming the
// news: the wall sits on another host and its address names where to send the visitor back to, and
// its title and picture are its own. Reporting them shows a card about the wall under the
// article's name, which is worse than showing nothing.
//
// This test runs over two hosts that are both this machine - `127.0.0.1` and `localhost` - because
// that is the cheapest honest way to have two hosts in a test. It is also where the rule's limit
// shows: the comparison is between host *names*, and two names of one machine are different names.
// That limit is real and written down twice more below, in the code and in docs/PLAN.md.
func TestPreviewOfAPageThatSendsUsToAWall(t *testing.T) {
	site := newPreviewSite(t)
	server := previewServer(t, true)

	// The article's publisher: an ordinary page with ordinary metadata.
	site.body = func(path string) (int, string, []byte) {
		return http.StatusOK, "text/html", []byte(`<html><head>
			<title>Het artikel</title>
			<meta property="og:title" content="Het artikel" /></head><body></body></html>`)
	}

	// The consent wall, on a name of its own, told where to send the visitor back to - wrapped
	// twice, which is exactly how a real publisher's gate writes its own "accept" address.
	callback := url.QueryEscape(url.QueryEscape(site.url("/article.html")))
	var gateURL string
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, gateURL+"?callbackUrl="+callback, http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>Accepteer cookies</title>
			<meta property="og:title" content="Accepteer cookies" /></head><body></body></html>`))
	}))
	t.Cleanup(gate.Close)
	// The same listener, addressed by name: "localhost" and "127.0.0.1" are two hosts to a
	// comparison and one machine to a dialler.
	gateURL = func() string {
		parsed, err := url.Parse(gate.URL)
		if err != nil {
			t.Fatalf("parsing the gate's own address: %v", err)
		}
		parsed.Host = "localhost:" + parsed.Port()
		parsed.Path = "/consent"
		return parsed.String()
	}()

	// Asked for the article, ended up at the wall: no preview, and the wall's title is not quoted.
	response := previewOf(t, server, "alice", gate.URL+"/start")
	if response.Status != http.StatusOK {
		t.Fatalf("preview of a link that ends at a wall = %d %s, want 200 with an empty preview",
			response.Status, response.Raw)
	}
	if len(response.Body) != 0 {
		t.Errorf("the consent wall produced a preview: %s", response.Raw)
	}

	// The same redirect without a way back in its address is the article arriving: a shortener, a
	// site that moved. That must still be previewed, or this rule would swallow half the web.
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, site.url("/article.html"), http.StatusFound)
	}))
	t.Cleanup(plain.Close)
	moved := previewOf(t, server, "bob", plain.URL+"/short")
	if got := moved.String("og:title"); got != "Het artikel" {
		t.Errorf("a plain redirect previewed as %q (%s), want the page it lands on", got, moved.Raw)
	}
}

// TestPreviewOfAnErrorPageIsNoPreview is the same rule for a refusal: a WAF page and a 404 have
// titles too, and passing one of those off as the linked article is how a server ends up quoting
// somebody's firewall under a journalist's name.
func TestPreviewOfAnErrorPageIsNoPreview(t *testing.T) {
	site := newPreviewSite(t)
	site.body = func(path string) (int, string, []byte) {
		return http.StatusForbidden, "text/html",
			[]byte(`<html><head><title>406 WAF Forbidden</title>
				<meta property="og:title" content="406 WAF Forbidden" /></head><body></body></html>`)
	}
	server := previewServer(t, true)

	response := previewOf(t, server, "alice", site.url("/article.html"))
	if response.Status != http.StatusOK {
		t.Fatalf("preview of a refused page = %d %s, want 200 with an empty preview", response.Status, response.Raw)
	}
	if len(response.Body) != 0 {
		t.Errorf("an error page produced a preview: %s", response.Raw)
	}
	// The refusal is remembered, so the next ask for the same dead link does not go out again.
	previewOf(t, server, "alice", site.url("/article.html"))
	if got := site.count(); got != 1 {
		t.Errorf("two asks for a dead link reached the site %d times, want 1", got)
	}
}

// TestPreviewFollowsAPageThatOnlyHasATitle covers the plain page: no Open Graph at all, which most
// of the web still is. The title and the description meta are what the page does say about itself.
func TestPreviewFollowsAPageThatOnlyHasATitle(t *testing.T) {
	site := newPreviewSite(t)
	site.body = func(path string) (int, string, []byte) {
		return http.StatusOK, "text/html", []byte(`<html><head>
			<title>Plain &amp; Simple</title>
			<meta name="description" content="A page with no Open Graph at all">
			</head><body>hello</body></html>`)
	}
	server := previewServer(t, true)

	response := previewOf(t, server, "alice", site.url("/plain.html"))
	if got := response.String("og:title"); got != "Plain & Simple" {
		t.Errorf("og:title = %q, want the title with its entity decoded", got)
	}
	if got := response.String("og:description"); got != "A page with no Open Graph at all" {
		t.Errorf("og:description = %q, want the description meta", got)
	}
}

// TestPreviewOfAPictureIsThePicture is a link straight to an image: no page, so the picture is the
// whole preview.
func TestPreviewOfAPictureIsThePicture(t *testing.T) {
	site := newPreviewSite(t)
	server := previewServer(t, true)

	response := previewOf(t, server, "alice", site.url("/test.png"))
	if response.Status != http.StatusOK {
		t.Fatalf("preview of a picture = %d %s, want 200", response.Status, response.Raw)
	}
	if !strings.HasPrefix(response.String("og:image"), "mxc://") {
		t.Errorf("og:image = %q, want an mxc:// URI", response.String("og:image"))
	}
	if got := response.Int("matrix:image:size"); got != int64(len(previewPNG)) {
		t.Errorf("matrix:image:size = %d, want %d", got, len(previewPNG))
	}
}

// TestPreviewOfAnOEmbedPointerTrustsThePageIsThe half Synapse has and we lacked: a page that points
// at its own oEmbed answer is telling us what the preview of that page is, so that answer wins over
// scraping the markup. The mapping of fields follows Synapse field for field, because the previews
// people saw before a migration were built that way.
func TestPreviewOfAnOEmbedPointerTrustsThePage(t *testing.T) {
	site := newPreviewSite(t)
	site.body = func(path string) (int, string, []byte) {
		switch path {
		case "/video":
			return http.StatusOK, "text/html", []byte(`<html><head>
				<title>Internal title</title>
				<link rel="alternate" type="application/json+oembed" href="/oembed">
				</head><body></body></html>`)
		case "/oembed":
			return http.StatusOK, "application/json", []byte(`{
				"version": "1.0", "type": "video", "title": "The &amp; Real Title",
				"author_name": "A Maker", "provider_name": "A Publisher",
				"thumbnail_url": "thumb.png", "width": 480, "height": 270,
				"html": "<p>A maker explains it</p>", "cache_age": 30}`)
		case "/thumb.png":
			return http.StatusOK, "image/png", previewPNG
		}
		return http.StatusNotFound, "text/plain", nil
	}
	server := previewServer(t, true)

	response := previewOf(t, server, "alice", site.url("/video"))
	if response.Status != http.StatusOK {
		t.Fatalf("preview of an oEmbed page = %d %s, want 200", response.Status, response.Raw)
	}
	// The oEmbed title wins over the page's own <title>, and its entities are decoded: a widely
	// used publishing plugin double-escapes them and the card would read "&amp;amp;".
	if got := response.String("og:title"); got != "The & Real Title" {
		t.Errorf("og:title = %q, want the oEmbed title decoded", got)
	}
	if got := response.String("og:site_name"); got != "A Publisher" {
		t.Errorf("og:site_name = %q, want the provider name", got)
	}
	if got := response.String("og:type"); got != "video.other" {
		t.Errorf("og:type = %q, want video.other for a video, as Synapse answers", got)
	}
	if !strings.HasPrefix(response.String("og:image"), "mxc://") {
		t.Errorf("og:image = %q, want the thumbnail stored as content", response.String("og:image"))
	}
	if got := response.Int("og:video:width"); got != 480 {
		t.Errorf("og:video:width = %d, want 480", got)
	}
	if got := response.String("og:description"); got != "A maker explains it" {
		t.Errorf("og:description = %q, want the text of the embed markup", got)
	}
	// The internal cache-age marker is a decision for this server and must never reach a client.
	if strings.Contains(string(response.Raw), "cache_age") || strings.Contains(string(response.Raw), "x-matrix-cache-age") {
		t.Errorf("the preview answer carries an internal cache field: %s", response.Raw)
	}
}

// TestPreviewStopsAtItsOwnLimits is the size guard: a page larger than the read limit is still
// previewed from its head, while an image larger than the cache limit is dropped rather than half
// stored - half a picture is not a smaller picture, it is a broken one.
func TestPreviewStopsAtItsOwnLimits(t *testing.T) {
	site := newPreviewSite(t)
	site.body = func(path string) (int, string, []byte) {
		switch path {
		case "/big.html":
			// The head with its tags, then far more body than this server reads.
			head := `<html><head><title>Big page</title>
				<meta property="og:description" content="still readable"></head><body>`
			return http.StatusOK, "text/html", []byte(head + strings.Repeat("x", 4*1024*1024))
		case "/big.png":
			return http.StatusOK, "image/png", bytes.Repeat([]byte{0xAB}, 30*1024*1024)
		}
		return http.StatusNotFound, "text/plain", nil
	}
	server := previewServer(t, true)

	response := previewOf(t, server, "alice", site.url("/big.html"))
	if got := response.String("og:title"); got != "Big page" {
		t.Errorf("a 4 MB page previewed as %q (%s), want the title from its head", got, response.Raw)
	}
	oversized := previewOf(t, server, "alice", site.url("/big.png"))
	if oversized.Status != http.StatusOK {
		t.Fatalf("preview of an oversized picture = %d %s, want 200 without a picture", oversized.Status, oversized.Raw)
	}
	if oversized.String("og:image") != "" {
		t.Errorf("an oversized picture was stored anyway: %s", oversized.Raw)
	}
}
