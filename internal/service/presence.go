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
	return PresenceAnswer(record, s.NowMS()), nil
}

// PresenceAnswer builds the body of `GET /presence/{userId}/status` from what is stored, at the
// given moment. It is a function of its inputs so the timeouts can be tested at the second
// instead of by waiting through them.
func PresenceAnswer(record *persist.Presence, nowMS int64) matrix.Object {
	// One rule, read at one moment: [presenceAt] is what a sync says about an account and what this
	// endpoint says about it, and the two have to agree or a client sees a dot in the room list and
	// a different word when it asks.
	state, currentlyActive := presenceAt(record, nowMS)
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
	answer, _ := presenceAt(record, s.NowMS())
	if err := s.db.PresenceRepo.Announce(record.UserID, string(answer), record.StatusMsg,
		int64(s.nextStreamPos()), s.NowMS()); err != nil {
		log.Printf("presence: could not announce the answer for %s: %v", record.UserID, err)
	}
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
	current, _ := presenceAt(record, s.NowMS())
	if string(current) == record.Announced {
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
	for _, row := range rows {
		if row.UserID == "" {
			continue
		}
		if matrix.DomainOf(row.UserID) != s.serverName {
			// Somebody else's account. Their server owns the sentence "they just went quiet";
			// repeating an answer this server cannot verify, under its own name, is how a
			// homeserver starts inventing presence. Whatever is stored for them stays stored.
			continue
		}
		answer, _ := presenceAt(row, now)
		if string(answer) == row.Announced {
			continue
		}
		if err := s.db.PresenceRepo.Announce(row.UserID, string(answer), row.StatusMsg,
			int64(s.nextStreamPos()), now); err != nil {
			log.Printf("presence: could not announce that %s is %s: %v", row.UserID, answer, err)
			continue
		}
		announced++
	}
	if announced > 0 {
		s.Notify()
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
	if len(peers) == 0 {
		return nil, nil
	}
	rows, err := s.db.PresenceRepo.ForUsers(peers)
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
		_, currentlyActive := presenceAt(row, now)
		state := row.Announced
		if state == "" {
			state, _ = presenceAt(row, now)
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
