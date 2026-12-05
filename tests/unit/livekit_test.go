package unit

// The arithmetic of calling, tested against the numbers the specifications publish.
//
// These are the parts of the feature whose failure nobody sees: a room name that drifts by one
// byte splits a call into two LiveKit rooms and the participants simply hear nothing, and a
// stickiness that is anchored on the wrong timestamp lets a client hold a membership open for a
// year. Neither is visible in a log, so both are pinned here against vectors that came from
// somewhere else than this repository.

import (
	"strings"
	"testing"
	"time"

	"github.com/enimatek-nl/lattice/internal/persist"
	"github.com/enimatek-nl/lattice/internal/service"
)

// TestLiveKitDerivationsMatchThePublishedVectors checks the two hashes MSC4195 defines against
// the vectors in its own appendix - vectors generated outside this code, with openssl.
//
// A derivation that changes quietly is the worst failure this feature can have: two participants
// end up in different LiveKit rooms, every client believes it connected, and the call is silent.
func TestLiveKitDerivationsMatchThePublishedVectors(t *testing.T) {
	cases := []struct {
		name   string
		derive func(string, string) (string, error)
		first  string
		second string
		want   string
	}{
		{
			name:   "room name",
			derive: service.LiveKitRoomName,
			first:  "!roomid:example.com", second: "slot1234",
			want: "O8437W3+jmzMVjoIP3tNwbm+XxHQk2iKpOA7aqw3qSc",
		},
		{
			name:   "participant identity",
			derive: service.LiveKitParticipantIdentity,
			first:  "@alice:example.com", second: "memberABC",
			want: "M3VnsLXrkbxIDINXO64u8PZzFyD9ZYFiQULR2dshWYs",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.derive(tc.first, tc.second)
			if err != nil {
				t.Fatalf("deriving: %v", err)
			}
			if got != tc.want {
				t.Errorf("derived %q, the MSC's vector is %q", got, tc.want)
			}
		})
	}
}

// TestLiveKitDerivationsSeparateWhatTheyMust pins the two MUSTs of MSC4195 that the shape of the
// hash is there to guarantee.
func TestLiveKitDerivationsSeparateWhatTheyMust(t *testing.T) {
	first, err := service.LiveKitRoomName("!room:example.com", "slotA")
	if err != nil {
		t.Fatalf("deriving: %v", err)
	}
	otherSlot, err := service.LiveKitRoomName("!room:example.com", "slotB")
	if err != nil {
		t.Fatalf("deriving: %v", err)
	}
	if first == otherSlot {
		t.Error("two slots of one room derive the same LiveKit room: the two calls would share one room on the SFU")
	}
	otherRoom, err := service.LiveKitRoomName("!other:example.com", "slotA")
	if err != nil {
		t.Fatalf("deriving: %v", err)
	}
	if first == otherRoom {
		t.Error("two rooms derive the same LiveKit room")
	}

	// Two members of one slot must land in the same LiveKit room, which follows from the name
	// naming only the room and the slot - stated here so a future "improvement" that mixes the
	// member into the room name has to pass this first.
	third, err := service.LiveKitRoomName("!room:example.com", "slotA")
	if err != nil {
		t.Fatalf("deriving: %v", err)
	}
	if third != first {
		t.Error("the same slot derived two LiveKit room names: the members of one call would be split")
	}

	// Identities, by contrast, must not collide between users holding the same member id.
	alice, err := service.LiveKitParticipantIdentity("@alice:example.com", "same")
	if err != nil {
		t.Fatalf("deriving: %v", err)
	}
	bob, err := service.LiveKitParticipantIdentity("@bob:example.com", "same")
	if err != nil {
		t.Fatalf("deriving: %v", err)
	}
	if alice == bob {
		t.Error("two users with the same member id derive one identity: the sender is in the hash to prevent exactly this")
	}
}

func TestStickyExpiryClampsAndAnchors(t *testing.T) {
	const hour = int64(3_600_000)
	cases := []struct {
		name       string
		received   int64
		origin     int64
		duration   int64
		wantExpiry int64
	}{
		{
			name: "no duration is no stickiness",
		},
		{
			// A negative duration is refused at the endpoint; the storage helper refuses it too,
			// because an event whose expiry is already past is indistinguishable from an expired
			// one, and would be delivered once before vanishing.
			name: "a negative duration is no stickiness", duration: -1, wantExpiry: 0,
		},
		{
			name: "an event stamped in the future cannot outlive when it arrived",
			// MSC4354: the start is min(received_ts, origin_server_ts). This is the whole of the
			// defence against a peer or a client that writes its own clock.
			received: 1_000_000, origin: 9_000_000, duration: 500,
			wantExpiry: 1_000_500,
		},
		{
			name:     "a duration over the hour is clamped to it",
			received: 1_000_000, origin: 1_000_000, duration: 86_400_000,
			wantExpiry: 1_000_000 + hour,
		},
		{
			name:     "the hour exactly is allowed",
			received: 1_000_000, origin: 1_000_000, duration: hour,
			wantExpiry: 1_000_000 + hour,
		},
		{
			name:     "an origin timestamp in the past starts the clock there",
			received: 5_000_000, origin: 4_000_000, duration: 1_000,
			wantExpiry: 4_001_000,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := persist.StickyExpiry(tc.received, tc.origin, tc.duration)
			if got != tc.wantExpiry {
				t.Errorf("expiry is %d, want %d", got, tc.wantExpiry)
			}
		})
	}
}

// TestStickyDurationIsReadFromTheSignedForm checks the reader a redaction and a sync both depend
// on: the duration lives at the top level of the PDU, not in the content.
func TestStickyDurationIsReadFromTheSignedForm(t *testing.T) {
	cases := []struct {
		name   string
		stored string
		want   int64
	}{
		{name: "no event", stored: "", want: 0},
		{name: "an ordinary event", stored: `{"type":"m.room.message","content":{}}`, want: 0},
		{name: "a sticky event", stored: `{"type":"m.rtc.member","sticky":{"duration_ms":600000},"content":{}}`, want: 600000},
		{name: "a sticky object with no duration is not useful, but it is allowed",
			stored: `{"type":"m.rtc.member","sticky":{},"content":{}}`, want: 0},
		{name: "content that only mentions stickiness is not stickiness",
			stored: `{"type":"m.rtc.member","content":{"sticky":{"duration_ms":600000}}}`, want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := persist.StickyDurationOf(tc.stored); got != tc.want {
				t.Errorf("read %d, want %d", got, tc.want)
			}
		})
	}
}

// TestLiveKitConfigurationIsRefusedAtStartUp is about where the error surfaces. A deployment that
// starts with half a configuration answers every call attempt with a media failure an hour later;
// a deployment that refuses to start tells the operator which flag is missing, now.
func TestLiveKitConfigurationIsRefusedAtStartUp(t *testing.T) {
	cases := []struct {
		name     string
		url      string
		key      string
		secret   string
		wantErr  bool
		mentions string
		off      bool
	}{
		{name: "nothing named, so calling is off", url: "", key: "", secret: "", off: true},
		{
			name: "a url with no credentials", url: "wss://livekit.example", wantErr: true, mentions: "livekit-key",
		},
		{
			name: "a secret with no key id", url: "wss://livekit.example", secret: "s3cret", wantErr: true, mentions: "livekit-key",
		},
		{
			name: "a key with no secret", url: "wss://livekit.example", key: "APItest", wantErr: true, mentions: "livekit-secret",
		},
		{
			name: "a url with no host", url: "wss://", key: "APItest", secret: "s3cret", wantErr: true, mentions: "livekit-url",
		},
		{
			name: "plain ws is refused", url: "ws://livekit.example", key: "APItest", secret: "s3cret", wantErr: true, mentions: "ws",
		},
		{
			name: "an https origin is accepted: that is what a proxy listens on",
			url:  "https://livekit.example", key: "APItest", secret: "s3cret",
		},
		{
			name: "wss is the spelling the SFU speaks", url: "wss://livekit.example:7880", key: "APItest", secret: "s3cret",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			config, err := service.ValidateLiveKit(tc.url, tc.key, tc.secret)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("a configuration with url=%q key=%q secret=%q was accepted", tc.url, tc.key, tc.secret)
				}
				if tc.mentions != "" && !contains(err.Error(), tc.mentions) {
					t.Errorf("the error does not name %q, so an operator cannot act on it: %v", tc.mentions, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("a complete configuration was refused: %v", err)
			}
			if tc.off {
				if config != nil {
					t.Errorf("an empty configuration produced %v; no SFU means no SFU", config)
				}
				return
			}
			if config.URL != tc.url {
				t.Errorf("the announced URL is %q, the operator typed %q", config.URL, tc.url)
			}
		})
	}
}

func contains(haystack, needle string) bool { return strings.Contains(haystack, needle) }

// TestLiveKitTokenLifetimeSaysWhatItDefaultsTo keeps the default expiry a stated number: the
// reconcile loop and the token's life have to agree, and a silent change to one without the other
// leaves either a participant connected past their membership or a call cut short.
func TestLiveKitTokenLifetimeSaysWhatItDefaultsTo(t *testing.T) {
	if service.DefaultLiveKitTokenTTL != time.Hour {
		t.Errorf("the default token life is %v; MSC4354's sticky ceiling is an hour and a token must not outlive the membership that justifies it",
			service.DefaultLiveKitTokenTTL)
	}
}
