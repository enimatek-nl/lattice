package compat

import (
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/enimatek-nl/lattice/internal/api"
	"github.com/enimatek-nl/lattice/internal/federation"
	"github.com/enimatek-nl/lattice/internal/service"
)

// TestWellKnownClient covers GET /.well-known/matrix/client, which clients use
// to turn a server name into the URL they should call. The document nests the
// URL under base_url; a bare string makes discovery fail in real clients.
func TestWellKnownClient(t *testing.T) {
	const baseURL = "https://matrix.example.org"
	server := NewServerWith(t, api.Config{AllowGuests: true}, service.WithPublicBaseURL(baseURL))

	resp := server.MustDo(http.MethodGet, "/.well-known/matrix/client", "", nil, http.StatusOK)
	if home := homeServerOf(resp.Body); home["base_url"] != baseURL {
		t.Errorf("well-known base_url = %v, want %s (%s)", home["base_url"], baseURL, resp.Raw)
	}

	// The same document comes back with the session, so a client that never
	// looked at the well-known endpoint still learns where the server lives.
	created := server.Do(http.MethodPost, "/_matrix/client/v3/register", "", map[string]any{
		"username": "dottie",
		"password": "otterburn",
		"auth":     map[string]any{"type": "m.login.dummy"},
	})
	if created.Status != http.StatusOK {
		t.Fatalf("register: got %d %s, want 200", created.Status, created.Raw)
	}
	wellKnown, _ := created.Body["well_known"].(map[string]any)
	if home := homeServerOf(wellKnown); home["base_url"] != baseURL {
		t.Errorf("register well_known base_url = %v, want %s (%s)", home["base_url"], baseURL, created.Raw)
	}
}

// TestWellKnownFederationEndpoint covers the other half of /.well-known/matrix/server:
// it tells strangers where this server can be reached, and a peer that cannot reach it
// cannot verify a single request signed by this server. So it names a port even when the
// deployment named none - and it names 443, not 8448, because that is what a server behind
// a reverse proxy is actually reachable on. Measured on 2026-12-06 with the bare form live:
// peers followed {"m.server":"matrix.example.org"}, knocked on :8448, were refused, could
// not fetch the signing key through that port either, and returned a key error for every
// request.
func TestWellKnownFederationEndpoint(t *testing.T) {
	byName := NewServerWith(t, api.Config{AllowGuests: true, Federation: true})
	resp := byName.MustDo(http.MethodGet, "/.well-known/matrix/server", "", nil, http.StatusOK)
	if got := resp.Body["m.server"]; got != "test.server:443" {
		t.Errorf("m.server = %v, want the server name with the port it is reached on (%s)", got, resp.Raw)
	}

	behind := NewServerWith(t, api.Config{
		AllowGuests:         true,
		Federation:          true,
		FederationAdvertise: "matrix.example.org:443",
	})
	advertised := behind.MustDo(http.MethodGet, "/.well-known/matrix/server", "", nil, http.StatusOK)
	if got := advertised.Body["m.server"]; got != "matrix.example.org:443" {
		t.Errorf("m.server = %v, want the advertised host and port (%s)", got, advertised.Raw)
	}
}

// homeServerOf returns the m.homeserver object of a discovery document, or nil.
func homeServerOf(body map[string]any) map[string]any {
	home, _ := body["m.homeserver"].(map[string]any)
	return home
}

// TestUnknownEndpoint checks that an endpoint Lattice does not implement answers
// with a Matrix error body. The plain "404 page not found" of net/http ends up
// in a client as an opaque "Server returned 404 error", which hides which
// endpoint is missing.
func TestUnknownEndpoint(t *testing.T) {
	server := NewServer(t)

	cases := []string{
		"/_matrix/client/v3/account/3pid/unreachable",
		"/_matrix/client/v3/login/sso/redirect",
		"/nothing-at-all",
	}
	// This list has to hold paths Lattice really does not route: an example that
	// gets implemented turns this test red, which is the point.
	for _, path := range cases {
		t.Run(path, func(t *testing.T) {
			resp := server.Do(http.MethodGet, path, "", nil)
			if resp.Status != http.StatusNotFound {
				t.Fatalf("got %d %s, want 404", resp.Status, resp.Raw)
			}
			if resp.ErrCode() != "M_UNRECOGNIZED" {
				t.Fatalf("errcode = %q, want M_UNRECOGNIZED (%s)", resp.ErrCode(), resp.Raw)
			}
		})
	}

	// Registered paths keep their own routing: a path that exists under another
	// method is still a 405 that names the accepted methods, not a catch-all 404.
	resp := server.Do(http.MethodGet, "/_matrix/client/v3/logout", "", nil)
	if resp.Status != http.StatusMethodNotAllowed {
		t.Errorf("GET /logout: got %d %s, want 405", resp.Status, resp.Raw)
	}
	if allow := resp.Headers.Get("Allow"); allow != http.MethodPost {
		t.Errorf("the Allow header = %q, want POST (%s)", allow, resp.Raw)
	}
}

// TestMethodMismatch covers the route-table matching that decides between a 405
// and a catch-all 404, including patterns with templated segments.
func TestMethodMismatch(t *testing.T) {
	server := NewServer(t)

	cases := []struct {
		method string
		path   string
		want   int
		allow  string
	}{
		{method: http.MethodGet, path: "/_matrix/client/v3/logout", want: http.StatusMethodNotAllowed, allow: "POST"},
		{method: http.MethodPost, path: "/_matrix/client/v3/rooms/!room:test.server/send/m.room.message/txn1",
			want: http.StatusMethodNotAllowed, allow: "PUT"},
		{method: http.MethodDelete, path: "/_matrix/client/v3/join/!room:test.server",
			want: http.StatusMethodNotAllowed, allow: "POST"},
		// A trailing slash is an empty template value, not a match: the pattern
		// /pushers/{pushkey} needs a pushkey, so this path is simply unknown.
		{method: http.MethodDelete, path: "/_matrix/client/v3/pushers/", want: http.StatusNotFound},
		{method: http.MethodPut, path: "/_matrix/client/v3/rooms/!room:test.server/state/m.room.name/",
			want: http.StatusUnauthorized},
		{method: http.MethodPost, path: "/_matrix/client/v3/rooms", want: http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			resp := server.Do(tc.method, tc.path, "", map[string]any{})
			if resp.Status != tc.want {
				t.Fatalf("got %d %s, want %d", resp.Status, resp.Raw, tc.want)
			}
			if tc.allow != "" {
				if got := resp.Headers.Get("Allow"); got != tc.allow {
					t.Errorf("the Allow header = %q, want %q", got, tc.allow)
				}
			}
			if (tc.want == http.StatusNotFound || tc.want == http.StatusMethodNotAllowed) &&
				resp.ErrCode() != "M_UNRECOGNIZED" {
				t.Errorf("errcode = %q, want M_UNRECOGNIZED (%s)", resp.ErrCode(), resp.Raw)
			}
		})
	}
}

// TestVersions covers GET /_matrix/client/versions, the liveliness check every
// client makes before it will talk to a homeserver.
func TestVersions(t *testing.T) {
	server := NewServer(t)

	resp := server.MustDo(http.MethodGet, "/_matrix/client/versions", "", nil, http.StatusOK)
	versions, ok := resp.Body["versions"].([]any)
	if !ok || len(versions) == 0 {
		t.Fatalf("versions is empty: %s", resp.Raw)
	}
	features, ok := resp.Body["unstable_features"].(map[string]any)
	if !ok {
		t.Fatalf("unstable_features is missing: %s", resp.Raw)
	}
	// Which Lattice this is, answered by the server rather than guessed from an image id. No
	// implementation leaves it out (Synapse, Construct and Dendrite all answer it) and every
	// bug report and proxy log line quotes it, so the release job's rule - a tag whose number
	// differs from LatticeVersion is refused - is a comparison the wire can now contradict.
	if got := resp.String("server_version"); got != "Lattice/"+service.LatticeVersion {
		t.Errorf("server_version is %q, want Lattice/%s", got, service.LatticeVersion)
	}
	// Simplified sliding sync is served on two paths, and both are advertised: MSC4186 names
	// the first, and a client that discovers rather than guesses reads the second as "post to
	// /v4/sync". Advertising only the first leaves such a client on the unstable path.
	for _, flag := range []string{"org.matrix.simplified_msc3575", "org.matrix.simplified_msc3575.stable"} {
		if features[flag] != true {
			t.Errorf("unstable_features does not advertise %s: %v", flag, features)
		}
	}
	// MSC4508 asks a server to name every sliding sync extension it answers as specified, and
	// the clients that read keys per extension wait for exactly these names. A flag that is not
	// earned is the worse half of this: to_device earns its name only because the stable path
	// answers `messages` with a `next_batch`, which the Synapse shape on the unstable path is
	// not.
	for _, flag := range []string{"org.matrix.msc4543.stable", "org.matrix.msc4538.stable"} {
		if features[flag] != true {
			t.Errorf("unstable_features does not advertise %s: %v", flag, features)
		}
	}
	// MSC4354 is the flag the calling stack turns on: matrix-js-sdk names it
	// (UNSTABLE_MSC4354_STICKY_EVENTS) and Element Call reads it to choose `matrix_2_0` over
	// `compatibility`. Measured on the operator's deployment on 2026-12-17: a server that
	// implements sticky events without naming them kept one client writing the legacy dialect,
	// and the other client - which only speaks sticky and refuses a room with live legacy
	// members - disconnected itself 160 ms after sitting on the SFU.
	if features["org.matrix.msc4354"] != true {
		t.Errorf("unstable_features does not advertise org.matrix.msc4354, which is what tells a calling client this server delivers sticky events: %v", features)
	}
}

// TestCapabilities covers GET /v1/capabilities (and its v3 alias), which is how
// a client learns which room versions the server offers. The versions are
// advertised as "stable"/"unstable": a client treats a version it cannot match
// to a stable entry as one that has to be upgraded, and warns the user.
func TestCapabilities(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")

	resp := server.MustDo(http.MethodGet, "/_matrix/client/v1/capabilities", alice.Token, nil, http.StatusOK)
	caps, _ := resp.Body["capabilities"].(map[string]any)
	if caps == nil {
		t.Fatalf("no capabilities object: %s", resp.Raw)
	}
	versions, _ := caps["m.room_versions"].(map[string]any)
	if versions == nil {
		t.Fatalf("no m.room_versions: %s", resp.Raw)
	}
	def, _ := versions["default"].(string)
	if def == "" {
		t.Fatalf("m.room_versions has no default: %s", resp.Raw)
	}
	available, _ := versions["available"].(map[string]any)
	if len(available) == 0 {
		t.Fatalf("m.room_versions advertises no version: %s", resp.Raw)
	}
	for version, stability := range available {
		if stability != "stable" && stability != "unstable" {
			t.Errorf("room version %s is advertised as %v, want stable or unstable", version, stability)
		}
	}
	if available[def] != "stable" {
		t.Errorf("the default version %s is advertised as %v, want stable", def, available[def])
	}
	for _, version := range []string{"1", "10", "11"} {
		if available[version] != "stable" {
			t.Errorf("room version %s = %v, want stable", version, available[version])
		}
	}
	for _, capability := range []string{"m.change_password", "m.set_avatar_url", "m.whoami"} {
		entry, ok := caps[capability].(map[string]any)
		if !ok || entry["enabled"] != true {
			t.Errorf("%s = %v, want its enabled flag to be true", capability, caps[capability])
		}
	}

	// The v3 alias of the endpoint offers the same room versions.
	again := server.MustDo(http.MethodGet, "/_matrix/client/v3/capabilities", alice.Token, nil, http.StatusOK)
	againCaps, _ := again.Body["capabilities"].(map[string]any)
	againVersions, _ := againCaps["m.room_versions"].(map[string]any)
	if againVersions["default"] != def || !reflect.DeepEqual(againVersions["available"], versions["available"]) {
		t.Errorf("the v3 capabilities differ from v1: %s", again.Raw)
	}

	if resp := server.Do(http.MethodGet, "/_matrix/client/v1/capabilities", "", nil); resp.Status != http.StatusUnauthorized {
		t.Errorf("unauthenticated capabilities: got %d, want 401", resp.Status)
	}
}

// TestPublishedKeyDocumentStaysInsideTheValidityWindow covers a peer refusing a key
// document that is reachable and signed. The specification caps how far ahead a key
// document may be dated at a week, and peers enforce that cap against their own clock:
// dated exactly a week out, a few milliseconds of clock disagreement is enough for the
// peer to call the document invalid, which looks to an operator like a server whose keys
// cannot be found at all. The published window therefore has to sit inside the cap.
func TestPublishedKeyDocumentStaysInsideTheValidityWindow(t *testing.T) {
	server := NewServerWith(t, api.Config{AllowGuests: true, Federation: true})
	resp := server.MustDo(http.MethodGet, "/_matrix/key/v2/server", "", nil, http.StatusOK)

	validUntil, ok := resp.Body["valid_until_ts"].(float64)
	if !ok {
		t.Fatalf("valid_until_ts = %v, want a timestamp (%s)", resp.Body["valid_until_ts"], resp.Raw)
	}
	window := time.Duration(int64(validUntil)-time.Now().UnixMilli()) * time.Millisecond
	if window <= 0 {
		t.Errorf("the key document is already expired: the window from now is %s", window)
	}
	if margin := federation.MaxKeyValidity - window; margin < time.Hour {
		t.Errorf("the document is dated %s from now, only %s inside the %s cap peers enforce",
			window, margin, federation.MaxKeyValidity)
	}

	// The document has to verify as it is served, because it is the bytes that are
	// signed and not a re-encoding of them.
	if _, err := federation.VerifyKeyDocument(resp.Body, "test.server", time.Now().UnixMilli()); err != nil {
		t.Errorf("the published key document does not verify: %v", err)
	}
}
