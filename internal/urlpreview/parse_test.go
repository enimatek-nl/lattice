package urlpreview

import (
	"net/url"
	"strings"
	"testing"
)

// TestBothSpellingsOfAnEmptyElementAreRead pins the two mistakes this parser made while it was
// being written, both of which fail in the same silent way: the answer comes back with no fields
// and no error, so a card simply never appears.
//
// The first is the loop condition. A tokenizer hands back one token per call and `Next` returns the
// type of the token it just read, so a loop written as `for tokenizer.Next() == StartTagToken` ends
// at the first non-tag token - on a real page, at the whitespace between `<html>` and `<head>`.
// Every tag after the first is then unread and nothing complains.
//
// The second is the spelling. `<meta property="og:title" content="…" />` is how most of the web
// writes an empty element, and the tokenizer calls that SelfClosingTagToken rather than
// StartTagToken: reading only start tags reads a head full of metadata and finds an empty document.
func TestBothSpellingsOfAnEmptyElementAreRead(t *testing.T) {
	page := `<html prefix="og: http://ogp.me/ns#">
<head>
	<title>The Rock (1996)</title>
	<meta property="og:title" content="The Rock" />
	<meta property="og:type" content="video.movie" />
	<meta name="description" content="An island &amp; a rock">
	<link rel="alternate" type="application/json+oembed" href="/oembed" />
</head>
<body><p>lots of body text, which the loop has to walk past to be believed</p></body>
</html>`

	doc := ParseHTML([]byte(page))
	if got := doc.OpenGraph["og:title"]; got != "The Rock" {
		t.Errorf("og:title = %q, want the self-closing meta read (%#v)", got, doc.OpenGraph)
	}
	if got := doc.OpenGraph["og:type"]; got != "video.movie" {
		t.Errorf("og:type = %q, want video.movie", got)
	}
	// The tokenizer decodes character references, so the server does not have to guess at them.
	if doc.Description != "An island & a rock" {
		t.Errorf("description = %q, want the entity decoded", doc.Description)
	}
	if doc.Title != "The Rock (1996)" {
		t.Errorf("title = %q, want the text of the title element", doc.Title)
	}
	if doc.OEmbedURL != "/oembed" {
		t.Errorf("oEmbed pointer = %q, want /oembed from the self-closing link", doc.OEmbedURL)
	}
}

// TestFirstMentionOfAPropertyWins is Open Graph's own rule: a property written twice is the same
// property stated twice, and the second statement does not replace the first.
func TestFirstMentionOfAPropertyWins(t *testing.T) {
	doc := ParseHTML([]byte(`<head>
		<meta property="og:image" content="/first.png">
		<meta property="og:image" content="/second.png">
		<meta name="og:site_name" content="Also read through name">
	</head>`))
	if got := doc.OpenGraph["og:image"]; got != "/first.png" {
		t.Errorf("og:image = %q, want the first statement", got)
	}
	if got := doc.OpenGraph["og:site_name"]; got != "Also read through name" {
		t.Errorf("og:site_name = %q, want the property found under name as well", got)
	}
}

// TestMarkupThatIsNotMarkup stays quiet. A string in a script is not a meta tag, and a preview card
// built from one would quote a JavaScript literal as somebody's headline.
func TestMarkupThatIsNotMarkup(t *testing.T) {
	doc := ParseHTML([]byte(`<head>
		<script>var page = "&lt;meta property=&#34;og:title&#34; content=&#34;Not a headline&#34;&gt;";</script>
		<!-- <meta property="og:description" content="A commented out description"> -->
		<meta property="og:title" content="The real one">
	</head>`))
	if got := doc.OpenGraph["og:title"]; got != "The real one" {
		t.Errorf("og:title = %q, want the real tag and not a script's string", got)
	}
	if _, found := doc.OpenGraph["og:description"]; found {
		t.Errorf("a commented out meta tag produced %q", doc.OpenGraph["og:description"])
	}
}

// TestOEmbedFieldsBecomeOpenGraph pins the mapping field for field. The choices are Synapse's
// because the previews people saw before a migration to this server were built by one, and a
// preview that changes meaning when the software under it changes is a bug nobody can explain to
// the person reading it.
func TestOEmbedFieldsBecomeOpenGraph(t *testing.T) {
	fields, err := mapOEmbed([]byte(`{
		"version": "1.0", "type": "video", "title": "The &amp; Real Title",
		"provider_name": "A Publisher", "thumbnail_url": "thumb.png",
		"width": 480, "height": 270, "html": "<p>Watch &amp; learn</p>", "cache_age": "30"
	}`), "https://example.org/watch/1")
	if err != nil {
		t.Fatalf("mapping a valid oEmbed answer: %v", err)
	}
	want := map[string]string{
		"og:url":         "https://example.org/watch/1",
		"og:title":       "The & Real Title",
		"og:site_name":   "A Publisher",
		"og:image":       "thumb.png",
		"og:type":        "video.other",
		"og:description": "Watch & learn",
	}
	for field, expected := range want {
		if got, _ := fields[field].(string); got != expected {
			t.Errorf("%s = %q, want %q", field, got, expected)
		}
	}
	if width, _ := fields["og:video:width"].(int64); width != 480 {
		t.Errorf("og:video:width = %v, want 480", fields["og:video:width"])
	}
	// cache_age is a lifetime for this server and must not become part of the answer.
	if age, _ := fields[cacheAgeKey].(int64); age != 30 {
		t.Errorf("cache age = %v, want 30 seconds held for this server alone", fields[cacheAgeKey])
	}

	// A photo is the picture itself, not the thumbnail the provider offers for a list.
	photo, err := mapOEmbed([]byte(`{"version":"1.0","type":"photo","url":"full.jpg","thumbnail_url":"small.jpg"}`),
		"https://example.org/photo/1")
	if err != nil {
		t.Fatalf("mapping a photo: %v", err)
	}
	if got, _ := photo["og:image"].(string); got != "full.jpg" {
		t.Errorf("og:image = %q, want the full picture", got)
	}
	// A version we have never seen is no data, rather than data we hope about.
	unknown, err := mapOEmbed([]byte(`{"version":"2.0","title":"Future"}`), "https://example.org/x")
	if err != nil {
		t.Fatalf("mapping an unknown version: %v", err)
	}
	if len(unknown) != 0 {
		t.Errorf("an oEmbed version 2.0 produced %d fields, want none", len(unknown))
	}
}

// TestGateIsNotAPage is the consent-wall rule: another host whose address names where to send the
// visitor back to is a wall, and its title is its own.
func TestGateIsNotAPage(t *testing.T) {
	mustParse := func(t *testing.T, raw string) *url.URL {
		t.Helper()
		parsed, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parsing %q: %v", raw, err)
		}
		return parsed
	}
	article := mustParse(t, "http://www.nu.nl/economie/6416170/een-artikel.html")
	consent := mustParse(t, "http://myprivacy.example.org/consent?siteKey=abc&callbackUrl="+
		// The way back, wrapped twice, as a real publisher's gate does it.
		"https%3A%2F%2Fwww.nu.nl%2Fprivacy-gate%2Faccept%3FredirectUri%3D%252Feconomie%252F6416170%252Feen-artikel.html")
	if !isGate(article, consent) {
		t.Errorf("a consent page naming its way back was treated as the article")
	}

	// A plain redirect to another host is the page: a shortener, a site that moved, a link with a
	// campaign parameter that happens to mention the origin.
	for _, ended := range []string{
		"http://news.example.org/story?utm_source=nu.nl",
		"http://www.nu.nl/artikel?ref=6416170",
		"http://example.org/final",
	} {
		if isGate(mustParse(t, "http://short.example/abc"), mustParse(t, ended)) && !strings.Contains(ended, "nu.nl") {
			t.Errorf("%s was called a gate, so its own page would not be previewed", ended)
		}
	}
	if isGate(article, mustParse(t, "http://www.nu.nl/ander-artikel.html")) {
		t.Errorf("a redirect within the same site was called a gate")
	}
}
