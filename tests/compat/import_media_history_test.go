package compat

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enimatek-nl/lattice/internal/api"
	"github.com/enimatek-nl/lattice/internal/cli"
	"github.com/enimatek-nl/lattice/internal/persist"
	"github.com/enimatek-nl/lattice/internal/service"
	"github.com/enimatek-nl/lattice/tests/fixtures"
)

// The two sections that carry what lives outside the account: the bytes of the old server's content
// store, and the conversation of its rooms. Both belong to the server rather than to a person, both
// run after the accounts, and both are opt-in because each can carry a great deal more than a
// migration of rows.
//
// docs/IMPORT-PLAN.md numbers them M11 (content) and M12 (the timeline window).

// contentFixture is alice's Synapse with a content store and a conversation.
//
// The media are chosen so that every rule of a selection has something to decide on: an avatar the
// room's state points at and that is older than any window (a picture a person sees every day does
// not age out), a recent photo nobody references, an old file nobody references, content that was
// quarantined, and a file whose row is gone. The rooms hold messages inside the window and messages
// two years outside it, so a window can be told apart from a copy.
func contentFixture(t *testing.T) string {
	t.Helper()
	user := fixtures.SynapseUser{
		Localpart: "alice", PasswordHash: synapseHash(t, takenOverPassword, ""),
		DisplayName: "Alice Ajoulade", Devices: 1, Tokens: 1,
		Rooms: []fixtures.SynapseRoom{
			{ID: "!dwelling:matrix.test", Name: "The Rabbit Hole", Avatar: "FVgrKYOVRXxSmTkJrQbKHmsT",
				Messages: 3, OldMessages: 2,
				Members: []string{"@beth:other.example", "@carol:other.example"}},
			{ID: "!meeting:matrix.test", Name: "Tuesday Standing", Messages: 1,
				Members: []string{"@beth:other.example"}},
		},
	}
	path := filepath.Join(t.TempDir(), "homeserver-copy.db")
	source := fixtures.Synapse{
		Domain: synapseDomain, SchemaVersion: 95, DeviceListStream: 1211,
		Accounts: []fixtures.SynapseUser{user},
		Media: []fixtures.SynapseMedia{
			{MediaID: "FVgrKYOVRXxSmTkJrQbKHmsT", Body: pngFixture, ContentType: "image/png",
				FileName: "hole.png", AgeDays: 400},
			{MediaID: "recentphoto00000000000001", Body: "a photograph of last week", ContentType: "image/jpeg",
				FileName: "last-week.jpg", AgeDays: 2},
			{MediaID: "ancientfile00000000000001", Body: "a file from before", ContentType: "application/pdf",
				FileName: "old.pdf", AgeDays: 500},
			{MediaID: "quarantined000000000001", Body: "content a moderator removed", ContentType: "image/png",
				FileName: "no.png", AgeDays: 1, Quarantined: true},
			{MediaID: "norowhere00000000000001", Body: "bytes nobody describes", AgeDays: 3, NoRow: true},
			// A preview the old server fetched for a link: another tree, another owner, and not
			// something this migration lost.
			{MediaID: "2026-12-05_preview000001", ContentType: "text/html", AgeDays: 1, URLCache: true},
		},
	}
	if err := source.Build(path); err != nil {
		t.Fatalf("building the fixture Synapse: %v", err)
	}
	return path
}

// pngFixture is a one-pixel PNG, so that a content type an importer guesses has something real to
// guess from and a thumbnail endpoint has an image to scale.
const pngFixture = "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06" +
	"\x00\x00\x00\x1f\x15\xc4\x89\x00\x00\x00\nIDATx\x9cc\x00\x01\x00\x00\x05\x00\x01\r\n-\xb4" +
	"\x00\x00\x00\x00IEND\xaeB`\x82"

// TestImportSynapseCarriesThePicturesTheRoomsPointAt is the avatars mode: the small selection whose
// absence a person notices first.
//
// The room's avatar is referenced by state this server now holds, so the mxc URI in that state has
// to resolve here afterwards. That is the whole test, and it is only true because the content is
// written under the id the state already names - a migration that renamed the ids would leave every
// picture pointing at a server that is gone.
func TestImportSynapseCarriesThePicturesTheRoomsPointAt(t *testing.T) {
	database := filepath.Join(t.TempDir(), "lattice.db")
	source := contentFixture(t)

	out := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
		"-db", database, "-server-name", synapseDomain,
		"-media", "avatars", "-media-store", fixtures.MediaStorePath(source))
	for _, want := range []string{"content: 1 piece(s) written", "stayed behind"} {
		if !strings.Contains(out, want) {
			t.Errorf("the run did not report %q:\n%s", want, out)
		}
	}
	// What stayed behind is as much of the answer as what travelled: an operator deciding whether
	// to raise a cap reads the reasons, not the count.
	for _, want := range []string{"not pointed at by any imported state or account data",
		"quarantined by the old server", "a url_cache preview, which belongs to the site the link names"} {
		if !strings.Contains(out, want) {
			t.Errorf("the run did not say what stayed behind (%s):\n%s", want, out)
		}
	}

	// The bytes went to the directory beside the database, which is the directory the server itself
	// looks at, and neither command was told where: the rule is one rule. A takeover that wrote the
	// pictures somewhere else would produce media ids that resolve to nothing anybody reads.
	mediaDir := filepath.Join(filepath.Dir(database), "media")
	db := openTarget(t, database)
	media, err := db.MediaRepo.Get(synapseDomain, "FVgrKYOVRXxSmTkJrQbKHmsT")
	if err != nil {
		t.Fatalf("the room avatar did not arrive: %v", err)
	}
	if media.Storage != persist.MediaStorageFile {
		t.Errorf("the imported content arrived with storage %q: an import is exactly the moment to write files",
			media.Storage)
	}
	if len(media.Blob) != 0 {
		t.Error("the imported content also kept a copy inside its row, so the database grew by what the directory holds")
	}
	sum := sha256.Sum256([]byte(pngFixture))
	if media.SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("the row's hash is %q, not the hash of the bytes that travelled", media.SHA256)
	}
	if len(media.StorageKey) < 4 {
		t.Fatalf("the row names no file: %q", media.StorageKey)
	}
	stored := filepath.Join(mediaDir, media.StorageKey[:2], media.StorageKey[2:4], media.StorageKey[4:])
	if body, readErr := os.ReadFile(stored); readErr != nil || string(body) != pngFixture {
		t.Errorf("the avatar is not in %s where the server will look (err %v)", stored, readErr)
	}
	if media.ContentType != "image/png" {
		t.Errorf("the avatar arrived as %q: a picture with the wrong type is a broken image in a client",
			media.ContentType)
	}
	if media.Origin != synapseDomain {
		t.Errorf("the content is filed under %q, not the domain the state names", media.Origin)
	}
	// The unreferenced files stayed where they were: avatars mode is a selection, not a copy.
	if _, err := db.MediaRepo.Get(synapseDomain, "ancientfile00000000000001"); !persist.IsNotFound(err) {
		t.Errorf("an unreferenced old file was carried by a run that was told to carry avatars (err %v)", err)
	}

	// The visible proof: the URI the imported state carries resolves on this server, with its type
	// and its bytes.
	server := NewServerWithDatabase(t, database, api.Config{ServerName: synapseDomain},
		service.WithMediaDir(mediaDir))
	response := server.MustDo(http.MethodGet,
		"/_matrix/media/v3/download/"+synapseDomain+"/FVgrKYOVRXxSmTkJrQbKHmsT", "", nil, http.StatusOK)
	if string(response.Raw) != pngFixture {
		t.Errorf("the avatar the room points at serves %d bytes of %q", len(response.Raw), response.Raw)
	}
	if got := response.Headers.Get("Content-Type"); !strings.HasPrefix(got, "image/png") {
		t.Errorf("the avatar is served as %q", got)
	}

	// The room's state really is what named the file, so the reference and the content cannot
	// drift apart: read the URL out of the state and ask for exactly that.
	content, err := db.StateRepo.Content("!dwelling:matrix.test", "m.room.avatar", "")
	if err != nil {
		t.Fatalf("the imported room has no avatar state: %v", err)
	}
	var avatar struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(content, &avatar); err != nil || !strings.HasPrefix(avatar.URL,
		"mxc://"+synapseDomain+"/FVgrKYOVRXxSmTkJrQbKHmsT") {
		t.Fatalf("the room's avatar URL is %q: the state and the content it names have to agree", string(content))
	}
}

// TestImportSynapseContentWindowAndCap covers the two levers a large store needs: the window that
// decides by age, and the cap that decides by size. Neither is a nicety - an operator with 19 GB of
// video cannot carry it, and a run that filled the disk halfway through would be worse than one
// that refused to start.
func TestImportSynapseContentWindowAndCap(t *testing.T) {
	source := contentFixture(t)

	recent := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
		"-db", filepath.Join(t.TempDir(), "lattice.db"), "-server-name", synapseDomain,
		"-media", "recent", "-media-since", "30d", "-media-store", fixtures.MediaStorePath(source))
	// The recent photo travels, the 500-day file does not, and the 400-day avatar travels anyway:
	// what a person sees on every room list is not aged out by a window meant for attachments.
	for _, want := range []string{"content: 3 piece(s) written"} {
		if !strings.Contains(recent, want) {
			t.Errorf("the windowed run reported something else:\n%s", recent)
		}
	}
	if strings.Contains(recent, "ancientfile00000000000001") {
		t.Errorf("the window let a 500-day-old file through:\n%s", recent)
	}

	// A dry run answers the size question before the bytes move, which is the question an operator
	// with a big store actually asks.
	dry := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-dry-run",
		"-db", filepath.Join(t.TempDir(), "untouched.db"), "-server-name", synapseDomain,
		"-media", "all", "-media-max", "1kB", "-media-store", fixtures.MediaStorePath(source))
	if !strings.Contains(dry, "would travel") || !strings.Contains(dry, "of 5 file(s) in the store") {
		t.Errorf("the dry run did not size the selection:\n%s", dry)
	}

	// The window gets the same answer before the write, because "how much is 90 days" is not
	// something a report tells you afterwards.
	window := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-dry-run",
		"-db", filepath.Join(t.TempDir(), "untouched2.db"), "-server-name", synapseDomain,
		"-history-since", "90d")
	if !strings.Contains(window, "timeline: 4 event(s) in 2 room(s)") {
		t.Errorf("the dry run did not size the window:\n%s", window)
	}
	if strings.Contains(window, "7 event") {
		t.Errorf("the sizing counted the messages outside the window:\n%s", window)
	}
	if _, err := os.Stat(filepath.Join(t.TempDir(), "untouched.db")); !os.IsNotExist(err) {
		t.Error("a dry run created a database")
	}

	capped := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
		"-db", filepath.Join(t.TempDir(), "capped.db"), "-server-name", synapseDomain,
		"-media", "all", "-media-max", "40", "-media-store", fixtures.MediaStorePath(source))
	if !strings.Contains(capped, "over the size cap") {
		t.Errorf("a run with a cap did not say what the cap refused:\n%s", capped)
	}

	// A content run that cannot find the store says so instead of reporting an empty migration: the
	// two must not read the same, or a wrong path looks like a server with no pictures.
	missing := operatorFails(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
		"-db", filepath.Join(t.TempDir(), "nowhere.db"), "-server-name", synapseDomain,
		"-media", "avatars", "-media-store", filepath.Join(t.TempDir(), "no-such-store"))
	if !strings.Contains(missing, "no-such-store") {
		t.Errorf("a run with a wrong store path did not name it:\n%s", missing)
	}
}

// TestImportSynapseCarriesTheConversationOfTheWindow is M12: scrolling back in a migrated room shows
// what was said there, as far back as the operator asked for, and no further.
//
// The messages are stored as ordinary events rather than as the outliers the state is stored as,
// because every timeline read filters not_in_timeline away - and because a room whose past shows but
// whose newest event is a phantom leaf forks as soon as anybody speaks. The test therefore sends a
// message afterwards: the graph has to have been repaired, not merely filled.
func TestImportSynapseCarriesTheConversationOfTheWindow(t *testing.T) {
	database := filepath.Join(t.TempDir(), "lattice.db")
	source := contentFixture(t)

	out := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
		"-db", database, "-server-name", synapseDomain, "-history-since", "90d")
	for _, want := range []string{"timeline: 4 event(s) written into 2 room(s)"} {
		if !strings.Contains(out, want) {
			t.Errorf("the run did not report the window it carried:\n%s", out)
		}
	}

	db := openTarget(t, database)
	// The carried message is a message: in the timeline, of the right type, with the sender and the
	// text intact.
	// A timeline read is the honest check on storage: it filters not_in_timeline away, so an event
	// that arrived as state would be absent here and would never be shown to anybody.
	events, err := db.EventRepo.Timeline("!dwelling:matrix.test", 0, 50)
	if err != nil {
		t.Fatalf("reading the imported room's timeline: %v", err)
	}
	var carried, hidden int
	for _, event := range events {
		switch {
		case strings.Contains(event.JSON, "carried message"):
			if event.NotInTimeline {
				t.Errorf("%s was stored out of the timeline, where no read path will ever show it", event.EventID)
			}
			if event.IsState {
				t.Errorf("%s is stored as a state event: a message is not a room's description", event.EventID)
			}
			if event.Sender != "@alice:"+synapseDomain {
				t.Errorf("%s arrived from %q", event.EventID, event.Sender)
			}
			carried++
		case strings.Contains(event.JSON, "two years ago"):
			hidden++
		}
	}
	if carried != 3 {
		t.Errorf("the window carried %d of the three recent messages", carried)
	}
	if hidden != 0 {
		t.Errorf("the window carried %d message(s) from outside it", hidden)
	}

	server := NewServerWithDatabase(t, database, api.Config{ServerName: synapseDomain})
	session := server.Login("alice", takenOverPassword)

	// /messages backwards is the endpoint a client uses when somebody scrolls up, and the one that
	// showed an empty room before this section existed.
	page := server.MustDo(http.MethodGet,
		"/_matrix/client/v3/rooms/!dwelling:matrix.test/messages?dir=b&limit=20", session.Token, nil, http.StatusOK)
	body, _ := json.Marshal(page.Body)
	if got := strings.Count(string(body), "carried message"); got != 3 {
		t.Errorf("/messages shows %d of the 3 carried messages:\n%s", got, string(body))
	}
	if strings.Contains(string(body), "two years ago") {
		t.Error("/messages shows a message from outside the window")
	}

	// Speaking in the room afterwards is the part that a careless fill breaks: the newest event the
	// server holds has to be the only leaf, or the next message forks the room and every peer sees
	// two histories.
	sent := server.Send(session, "!dwelling:matrix.test", "after-import-1", "and now a new one")
	if sent == "" {
		t.Fatal("nothing was sent, so the room's graph was never tested")
	}
	latest := server.MustDo(http.MethodGet,
		"/_matrix/client/v3/rooms/!dwelling:matrix.test/messages?dir=b&limit=1", session.Token, nil, http.StatusOK)
	latestBody, _ := json.Marshal(latest.Body)
	if !strings.Contains(string(latestBody), sent) {
		t.Errorf("the newest event the room reports is not the one just sent:\n%s", string(latestBody))
	}
	leaves, err := db.EventRepo.ForwardExtremities("!dwelling:matrix.test", persist.MaxForwardExtremities)
	if err != nil {
		t.Fatalf("asking where the room ends: %v", err)
	}
	if len(leaves) != 1 {
		t.Errorf("the room ends at %d events, which is a fork waiting to happen: %v", len(leaves), leaves)
	}
}

// TestImportSynapseLeavesTheTimelineAloneByDefault pins the default. A migration that carried every
// room's whole history because a flag was forgotten would be an operator's weekend, and a source's
// timeline is 1.6 GB where its state is 4 MB.
func TestImportSynapseLeavesTheTimelineAloneByDefault(t *testing.T) {
	database := filepath.Join(t.TempDir(), "lattice.db")
	source := contentFixture(t)

	out := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
		"-db", database, "-server-name", synapseDomain)
	if strings.Contains(out, "timeline: ") {
		t.Errorf("a run that was given no window wrote a timeline:\n%s", out)
	}
	db := openTarget(t, database)
	events, err := db.EventRepo.RoomEventsForTopoRepair("!dwelling:matrix.test", 200)
	if err != nil {
		t.Fatalf("reading the room's events: %v", err)
	}
	for _, event := range events {
		if strings.Contains(event.JSON, "carried message") {
			t.Errorf("%s arrived in a run that was asked for no history", event.EventID)
		}
	}
	if count, err := db.MediaRepo.Count(); err != nil || count != 0 {
		t.Errorf("a run that was asked for no content carried %d piece(s) (err %v)", count, err)
	}
	// The report says what did not come, because silence is how a migration looks finished.
	if !strings.Contains(out, "no message history comes with a room") {
		t.Errorf("the run did not say that history stayed behind:\n%s", out)
	}
}

// TestImportSynapseContentAndHistoryRespectSkip is the contradiction check: a run that names a
// section on one flag and refuses it on another is a question, not a precedence.
func TestImportSynapseContentAndHistoryRespectSkip(t *testing.T) {
	source := contentFixture(t)
	out := operatorFails(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
		"-db", filepath.Join(t.TempDir(), "lattice.db"), "-server-name", synapseDomain,
		"-media", "all", "-skip", "media", "-media-store", fixtures.MediaStorePath(source))
	if !strings.Contains(out, "media") || !strings.Contains(out, "contradicts") {
		t.Errorf("the contradiction was not named:\n%s", out)
	}
}
