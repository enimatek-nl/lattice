package service

import (
	"runtime"

	"github.com/enimatek-nl/lattice/internal/matrix"
)

// LatticeVersion is the version string of this homeserver implementation.
const LatticeVersion = "0.2.71"

// UnstableFeatures lists the spec features this server advertises, keyed by the
// feature identifier used by /versions.
var UnstableFeatures = map[string]bool{
	"org.matrix.msc3026": true, // blank user IDs
	"org.matrix.msc3440": true, // sync without filter
	"org.matrix.msc3890": true, // membership endpoints accept ?user_id=
	"org.matrix.msc4222": true, // GET /rooms/{roomId}/joined_members
	// MSC4140's delayed events are served under the unstable path this flag names, and a
	// client that asks before using one - matrix-rust-sdk among them - reads exactly this.
	"org.matrix.msc4140": true,
	// MSC4354's sticky events are served in full - accepted on `/send` under both spellings of
	// the duration parameter, delivered by `/sync`'s sticky section when the timeline cannot
	// carry them, and caught up to a peer's newly joined server - and this flag is what a
	// calling client asks before using them: matrix-js-sdk names it
	// (`UNSTABLE_MSC4354_STICKY_EVENTS`) and Element Call reads it to choose the sticky-event
	// mode over the legacy state-event one. Omitting it while implementing the endpoint is not
	// neutral: measured 2026-12-17, it kept one client in the household writing the legacy
	// dialect, and the other - sticky-only, and refusing a room with live legacy members -
	// left the call 160 ms after sitting on the SFU.
	"org.matrix.msc4354": true,
	// Simplified sliding sync is served at /v4/sync and under this unstable name. MSC4186
	// names this flag, and it is what a client that has to ask before using an unstable
	// path reads.
	"org.matrix.simplified_msc3575": true,
	// The same MSC's answer, at the stable path, is what the flag below means to the
	// clients that ask: matrix-rust-sdk discovers Version::Stable from
	// "org.matrix.simplified_msc3575.stable" and Version::Unstable from the flag above,
	// preferring the stable one when both are present. Without it a discovering client
	// stays on the unstable path it has no reason to prefer; with it, it posts to
	// /v4/sync, which is where this server answers MSC4186 as merged. Both are true here,
	// because both paths serve the same implementation.
	"org.matrix.simplified_msc3575.stable": true,
	// MSC4508 asks a server to advertise each sliding sync extension it answers as specified,
	// under the ".stable" flag, without waiting for the spec revision that carries it. Both
	// flags below name an extension served at the stable path under its unprefixed key.
	//
	// e2ee (MSC4543) is answered as accepted: the two Required key fields are always there,
	// with an empty list where there is nothing to list.
	"org.matrix.msc4543.stable": true,
	// to_device (MSC4538): messages under `messages`, next_batch alongside them, and a limit
	// that is not a positive integer refused with M_BAD_JSON. The unstable path keeps the
	// Synapse shape under `events`, which that MSC leaves to it.
	"org.matrix.msc4538.stable": true,
	// typing (MSC4508) and receipts (MSC4551) answer a room as the bare value - {"user_ids":
	// [...]} and the content of an m.receipt - on the stable path, and as the wrapped
	// m.typing / m.receipt event on the unstable one where their clients expect it.
	"org.matrix.msc4508.stable": true,
	"org.matrix.msc4551.stable": true,
}

// unstableFeaturesCopy returns a copy suitable for serialisation.
//
// Two of the flags are conditional, and the condition is a fact about the deployment rather
// than about the code: MatrixRTC discovery and the LiveKit transport are advertised only by a
// server that has an SFU to announce. Advertising them without one invites a client to ask for
// a token from an endpoint that does not exist, which is a call that fails in a way nobody can
// read.
//
// Both flags are the `.stable` spelling. MSC4143 and MSC4195 say a server that serves the
// stable paths before the spec revision carrying them should say so with exactly these names,
// so a client that has to ask before using the endpoints finds them at the unprefixed path -
// which is the whole of Lattice's MatrixRTC surface: no unstable twins, no legacy service.
func (s *Service) unstableFeaturesCopy() map[string]bool {
	features := make(map[string]bool, len(UnstableFeatures)+2)
	for name, enabled := range UnstableFeatures {
		features[name] = enabled
	}
	if s.livekit != nil {
		features["org.matrix.msc4143.stable"] = true
		features["org.matrix.msc4195.stable"] = true
	}
	return features
}

// ServerVersion names this implementation the way clients and proxies quote it:
// "Lattice/0.2.6", the shape Synapse has always answered with ("Synapse/1.123.0").
//
// It deliberately says nothing about the Go runtime. This string ends up in bug reports and in
// the lines operators paste into a chat, and the runtime is a property of the build that the
// startup log already carries - the two change on different days.
func (s *Service) ServerVersion() string {
	return "Lattice/" + LatticeVersion
}

// BuildRuntime names the Go runtime and the platform the binary was built for, which is what a
// startup line is for.
func BuildRuntime() string {
	return runtime.Version() + " " + runtime.GOOS + "/" + runtime.GOARCH
}

// SpecVersions lists the client-server specification revisions this server
// claims to implement.
var SpecVersions = []string{
	"v1.0", "v1.1", "v1.2", "v1.3", "v1.4", "v1.5", "v1.6", "v1.7", "v1.8",
	"v1.9", "v1.10", "v1.11",
}

// Versions implements GET /_matrix/client/versions.
func (s *Service) Versions() map[string]any {
	return map[string]any{
		"versions": SpecVersions,
		// Not in the schema, and every implementation answers it: Synapse, Construct,
		// Dendrite. A client bug report and a proxy log line both start with this string, so
		// leaving it out meant proving which release a container ran by its image id - twice,
		// while releasing 0.2.5 and 0.2.6. It is also what makes the release job's rule real:
		// that job refuses a tag whose number differs from LatticeVersion, a comparison the
		// wire could never contradict without this field.
		"server_version":    s.ServerVersion(),
		"unstable_features": s.unstableFeaturesCopy(),
		// A client creating a room without naming a version needs to know which one
		// it is getting: room versions change event ids, and a client that guesses
		// wrong cannot verify what the server sent.
		"default_room_version": DefaultRoomVersion,
	}
}

// LoginFlow describes one supported login flow.
type LoginFlow struct {
	Type string `json:"type"`
}

// LoginFlows implements GET /_matrix/client/v3/login.
func (s *Service) LoginFlows() map[string]any {
	flows := []LoginFlow{{Type: "m.login.password"}}
	return map[string]any{
		"flows":                       flows,
		"m.login.password":            map[string]any{},
		"m.login.application_service": map[string]any{},
	}
}

// Capabilities implements GET /_matrix/client/v1/capabilities.
//
// The room version values are the strings "stable" and "unstable", not the "1"
// that early implementations of this endpoint used: a client that cannot match
// its room version to a stable entry tells the user the room needs an upgrade.
// Lattice creates and stores every version it lists here and applies one set of
// state and redaction rules to all of them; it does not vary them per version.
func (s *Service) Capabilities() matrix.Object {
	available := make(map[string]string, len(s.roomVersions))
	for _, version := range s.roomVersions {
		available[version] = "stable"
	}
	return matrix.Object{
		"capabilities": map[string]any{
			"m.room_versions": map[string]any{
				"default":   DefaultRoomVersion,
				"available": available,
			},
			"m.change_password": map[string]bool{"enabled": true},
			"m.set_avatar_url":  map[string]bool{"enabled": true},
			"m.whoami":          map[string]bool{"enabled": true},
		},
	}
}

// HomeServerConfiguration returns the well-known client document: the base URL clients should
// talk to, and — when an SFU is configured — the call transport they need to place a call. The
// same document is returned by /login and /register.
//
// The call entry carries `url` and `server_name`, and deliberately no `livekit_service_url`: that
// field names a standalone LiveKit JWT service, and here this server is the token issuer. Pointing
// at a service that does not exist would turn a missing transport into a 404 somewhere else, and
// the operator would be left comparing two error messages instead of reading one. docs/LEGACY.md
// records which clients that leaves behind, because that is the honest place for it.
func (s *Service) HomeServerConfiguration() matrix.Object {
	cfg := matrix.Object{
		"m.homeserver": matrix.Object{"base_url": s.PublicBaseURL()},
	}
	if foci := s.RTCFoci(); len(foci) > 0 {
		cfg[RTCFociWellKnownKey] = foci
	}
	return cfg
}

// PublicBaseURL is the URL clients should reach this homeserver on, as
// published in the discovery documents.
func (s *Service) PublicBaseURL() string {
	if s.publicBaseURL != "" {
		return s.publicBaseURL
	}
	return "https://" + s.serverName
}
