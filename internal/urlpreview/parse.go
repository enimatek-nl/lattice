package urlpreview

import (
	"bytes"
	"encoding/json"
	stdhtml "html"
	"strings"

	// The tokenizer lives in golang.org/x/net/html and the entity unescaper in the stdlib html,
	// so one of them needs a name of its own.
	xhtml "golang.org/x/net/html"
)

// Document is what a page says about itself. Everything here is optional: a page with none of it is
// a page with no preview, which is an answer rather than a failure.
type Document struct {
	// OpenGraph holds the og:* properties, first occurrence winning because Open Graph says a
	// property appearing twice is the same property stated twice.
	OpenGraph map[string]string
	Title     string
	// Description is the plain <meta name="description">, used only when the page has no
	// og:description of its own.
	Description string
	// OEmbedURL is the address the page points at for its own preview data, through
	// <link rel="alternate" type="application/json+oembed" href="…">.
	OEmbedURL string
}

// parseHTML reads a page's self-description.
//
// A tokenizer is used rather than a scan for `<meta`, because HTML is not a language a scanner
// agrees with: an attribute value containing ">", a comment carrying a plausible-looking tag, or a
// script whose string contains the word meta all make a hand-rolled match fire on something that is
// not markup. The wrong og:title on a preview card is not an error message, it is a lie told under
// somebody else's name, and this is the one place in the server where being wrong that quietly is
// possible. golang.org/x/net/html is a maintained tokenizer with no further dependency, which is the
// cheapest way to stop being wrong that way.
// ParseHTML reads a page's self-description. Exported for its own test, which is where the
// tokenizer's behaviour on odd markup is pinned rather than trusted.
func ParseHTML(raw []byte) Document {
	doc := Document{OpenGraph: map[string]string{}}
	tokenizer := xhtml.NewTokenizer(bytes.NewReader(raw))
	walkTags(tokenizer, func(name string, attrs map[string]string) bool {
		switch name {
		case "meta":
			property := strings.ToLower(firstNonEmpty(attrs["property"], attrs["name"]))
			content := attrs["content"]
			if content == "" {
				return true
			}
			switch {
			case strings.HasPrefix(property, "og:"):
				if _, seen := doc.OpenGraph[property]; !seen {
					doc.OpenGraph[property] = content
				}
			case property == "description" && doc.Description == "":
				doc.Description = content
			}
		case "title":
			if doc.Title == "" {
				doc.Title = nextText(tokenizer)
			}
		case "link":
			// Some providers write "alternative" where the HTML says "alternate"; both are in the
			// wild, and a page that points at its own preview data should be believed.
			if doc.OEmbedURL != "" || strings.ToLower(strings.TrimSpace(attrs["type"])) != "application/json+oembed" {
				return true
			}
			for _, word := range strings.Fields(strings.ToLower(attrs["rel"])) {
				if word == "alternate" || word == "alternative" {
					if href := strings.TrimSpace(attrs["href"]); href != "" {
						doc.OEmbedURL = href
					}
					break
				}
			}
		}
		return true
	})
	return doc
}

// nextText reads the text inside the element just opened, or nothing when it is empty.
//
// It is written as a helper rather than inline because the mistake it avoids is invisible: a walk
// that reads text and then keeps going with `continue` leaves the tokenizer where the text was, and
// the next `Next()` reports that same text again - so a title is found twice or, depending on the
// branch, never.
func nextText(tokenizer *xhtml.Tokenizer) string {
	if tokenizer.Next() != xhtml.TextToken {
		return ""
	}
	return strings.TrimSpace(string(tokenizer.Text()))
}

// walkTags calls visit for every element in the page, both spellings of an empty element included.
//
// `<meta property="og:title" content="…" />` is how most of the web writes an empty element, and
// the tokenizer reports that as SelfClosingTagToken rather than StartTagToken: reading only start
// tags reads a page whose head is full of metadata and finds nothing at all in it. That was the
// first bug here, and the second was a loop written as `for tokenizer.Next() == StartTagToken`,
// which ends at the first whitespace text node - on a real page, right after `<html>`. Both fail
// the same silent way, so both are pinned by TestBothSpellingsOfAnEmptyElementAreRead.
func walkTags(tokenizer *xhtml.Tokenizer, visit func(name string, attrs map[string]string) bool) {
	for {
		switch tokenizer.Next() {
		case xhtml.ErrorToken:
			// The tokenizer stops on an error or at the end of the input and says which; whatever
			// was read before it stopped stands.
			return
		case xhtml.StartTagToken, xhtml.SelfClosingTagToken:
			name, hasAttr := tokenizer.TagName()
			if !visit(string(name), tagAttrs(hasAttr, tokenizer)) {
				return
			}
		}
	}
}

// tagAttrs reads the attributes of the tag just opened, lower-cased and first occurrence winning.
// The tokenizer hands them out one at a time until it says it is done, so they are collected once
// here rather than hunted for three times by three different callers.
func tagAttrs(hasAttr bool, tokenizer *xhtml.Tokenizer) map[string]string {
	attrs := map[string]string{}
	if !hasAttr {
		return attrs
	}
	for hasAttr {
		var key, value []byte
		key, value, hasAttr = tokenizer.TagAttr()
		name := strings.ToLower(string(key))
		if _, seen := attrs[name]; !seen {
			attrs[name] = string(value)
		}
	}
	return attrs
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// cacheAgeKey is an internal marker: an oEmbed answer may say how long it may be cached, and the
// previewer needs that to choose a lifetime without storing it in the answer it gives a client.
const cacheAgeKey = "x-matrix-cache-age"

// mapOEmbed turns an oEmbed answer into the Open Graph shape this endpoint answers in.
//
// The field names come from oEmbed itself and the choices about what each one becomes are Synapse's,
// field for field - including the odd ones: a photo preview uses the full image rather than the
// thumbnail, a video becomes video.other rather than a type of its own, and a title is unescaped
// because a widely used publishing plugin double-escapes them and the preview would otherwise read
// &amp;amp; to the user. Rooms that came here from a Synapse carry previews built under those rules,
// and a preview that changes meaning when the server under it changes is a bug nobody can explain.
func mapOEmbed(raw []byte, previewed string) (map[string]interface{}, error) {
	var answer map[string]interface{}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return nil, err
	}
	// The version is required by oEmbed and often wrong: be lenient about the shape and strict
	// about not understanding a version we have never seen.
	if version, ok := answer["version"]; ok && !isVersionOne(version) {
		return nil, nil
	}
	fields := map[string]interface{}{"og:url": previewed}

	if title, ok := answer["title"].(string); ok && title != "" {
		fields["og:title"] = stdhtml.UnescapeString(title)
	}
	if provider, ok := answer["provider_name"].(string); ok && provider != "" {
		fields["og:site_name"] = provider
	}
	if thumb, ok := answer["thumbnail_url"].(string); ok && thumb != "" {
		fields["og:image"] = thumb
	}
	if width, ok := oembedInt(answer["width"]); ok {
		fields["og:video:width"] = width
	}
	if height, ok := oembedInt(answer["height"]); ok {
		fields["og:video:height"] = height
	}

	switch kind, _ := answer["type"].(string); kind {
	case "photo":
		// A photo's own address is better than its thumbnail: the preview is the photo.
		if full, ok := answer["url"].(string); ok && full != "" {
			fields["og:image"] = full
		}
	case "video":
		fields["og:type"] = "video.other"
		addEmbedHTML(fields, answer)
	case "rich":
		addEmbedHTML(fields, answer)
	case "link":
		fields["og:type"] = "website"
	}

	if age, ok := oembedInt(answer["cache_age"]); ok && age > 0 {
		fields[cacheAgeKey] = age
	}
	return fields, nil
}

// addEmbedHTML takes a description and, when there is no picture yet, an image out of the embed
// markup the provider hands to a client that would otherwise show nothing.
func addEmbedHTML(fields map[string]interface{}, answer map[string]interface{}) {
	embed, ok := answer["html"].(string)
	if !ok || strings.TrimSpace(embed) == "" {
		return
	}
	if _, has := fields["og:image"]; !has {
		if src, ok := firstSource(embed, "img"); ok {
			fields["og:image"] = src
		}
	}
	if _, has := fields["og:video"]; !has {
		if src, ok := firstSource(embed, "video"); ok {
			fields["og:video"] = src
		} else if src, ok := firstSource(embed, "embed"); ok {
			fields["og:video"] = src
		}
	}
	if description := plainText(embed); description != "" {
		fields["og:description"] = description
	}
}

// plainText is the embed markup with its tags taken away and its whitespace folded, cut to a length
// that fits a preview card. A card that runs the length of an iframe is not a card.
func plainText(embed string) string {
	tokenizer := xhtml.NewTokenizer(strings.NewReader(embed))
	var words strings.Builder
	taken := 0
	for {
		switch tokenizer.Next() {
		case xhtml.ErrorToken:
			return strings.TrimSpace(words.String())
		case xhtml.TextToken:
			text := strings.Join(strings.Fields(string(tokenizer.Text())), " ")
			if text == "" {
				continue
			}
			if words.Len() > 0 {
				words.WriteByte(' ')
			}
			words.WriteString(text)
			taken += len([]rune(text))
			if taken >= 300 {
				return cutRunes(words.String(), 300)
			}
		}
	}
}

// cutRunes ends a sentence at a character boundary, never in the middle of one: a preview card cut
// in half a multi-byte character shows its reader a replacement glyph instead of an ellipsis.
func cutRunes(value string, max int) string {
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	return string(runes[:max])
}

// firstSource finds the src of the first element of the given name in a fragment.
func firstSource(embed, tag string) (string, bool) {
	tokenizer := xhtml.NewTokenizer(strings.NewReader(embed))
	for tokenizer.Next() == xhtml.StartTagToken {
		name, hasAttr := tokenizer.TagName()
		if string(name) != tag {
			_ = tagAttrs(hasAttr, tokenizer)
			continue
		}
		if src := tagAttrs(hasAttr, tokenizer)["src"]; src != "" {
			return src, true
		}
	}
	return "", false
}

func isVersionOne(version interface{}) bool {
	switch value := version.(type) {
	case string:
		return value == "1.0" || value == "1"
	case float64:
		return value == 1
	default:
		return false
	}
}

// oembedInt reads a number that providers give us as a number, a string or not at all.
func oembedInt(value interface{}) (int64, bool) {
	switch number := value.(type) {
	case float64:
		return int64(number), true
	case string:
		var as int64
		if err := json.Unmarshal([]byte(number), &as); err == nil {
			return as, true
		}
	}
	return 0, false
}
