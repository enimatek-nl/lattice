package federation

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// One `m.direct_to_device` EDU carries a payload per user *and* per device, so a server
// sharing a room with several people from another home answers for all of them in one
// batch: `messages` holds `{"@a:home": {"DEV-A": …}, "@b:home": {"DEV-B": …}}`. A receiver
// that walks the device maps without keeping the user attached - or that keys a row on the
// device id alone - files a key under the wrong name. Nothing is refused and nothing is
// logged; the key simply never reaches the device that needs it, and the room fills with
// "Unable to decrypt". This is the shape a real withheld round took: the device ids of one
// household account showed up on another account's messages.
//
// The property is therefore about the pair. A message addressed to `@bob:home / BOBONE`
// belongs to exactly one pair of names, and reading it back under any other pairing is the
// bug - including reading another user's device id as if it were one of the reader's own.

func TestOneBatchOfToDeviceMessagesKeepsEachUserWithItsOwnDevices(t *testing.T) {
	c := newCluster(t)
	one, two := c.one(), c.two()
	bob := two.register("bob", "rubberduck")
	carol := two.register("carol", "coltrane")

	edus := matrix.Array{matrix.Object{
		"edu_type": "m.direct_to_device",
		"content": matrix.Object{
			"message_id": "two-users-1",
			"type":       matrix.TypeRoomKey,
			"sender":     "@emblema:" + one.name,
			"messages": matrix.Object{
				bob.UserID: matrix.Object{
					bob.DeviceID: payload("session-for-bob-real"),
					"BOBONE":     payload("session-for-bob-other"),
				},
				carol.UserID: matrix.Object{
					carol.DeviceID: payload("session-for-carol-real"),
					"CAROLONE":     payload("session-for-carol-other"),
				},
			},
		},
	}}
	if _, failure := sendTransaction(t, one, two.name, "todevice-two-users", transactionBody(one.name, matrix.Array{}, edus)); failure != nil {
		t.Fatalf("%s refused the transaction: %d %s %s", two.name, failure.Status, failure.Code, failure.Message)
	}

	// What a pair of names reads back must be the payload written for that pair and
	// nothing else. Reading through the repository is the honest way: the sync of a
	// session can only ever ask for its own pair, so it cannot show a row filed under a
	// stranger.
	read := func(userID, deviceID string) []string {
		rows, err := two.db.ToDeviceRepo.Pending(userID, deviceID, 0, 50)
		if err != nil {
			t.Fatalf("reading the messages of %s / %s: %v", userID, deviceID, err)
		}
		var seen []string
		for _, row := range rows {
			if row.TargetID != userID {
				t.Errorf("a message read as %s / %s is filed under %s: one batch named two users and they were filed together",
					userID, deviceID, row.TargetID)
			}
			if row.TargetDevice != deviceID && row.TargetDevice != "*" {
				t.Errorf("a message read as %s / %s carries the device %s", userID, deviceID, row.TargetDevice)
			}
			seen = append(seen, sessionOf(t, row))
		}
		return seen
	}
	exactly := func(want string, got []string) bool {
		return len(got) == 1 && got[0] == want
	}
	if got := read(bob.UserID, bob.DeviceID); !exactly("session-for-bob-real", got) {
		t.Errorf("%s / %s reads %v, want its own payload alone", bob.UserID, bob.DeviceID, got)
	}
	if got := read(bob.UserID, "BOBONE"); !exactly("session-for-bob-other", got) {
		t.Errorf("the second device of %s reads %v, want its own payload alone", bob.UserID, got)
	}
	if got := read(carol.UserID, carol.DeviceID); !exactly("session-for-carol-real", got) {
		t.Errorf("%s / %s reads %v, want its own payload alone", carol.UserID, carol.DeviceID, got)
	}
	if got := read(carol.UserID, "CAROLONE"); !exactly("session-for-carol-other", got) {
		t.Errorf("the second device of %s reads %v, want its own payload alone", carol.UserID, got)
	}
	// A device id is not unique across users in practice, and it must not be treated as
	// if it were: another user's device name yields nothing, not their key.
	if got := read(carol.UserID, "BOBONE"); len(got) != 0 {
		t.Errorf("%s reading the device name %s of another user gets %v, want nothing", carol.UserID, "BOBONE", got)
	}
	if got := read(bob.UserID, "CAROLONE"); len(got) != 0 {
		t.Errorf("%s reading the device name %s of another user gets %v, want nothing", bob.UserID, "CAROLONE", got)
	}

	// And the payloads still arrive where they belong: each session's sync carries its
	// own Olm message, from the sender who wrote it, and none of the other person's.
	for _, tc := range []struct {
		sess *session
		want string
	}{
		{bob, "session-for-bob-real"},
		{carol, "session-for-carol-real"},
	} {
		got := syncOnce(t, two, tc.sess, "")
		if got.ToDevice == nil || len(got.ToDevice.Events) != 1 {
			t.Fatalf("%s received %v, want its own one message", tc.sess.UserID, got.ToDevice)
		}
		event := got.ToDevice.Events[0]
		if event.Sender != "@emblema:"+one.name {
			t.Errorf("%s receives a message from %s, which is not who wrote it", tc.sess.UserID, event.Sender)
		}
		if session := sessionOf(t, &persist.ToDevice{Content: string(event.Content)}); session != tc.want {
			t.Errorf("%s receives %s, want %s", tc.sess.UserID, session, tc.want)
		}
	}
}

func payload(sessionID string) matrix.Object {
	return matrix.Object{"algorithm": "m.megolm.v1.aes-sha2", "session_id": sessionID}
}

// sessionOf pulls the session id out of a stored or delivered message, which is what says
// who a payload was written for.
func sessionOf(t *testing.T, row *persist.ToDevice) string {
	t.Helper()
	var content matrix.Object
	if err := json.Unmarshal([]byte(row.Content), &content); err != nil {
		t.Fatalf("the stored message %q does not parse: %v", row.Content, err)
	}
	session, _ := content["session_id"].(string)
	return session
}

// The other half of the same accident: the device list a peer encrypts for comes from
// POST /_matrix/federation/v1/user/keys/query, which answers for several users of this
// server in one object. If a device of one person is reported under another person's name,
// the peer sends that person's Olm key to a device id they do not own - and every message
// is withheld with m.no_olm, because the device that would answer is not the device that
// was asked. The question here is the one that was really asked: two household accounts at
// once, one of them holding more than one device.
func TestAKeyQuestionAboutTwoUsersOfOneServerKeepsThemApart(t *testing.T) {
	c := newCluster(t)
	one, two := c.one(), c.two()
	alice := one.register("alice", "rubberduck")
	bob := two.register("bob", "rubberduck")
	carol := two.register("carol", "coltrane")

	// A second device for bob, because the accident named a device of one household
	// account while asking about another.
	second := two.mustDo(http.StatusOK, http.MethodPost, "/_matrix/client/v3/login", "", matrix.Object{
		"type": "m.login.password",
		"identifier": matrix.Object{
			"type": "m.id.user", "user": bob.UserID,
		},
		"password": "rubberduck",
	})
	bobTwo := &session{
		UserID:   bob.UserID,
		DeviceID: second.stringField("device_id"),
		Token:    second.stringField("access_token"),
	}
	if bobTwo.DeviceID == "" || bobTwo.DeviceID == bob.DeviceID {
		t.Fatalf("the second login of %s gave device %q, want a new one besides %s",
			bob.UserID, bobTwo.DeviceID, bob.DeviceID)
	}

	for _, sess := range []*session{bob, bobTwo, carol} {
		two.uploadDeviceKeys(sess, signedDeviceKeys(t, sess))
	}

	result, err := one.svc.QueryKeys(context.Background(), alice.UserID, map[string][]string{
		bob.UserID:   nil,
		carol.UserID: nil,
	})
	if err != nil {
		t.Fatalf("asking %s for the devices of two of its users: %v", two.name, err)
	}
	bobs := result.DeviceKeys[bob.UserID]
	carols := result.DeviceKeys[carol.UserID]
	if len(bobs) != 2 {
		t.Errorf("%s is answered with %d devices (%v), want the two it holds", bob.UserID, len(bobs), keysOfObjects(bobs))
	}
	if len(carols) != 1 {
		t.Errorf("%s is answered with %d devices (%v), want the one it holds", carol.UserID, len(carols), keysOfObjects(carols))
	}
	for _, entry := range []struct {
		who     string
		devices map[string]matrix.Object
		held    []string
	}{
		{bob.UserID, bobs, []string{bob.DeviceID, bobTwo.DeviceID}},
		{carol.UserID, carols, []string{carol.DeviceID}},
	} {
		for deviceID := range entry.devices {
			if !contains(entry.held, deviceID) {
				t.Errorf("%s is reported with device %s, which it does not hold: the answer mixed two accounts",
					entry.who, deviceID)
			}
			key := entry.devices[deviceID]
			if got, _ := key["user_id"].(string); got != entry.who {
				t.Errorf("the device key filed under %s names %s inside", entry.who, got)
			}
			if got, _ := key["device_id"].(string); got != deviceID {
				t.Errorf("the device key filed under %s / %s names device %s inside", entry.who, deviceID, got)
			}
		}
	}
}

func keysOfObjects(object map[string]matrix.Object) []string {
	out := make([]string, 0, len(object))
	for key := range object {
		out = append(out, key)
	}
	return out
}
