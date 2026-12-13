package service

import (
	"context"
	"log"
	"time"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
	"gorm.io/gorm"
)

// Presence is derived from activity, not from a message a client chooses to send.
//
// The field existed and did nothing of the kind: it reported whatever a `PUT
// /presence/{user}/status` had last said, and a client that never touches an availability button
// never sends one. The result on a server people had just moved to was that everybody in every
// room looked offline - including the person reading the room list themselves. Synapse derives
// presence from request activity, so Lattice does the same, and takes its three intervals from
// Synapse's own configuration defaults so one room behaves the same on both servers.
//
// The answer is a pure function of the stored row and the moment it is read (see [presenceAt]).
// Nothing is rewritten when time passes, which is what lets a three minute old row still be
// answered correctly at four minutes without a timer. What does need a record is that the answer
// *changed*: a sync hands a person's presence to the people who share a room with them once per
// change, and a change nobody was told about is a dot that stays the wrong colour forever.
const (
	// presenceOnlineTimeout is how long an account counts as online after the last request
	// (Synapse `presence.sync_online_timeout`, 60 s).
	presenceOnlineTimeout = 60_000
	// presenceIdleTimeout is how long it counts as unavailable after that
	// (Synapse `presence.idle_timeout`, 5 min).
	presenceIdleTimeout = 5 * 60_000
	// presenceWriteGranularity is the shortest distance between two writes of the same
	// account's activity (Synapse `presence.last_active_granularity`, 30 s). Without it a
	// server with a few hundred clients syncing every thirty seconds would spend its writes
	// on nothing else.
	presenceWriteGranularity = 30_000
	// presenceFederationPing and presenceFederationTimeout are Synapse's
	// FEDERATION_PING_INTERVAL and FEDERATION_TIMEOUT, measured in its presence handler: a peer
	// forgets what it was told after thirty minutes of silence, so an account that stays online is
	// repeated every twenty-five minutes. Without the repeat, a person who has been talking for an
	// hour goes grey on every other server in the room.
	presenceFederationPing    = 25 * 60_000
	presenceFederationTimeout = 30 * 60_000
	// presencePushCap bounds how much one incoming m.presence EDU is allowed to say. Synapse caps
	// what it *sends* at fifty states per EDU; a server is not obliged to believe a peer that
	// arrives with ten thousand statements in one transaction.
	presencePushCap = 250
	// presenceStatesPerEDU is how many accounts one outgoing EDU speaks for - Synapse's
	// MAX_PRESENCE_STATES_PER_EDU.
	presenceStatesPerEDU = 50
	// PresenceExpiryPeriod is how often the sweep looks for answers that time has changed -
	// somebody who stopped talking and is now, on the clock, unavailable rather than online.
	// Two seconds because a client long polls for thirty and a dot that is wrong for thirty
	// seconds is a dot that is wrong.
	PresenceExpiryPeriod = 2 * time.Second
	// presenceSweepBatch is how many rows one pass of that sweep considers, so a server that
	// grew cannot make a housekeeping pass unbounded.
	presenceSweepBatch = 500
)

// presenceAt answers "was this account there at atMS", from the row as it stands.
//
// Two rules carry the whole design:
//
//   - A row describes nothing before it began. A row whose first activity is at 12:00 answers
//     "offline" at 11:00 even though the numbers would otherwise read as online, and that is what
//     makes "did the answer change since that sync token" a question a row alone can answer.
//   - A state the account stated for itself lowers the answer and never raises it, and only while
//     it is not older than the activity: somebody who chose "unavailable" and then kept typing is
//     typing, and a value left in the row from last week says nothing about tonight. That second
//     half is what stopped one account of a household reading as away forever.
//
// holdsThisAccount reports whether this server is the one that speaks for the account. It decides
// which of the two ways of answering applies: an account of this server is measured here, an
// account of another server is only ever reported by its own server.
func (s *Service) holdsThisAccount(userID string) bool {
	return matrix.DomainOf(userID) == s.serverName
}

// answerAt is the answer about an account at a moment, asked the right way for whose account it is.
//
// An account of this server is measured here from activity. An account of another server is *not*:
// this server has no way to see what that person is doing, so the answer is the sentence their
// server sent, kept whole until either a newer sentence arrives or thirty minutes pass in silence -
// the point at which the peer has stopped repeating it and has probably stopped knowing. Deriving a
// foreign account from its own activity would invent an answer nobody gave.
func (s *Service) answerAt(record *persist.Presence, atMS int64) (state string, currentlyActive bool) {
	if record == nil {
		return "offline", false
	}
	if s.holdsThisAccount(record.UserID) {
		return presenceAt(record, atMS)
	}
	if record.Announced == "" || (record.ChangedMS > 0 && atMS-record.ChangedMS > presenceFederationTimeout) {
		return "offline", false
	}
	return record.Announced, record.Announced == "online" && record.CurrentlyActive
}

func presenceAt(record *persist.Presence, atMS int64) (state string, currentlyActive bool) {
	state = "offline"
	if record == nil {
		return state, false
	}
	if record.LastActiveMS > 0 && atMS >= record.LastActiveMS {
		switch age := atMS - record.LastActiveMS; {
		case age <= presenceOnlineTimeout:
			state, currentlyActive = "online", true
		case age <= presenceIdleTimeout:
			state = "unavailable"
		}
	}
	stated := record.Declared
	if stated != "" && atMS >= record.SentTS && record.SentTS >= record.LastActiveMS &&
		presenceRank(stated) < presenceRank(state) {
		state = stated
	}
	return state, currentlyActive
}

// presenceRank orders the three states by how present they claim to be, so the lesser of a stated
// one and a measured one can be taken.
func presenceRank(state string) int {
	switch state {
	case "online":
		return 2
	case "unavailable":
		return 1
	default:
		return 0
	}
}

// Presence answers `GET /presence/{userId}/status` about one account.
//
// An account this server does not have is answered as "nobody is being described here" rather than
// as an offline person: the two are different sentences, and a client that has to guess shows a
// stranger as somebody who was just active. The endpoint asks for a token, so that answer is only
// given to somebody this server knows - which is also what keeps the difference between "never
// existed" and "quiet for a week" from becoming a public list of accounts.
func (s *Service) Presence(ctx context.Context, targetUserID, requester string) (matrix.Object, error) {
	if !s.UserExists(ctx, targetUserID) {
		return nil, matrix.ErrNotFound("user %s not found", targetUserID)
	}
	// Who may be asked about is the same rule as who may be told: a shared room. Synapse checks
	// this here too, with its `is_visible`, and answers 403 rather than an invented "offline" -
	// because even "offline" is information about somebody else's account, and an endpoint that
	// answers about anybody is a who-is-home list with an enumeration bonus on top. Asking about
	// yourself is never refused.
	// The unknown name is answered before this: a name that answers to nobody is not a person whose
	// visibility could be discussed, and the directory already lists the house's accounts to any
	// member, so 404-before-403 hides nothing that was kept secret elsewhere.
	if requester != "" && requester != targetUserID {
		seen := false
		peers, err := s.db.MembershipRepo.CoResidents(requester)
		if err != nil {
			return nil, matrix.ErrInternal(err)
		}
		for _, peer := range peers {
			if peer == targetUserID {
				seen = true
				break
			}
		}
		if !seen {
			return nil, matrix.ErrForbidden("you are not allowed to see the presence of %s", targetUserID)
		}
	}
	record, err := s.db.PresenceRepo.Get(targetUserID)
	if err != nil {
		if persist.IsNotFound(err) {
			// An account that has never been seen and never said anything. [PresenceAnswer]
			// decides what that means, rather than this branch inventing a second answer.
			record = nil
		} else {
			return nil, matrix.ErrInternal(err)
		}
	}
	state, currentlyActive := s.answerAt(record, s.NowMS())
	return presenceObject(record, state, currentlyActive, s.NowMS()), nil
}

// PresenceAnswer builds the body of `GET /presence/{userId}/status` from what is stored, at the
// given moment. It is a function of its inputs so the timeouts can be tested at the second
// instead of by waiting through them.
func PresenceAnswer(record *persist.Presence, nowMS int64) matrix.Object {
	// One rule, read at one moment: [presenceAt] is what a sync says about an account and what this
	// endpoint says about it, and the two have to agree or a client sees a dot in the room list and
	// a different word when it asks.
	state, currentlyActive := presenceAt(record, nowMS)
	return presenceObject(record, state, currentlyActive, nowMS)
}

// presenceObject renders an answer that has already been decided. Split from the deciding so that
// [Service.answerAt] - which knows that a foreign account's answer is not measured here - can render
// through the same rules as the local one.
func presenceObject(record *persist.Presence, state string, currentlyActive bool, nowMS int64) matrix.Object {
	out := matrix.Object{
		"presence":         state,
		"currently_active": currentlyActive,
	}
	// The age is reported in units of the write granularity: the stored moment is only that
	// accurate to begin with, and a client shown 41 782 ms reads a precision the server never
	// had. An account this server has never seen has no age to report, and the specification
	// makes the field conditional for exactly that reason - inventing 0 would say "a moment ago".
	if record != nil && record.LastActiveMS > 0 && nowMS >= record.LastActiveMS {
		out["last_active_ago"] = ((nowMS - record.LastActiveMS) / presenceWriteGranularity) * presenceWriteGranularity
	}
	if record != nil && record.StatusMsg != "" {
		out["status_msg"] = record.StatusMsg
	}
	return out
}

// RecordActivity notes that this server just saw an authenticated request from an account. It is
// called from the authentication wrapper, so every endpoint that knows who is asking keeps the
// account present - `/sync` excepted, which says for itself through `set_presence` whether the
// one asking is there (see [Service.PresentOnSync]).
//
// The write is throttled in memory rather than by asking the database, and a failure is logged
// rather than returned: presence is a courtesy, and a request must not fail because the clock
// could not be written.
func (s *Service) RecordActivity(userID string) {
	if userID == "" {
		return
	}
	now := s.NowMS()
	// The granularity keeps a busy server from spending its writes on presence. It must not become
	// a way for a stated "away" to outlive the activity that contradicts it: while a statement is in
	// force, activity is the more interesting of the two facts, so this write goes through even
	// inside the window. The marker is dropped as soon as the activity is newer than the statement,
	// which is the case for everybody who did not just say anything.
	if last, seen := s.presenceSeen.Load(userID); seen && now-last.(int64) < presenceWriteGranularity &&
		!s.presenceStatedInForce(userID) {
		return
	}
	s.presenceSeen.Store(userID, now)
	if err := s.db.PresenceRepo.Touch(userID, now); err != nil {
		log.Printf("presence: could not record activity for %s: %v", userID, err)
		return
	}
	s.announcePresence(userID)
}

// presenceStatedInForce reports whether a statement of the account's own could still be lowering
// the answer, which is the only case in which presence writes are allowed to ignore the granularity.
func (s *Service) presenceStatedInForce(userID string) bool {
	stated, ok := s.presenceStated.Load(userID)
	if !ok {
		return false
	}
	record, err := s.db.PresenceRepo.Get(userID)
	if err != nil {
		s.presenceStated.Delete(userID)
		return false
	}
	if record.SentTS != stated.(int64) || record.LastActiveMS > record.SentTS {
		// Either a newer statement replaced it - the next check will find that one - or activity
		// has passed it by and it no longer describes anybody.
		s.presenceStated.Delete(userID)
		return false
	}
	return true
}

// announcePresenceNow records the answer about an account as of right now, and at a new position,
// so the people who share a room with it are told. [Service.announcePresence] calls it after it has
// decided there is news; a statement of the account's own calls it directly, because the sentence
// itself is the news even when the derived answer stands still - an account that was already online
// and says it is online has added nothing to the state, but the moment it says so is the moment its
// status message and its dot become something the room is allowed to see.
func (s *Service) announcePresenceNow(record *persist.Presence) {
	answer, _ := s.answerAt(record, s.NowMS())
	if err := s.db.PresenceRepo.Announce(record.UserID, answer, record.StatusMsg,
		int64(s.nextStreamPos()), s.NowMS()); err != nil {
		log.Printf("presence: could not announce the answer for %s: %v", record.UserID, err)
		return
	}
	// The rooms of an account span servers, and the people in them are in it too. Told locally is
	// half of it; a server that shares the room is told the same sentence, in the shape every other
	// homeserver speaks.
	s.federatePresence(record.UserID)
}

// announcePresence tells the people who share a room with this account when the answer about it
// is no longer the answer they were last given, and wakes the long polls that are waiting right
// now - the reason a dot changes colour while a room is open rather than at the next reload.
//
// "No longer the answer they were given" is the difference between the state now and the state at
// the moment of that last announcement, both read from the same row. So an account that keeps
// working is announced once, not once per request, and an account that goes quiet is announced
// when the clock crosses into unavailable and again into offline, without anybody asking.
func (s *Service) announcePresence(userID string) {
	record, err := s.db.PresenceRepo.Get(userID)
	if err != nil {
		if !persist.IsNotFound(err) {
			log.Printf("presence: could not read the row of %s: %v", userID, err)
		}
		return
	}
	current, _ := s.answerAt(record, s.NowMS())
	if current == record.Announced {
		return
	}
	s.announcePresenceNow(record)
	s.Notify()
}

// DeclarePresence records the state an account asked for, with its status message.
//
// The statement is stamped with the moment it was made *and* with the activity of the same moment:
// someone putting themselves away has just spoken, and the one without the other would leave the
// statement older than the activity and therefore already silent.
func (s *Service) DeclarePresence(ctx context.Context, userID, presence, statusMsg string, currentlyActive *bool) error {
	switch presence {
	case "online", "offline", "unavailable":
	default:
		return matrix.ErrInvalidParam("presence must be one of online, offline or unavailable")
	}
	now := s.NowMS()
	active := presence == "online"
	if currentlyActive != nil {
		active = *currentlyActive
	}
	record := &persist.Presence{
		UserID:          userID,
		Declared:        presence,
		StatusMsg:       statusMsg,
		CurrentlyActive: active,
		SentTS:          now,
		LastActiveMS:    now,
	}
	if err := s.db.PresenceRepo.Set(record); err != nil {
		return matrix.ErrInternal(err)
	}
	// A statement is announced whether or not the derived answer moved. Somebody who says they are
	// away, or who adds a status message, has said something to the rooms they are in - and the
	// derived state alone would call it a repeat: an account that was already online and says it is
	// online has not changed, yet the room has to be told, because this is the moment the room is
	// allowed to paint the dot and the message. Synapse writes a stream entry per statement for the
	// same reason.
	s.presenceStated.Store(userID, record.SentTS)
	s.announcePresenceNow(record)
	s.Notify()
	return nil
}

// PresentOnSync is what `set_presence` of a sync means. The parameter is not decoration: the
// specification says `offline` is how a client asks not to be marked active, and a server that
// marks it active anyway tells a room that somebody is there when that somebody is a background
// tab, a hidden window or a bot that keeps no one company.
//
//   - `online`, or no parameter at all: the one asking is here, and the ordinary activity rule
//     already said so - this only makes sure the sync itself counts.
//   - `unavailable`: here, but not available. The account is present and says it is not.
//   - `offline`: do not mark this account present, and say so to the rooms it is in.
func (s *Service) PresentOnSync(ctx context.Context, userID, setPresence string) {
	if userID == "" {
		return
	}
	switch setPresence {
	case "offline":
		if err := s.DeclarePresence(ctx, userID, "offline", "", boolPtr(false)); err != nil {
			log.Printf("presence: could not record an offline sync for %s: %v", userID, err)
		}
	case "unavailable":
		if err := s.DeclarePresence(ctx, userID, "unavailable", "", nil); err != nil {
			log.Printf("presence: could not record an unavailable sync for %s: %v", userID, err)
		}
	default:
		s.RecordActivity(userID)
	}
}

func boolPtr(v bool) *bool { return &v }

// ExpirePresence looks for the answers that time has changed - the person who stopped talking and
// is now unavailable, and the one who is now simply not here - and announces them. It returns how
// many accounts it told people about.
//
// The sweep exists because a state derived from a clock changes on its own, and the clients that
// care are the ones already sitting in a sync. Without it, a dot that went green stays green until
// the person does something, which is the same wrong picture in the other direction.
func (s *Service) ExpirePresence(ctx context.Context) int {
	rows, err := s.db.PresenceRepo.Candidates(presenceSweepBatch)
	if err != nil {
		log.Printf("presence: could not look for answers that time changed: %v", err)
		return 0
	}
	now := s.NowMS()
	announced := 0
	repeated := 0
	for _, row := range rows {
		if row.UserID == "" {
			continue
		}
		// Foreign accounts are swept too, and what the sweep does for them is the one thing their
		// silence decides here: thirty minutes without a word from their own server ends the answer,
		// locally. Nothing of theirs is ever sent onward under this server's name.
		// (the domain choice is made inside [Service.answerAt])
		answer, _ := s.answerAt(row, now)
		if answer == row.Announced {
			continue
		}
		if err := s.db.PresenceRepo.Announce(row.UserID, answer, row.StatusMsg,
			int64(s.nextStreamPos()), now); err != nil {
			log.Printf("presence: could not announce that %s is %s: %v", row.UserID, answer, err)
			continue
		}
		announced++
		if s.holdsThisAccount(row.UserID) {
			// The same sentence, one hop further. A foreign row is never repeated outward: this
			// server did not witness it and would be passing on a rumour as its own.
			s.federatePresence(row.UserID)
		}
	}
	// A peer forgets what it was told after thirty minutes, so an account that does not change has
	// to be said again: without the repeat the person typing away for an hour greys out in every
	// room that spans a server, once per half hour, forever - and the same for somebody who is
	// marked away, whose peers would otherwise quietly overwrite "away" with "offline". Synapse's
	// own comment on this is "to ensure they don't timeout and set us to offline".
	if due, err := s.db.PresenceRepo.FederationsDue(now-presenceFederationPing, presenceSweepBatch); err == nil {
		for _, row := range due {
			if !s.holdsThisAccount(row.UserID) {
				continue
			}
			// Only what was actually said counts: the line below is read as "this server keeps its
			// peers informed", and it would be false for an account nobody shares a room with.
			if s.federatePresence(row.UserID) {
				repeated++
			}
		}
	}
	if announced > 0 {
		s.Notify()
	}
	if repeated > 0 {
		log.Printf("presence: %d online account(s) repeated to the servers that share their rooms", repeated)
	}
	return announced
}

// StartPresenceExpiry runs [Service.ExpirePresence] on a period. A non-positive period falls back
// to [PresenceExpiryPeriod] rather than switching the sweep off: an answer that never expires is a
// room full of people who left hours ago.
func (s *Service) StartPresenceExpiry(ctx context.Context, period time.Duration) func() {
	if period <= 0 {
		period = PresenceExpiryPeriod
	}
	return every(ctx, period, func(loopCtx context.Context) { s.ExpirePresence(loopCtx) })
}

// presenceEventsForSync is the presence section of one sync response: the people this reader shares
// a room with, for each of whom the answer is no longer the answer this position has already seen.
//
// Who is in the audience is the whole rule - presence is told to the people who share a room and
// to nobody else, which is also why a stranger asking gets "nobody is being described here" rather
// than a number. Accounts on another server are not in it at all: what they say about their own
// users arrives as `m.presence` over federation, and this server does not (yet) repeat what it
// cannot verify.
func (s *Service) presenceEventsForSync(ctx context.Context, reader string, since uint64, ignored map[string]bool) ([]matrix.Event, error) {
	peers, err := s.db.MembershipRepo.CoResidents(reader)
	if err != nil {
		return nil, matrix.ErrInternal(err)
	}
	// The reader is one of the people in these rooms. Leaving them out was the narrow reading of
	// "who shares a room with me", and it costs the one dot a client most expects to paint: your
	// own. Synapse's visibility rule compares shared rooms between observer and observed, and a
	// person shares their rooms with themselves, so it answers this question about you too.
	people := append([]string{reader}, peers...)
	if len(people) == 0 {
		return nil, nil
	}
	rows, err := s.db.PresenceRepo.ForUsers(people)
	if err != nil {
		return nil, matrix.ErrInternal(err)
	}
	now := s.NowMS()
	var events []matrix.Event
	for _, row := range rows {
		// A row nobody was ever told about (position 0: imported accounts, a member who joined
		// before presence was streamed) is reported once, from the answer as of now. Anything else
		// is only news when it is past what this reader has seen.
		if uint64(row.StreamPos) <= since && row.StreamPos != 0 {
			continue
		}
		if ignored[row.UserID] {
			continue
		}
		state, currentlyActive := s.answerAt(row, now)
		if row.Announced != "" {
			// What the room is told is what was announced, so two syncs never carry two different
			// words for one moment. A row nobody has ever been told about - an imported account, an
			// account that has not moved since this server learned to stream presence - reports the
			// answer as of now.
			state = row.Announced
		}
		content := matrix.Object{
			"user_id":          row.UserID,
			"presence":         state,
			"currently_active": currentlyActive,
		}
		if row.LastActiveMS > 0 && now >= row.LastActiveMS {
			content["last_active_ago"] = ((now - row.LastActiveMS) / presenceWriteGranularity) * presenceWriteGranularity
		}
		if row.StatusMsg != "" {
			content["status_msg"] = row.StatusMsg
		}
		events = append(events, matrix.Event{
			Type:    matrix.TypePresence,
			Sender:  row.UserID,
			Content: matrix.Encode(content),
		})
	}
	return events, nil
}

// announcePresenceJoinOf records that a join changed who should know what.
//
// A join is two questions at once: the room has to learn that this person is here, and the person
// has to learn who else is here. The first is the joiner's own row; the second is every other
// member's row that exists, and members without a row have nothing to say - an account this server
// has never seen is offline, and offline is what a sync says by not naming anybody.
//
// It runs inside the transaction that appends the join, with the join's own stream position, for
// the same reason the device-list change of a join does: a client resuming from before the join has
// to see it without this server having to wake anything.
func announcePresenceJoinOf(tx *gorm.DB, roomID, joiner string, pos uint64, nowMS int64) error {
	presences := persist.NewPresenceRepo(tx)
	// Joining is activity: the person who just walked into a room is there. Without the touch the
	// row would carry only the announcement, and the answer for somebody who joined two seconds
	// ago would be "offline" - a dot that is grey for the one moment it is certainly wrong.
	if err := presences.Touch(joiner, nowMS); err != nil {
		return err
	}
	joinerRow, err := presences.Get(joiner)
	if err != nil {
		return err
	}
	answer, _ := presenceAt(joinerRow, nowMS)
	if err := presences.Announce(joiner, string(answer), joinerRow.StatusMsg, int64(pos), nowMS); err != nil {
		return err
	}
	members, err := persist.NewMembershipRepo(tx).Members(roomID, matrix.MembershipJoin)
	if err != nil {
		return err
	}
	for _, member := range members {
		if member.UserID == joiner {
			continue
		}
		if matrix.DomainOf(member.UserID) != matrix.DomainOf(joiner) {
			// Somebody else's account: what their server says about them is not ours to
			// announce, and there is nothing to announce until this server stores it.
			continue
		}
		row, err := presences.Get(member.UserID)
		if err != nil {
			if persist.IsNotFound(err) {
				continue
			}
			return err
		}
		memberAnswer, _ := presenceAt(row, nowMS)
		if err := presences.Announce(member.UserID, string(memberAnswer), row.StatusMsg, int64(pos), nowMS); err != nil {
			return err
		}
	}
	return nil
}

// federatePresence tells every server that shares a room with this account what the answer about it
// is, in the `push` shape Synapse, Element and asaroton all read.
//
// It is called where the answer was just recorded, and by the sweep for the accounts a peer is about
// to forget. The audience is the room list rather than the contact list: presence travels to the
// servers that have a joined user in a room with this account, which is the specification's rule and
// Synapse's (`get_interested_remotes`), and it is why a person on another server reads offline in a
// room nobody shares.
//
// Nothing is sent for an account of another server, and nothing is ever asked for: presence is told,
// not polled.
//
// The answer says whether anything was said. An account that shares no room with another server has
// nobody to tell, and its row is noted as told all the same - the promise is empty, not unmet - so
// the next look is half an hour away instead of two seconds. Without that note the sweep asked the
// same question of the same row on every pass and printed a line about a repeat that never happened:
// twenty-two of those lines in forty-five seconds on the live server.
func (s *Service) federatePresence(userID string) bool {
	if !s.outboxWanted() || !s.holdsThisAccount(userID) {
		return false
	}
	record, err := s.db.PresenceRepo.Get(userID)
	if err != nil || record.Announced == "" {
		return false
	}
	destinations, err := s.destinationsOfUserRooms(userID)
	if err != nil {
		return false
	}
	if len(destinations) > 0 {
		s.queueEDUForDestinations(destinations, "m.presence", "presence:"+userID,
			matrix.Object{"push": matrix.Array{presencePushEntry(record, s.NowMS())}})
	}
	if err := s.db.PresenceRepo.MarkFederated([]string{userID}, s.NowMS()); err != nil {
		log.Printf("presence: could not note that %s was told to the peers: %v", userID, err)
		return false
	}
	return len(destinations) > 0
}

// pushPresenceToPeers tells the servers of a room who of this server's people is there right now.
//
// This is what a server that has just arrived in a room is owed, and the reason it is not enough to
// send presence on a change: a person who was already online when the new server joined has nothing
// left to announce, and would sit grey on that server until they happened to do something. It rides
// the same moment as MSC4354's sticky-event push for the same reason - a join is when two sets of
// people stop being strangers - and it says nothing about accounts that are already offline.
func (s *Service) pushPresenceToPeers(ctx context.Context, roomID string) {
	if !s.outboxWanted() {
		return
	}
	destinations, err := s.destinationsOfRoom(ctx, roomID)
	if err != nil || len(destinations) == 0 {
		return
	}
	members, err := s.db.MembershipRepo.Members(roomID, matrix.MembershipJoin)
	if err != nil {
		return
	}
	now := s.NowMS()
	var entries matrix.Array
	for _, member := range members {
		if !s.holdsThisAccount(member.UserID) {
			continue
		}
		record, err := s.db.PresenceRepo.Get(member.UserID)
		if err != nil {
			continue
		}
		answer, _ := s.answerAt(record, now)
		if answer == "offline" {
			continue
		}
		entries = append(entries, presencePushEntry(record, now))
		if len(entries) == presenceStatesPerEDU {
			s.queueEDUForDestinations(destinations, "m.presence", "", matrix.Object{"push": entries})
			entries = matrix.Array{}
		}
	}
	if len(entries) > 0 {
		// One de-duplication key for the whole room: a join that is delivered twice says the same
		// thing twice, and an individual key per account would let a queue fill with statements a
		// peer has already been given.
		s.queueEDUForDestinations(destinations, "m.presence", "room-presence:"+roomID, matrix.Object{"push": entries})
	}
	if len(members) > 0 {
		// The accounts this server just told are not due for a repeat for a full interval.
		var told []string
		for _, member := range members {
			if s.holdsThisAccount(member.UserID) {
				told = append(told, member.UserID)
			}
		}
		if err := s.db.PresenceRepo.MarkFederated(told, now); err != nil {
			log.Printf("presence: could not note the room's presence push: %v", err)
		}
	}
}

// presencePushEntry renders an account the way the EDU wants it: the state, how long ago the person
// was last seen (an age, so a peer's clock stays its own), and what they said about it.
func presencePushEntry(record *persist.Presence, nowMS int64) matrix.Object {
	entry := matrix.Object{
		"user_id":          record.UserID,
		"presence":         record.Announced,
		"currently_active": record.Announced == "online",
	}
	if record.LastActiveMS > 0 && nowMS >= record.LastActiveMS {
		entry["last_active_ago"] = nowMS - record.LastActiveMS
	}
	if record.StatusMsg != "" {
		entry["status_msg"] = record.StatusMsg
	}
	return entry
}

// destinationsOfUserRooms lists every server that has a joined user in a room with this account,
// this server excluded. It is a union because a person's presence is one statement, and the servers
// of their rooms are the people who are allowed to hear it.
func (s *Service) destinationsOfUserRooms(userID string) ([]string, error) {
	rooms, err := s.db.MembershipRepo.RoomsFor(userID, matrix.MembershipJoin)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, roomID := range rooms {
		destinations, err := s.destinationsOfRoom(context.Background(), roomID)
		if err != nil {
			continue
		}
		for _, destination := range destinations {
			if seen[destination] {
				continue
			}
			seen[destination] = true
			out = append(out, destination)
		}
	}
	return out, nil
}

// applyPresenceEDU accepts what another server says about its own accounts.
//
// Three things are checked and each is refused with a line rather than an error, because an EDU is
// not a request and a peer has no way to be told "unsupported": the account has to belong to the
// server that sent it (a server speaking for another server's users is the forgery this message
// makes possible), the state has to be one of the three, and the number of statements in one EDU is
// bounded so that one transaction from a peer cannot become ten thousand writes here.
//
// What is accepted is stored as their sentence - see [Service.answerAt] - and told to the people
// who share a room with that account when it moved the answer.
func (s *Service) applyPresenceEDU(peer string, content matrix.Object) error {
	raw, ok := content["push"].([]any)
	if !ok {
		// Nothing to do. An EDU with no push says nothing, and saying nothing is not an error.
		return nil
	}
	now := s.NowMS()
	moved := 0
	for i, item := range raw {
		if i >= presencePushCap {
			log.Printf("presence: %s sent %d statements in one message; the rest of it is ignored", peer, len(raw))
			break
		}
		push, ok := item.(matrix.Object)
		if !ok {
			continue
		}
		userID, _ := push["user_id"].(string)
		state, _ := push["presence"].(string)
		if userID == "" {
			continue
		}
		if matrix.DomainOf(userID) != peer {
			log.Printf("presence: refused the claim that %s is %s: %s speaks for %s, not for %s",
				userID, state, matrix.LogSafe(peer), matrix.LogSafe(matrix.DomainOf(userID)), matrix.LogSafe(peer))
			continue
		}
		switch state {
		case "online", "unavailable", "offline":
		default:
			log.Printf("presence: %s called %s %q, which is not one of the three states",
				matrix.LogSafe(peer), matrix.LogSafe(userID), matrix.LogSafe(state))
			continue
		}
		// The age is the peer's, taken as told - up to a day. A larger number is not "a long time
		// ago", it is a server that has lost the moment, and inventing one would show a client a
		// precision that no one holds. With no usable age the row keeps none, and the state stands:
		// for a foreign account it is the word that matters, not the timestamp.
		lastActive := int64(0)
		if ago, ok := numberFieldOK(push, "last_active_ago"); ok && ago >= 0 && ago <= 24*60*60_000 && ago <= now {
			lastActive = now - ago
		}
		statusMsg, _ := push["status_msg"].(string)
		changed, err := s.db.PresenceRepo.ApplyRemote(userID, state, statusMsg, lastActive,
			int64(s.nextStreamPos()), now)
		if err != nil {
			log.Printf("presence: could not store what %s said about %s: %v", matrix.LogSafe(peer), matrix.LogSafe(userID), err)
			continue
		}
		if changed {
			moved++
		}
	}
	if moved > 0 {
		// Written first, woken second: a long poll that wakes before the row lands reads nothing and
		// goes back to sleep for the length of its timeout.
		s.Notify()
	}
	return nil
}
