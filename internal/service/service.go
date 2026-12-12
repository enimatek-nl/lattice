// Package service holds the homeserver business logic: appending events, room
// lifecycle, membership transitions and sync. Handlers in internal/api stay
// thin and delegate here.
package service

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/enimatek-nl/lattice/internal/auth"
	"github.com/enimatek-nl/lattice/internal/federation"
	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/mediastore"
	"github.com/enimatek-nl/lattice/internal/persist"
	"github.com/enimatek-nl/lattice/internal/realtime"
)

// Service bundles the dependencies the business logic needs.
type Service struct {
	db         *persist.Database
	serverName string
	hub        *realtime.Hub
	tokens     *auth.TokenService
	// stream is a process-wide monotonic counter backing event stream
	// positions. It is seeded from the database on start-up.
	stream atomic.Uint64
	// committed is the highest position a sync has been allowed to answer from:
	// the highest one the database holds rows at. See [Service.committedStreamPos].
	committed atomic.Uint64
	// presenceSeen remembers, per account, the last activity this server wrote to storage. It
	// is the throttle in front of the presence write - see [Service.RecordActivity].
	presenceSeen sync.Map
	// presenceStated remembers, per account, the timestamp of the presence statement it last
	// made about itself (a `PUT /presence` or a `set_presence` on a sync). It is what lets an
	// activity write through the granularity while that statement is still the reason the answer
	// reads "away" - see [Service.Presence].
	presenceStated sync.Map
	// maxUploadSize limits media uploads in bytes.
	maxUploadSize int64
	// reservationWindow is how long a media id minted by POST /_matrix/media/v3/create
	// waits for its content before maintenance drops it.
	reservationWindow time.Duration
	// outboxAge is how long traffic this server owes a peer stays queued before the
	// housekeeping lets it go. Zero means keep it until it is delivered.
	outboxAge time.Duration
	// mediaDir is where content bytes live when this server keeps them outside the database;
	// empty means the Blob column, which is where every row written before the directory existed
	// still is. content is the backend that matches the choice.
	mediaDir string
	content  MediaStore
	// mediaMissing counts downloads that named content this server's row promises and its
	// directory no longer holds - the number an operator should see before a user does.
	mediaMissing atomic.Int64
	// mediaSweep is what the start-time pass over the content directory found.
	mediaSweep atomic.Pointer[MediaSweep]
	// registrationSecrets are the tokens the m.login.registration_token stage
	// accepts. An empty list means registration is open to anyone.
	registrationSecrets []string
	// publicBaseURL is the URL published in the discovery documents. It defaults
	// to https:// plus the server name, which is wrong whenever clients reach
	// the server through a proxy or a tunnel.
	publicBaseURL string
	// synapsePepper is the pepper of the Synapse an imported password hash was made with;
	// internal/service/password.go explains why a hash needs to know that.
	synapsePepper string
	// carriedPosRejected is -carried-pos reject: an unreadable client position answers M_UNKNOWN_POS
	// instead of being treated as absent. internal/service/carriedpos.go carries the whole argument.
	carriedPosRejected bool
	// uiaMu guards the in-memory User-Interactive Auth sessions, which remember
	// the stages a client has already completed.
	uiaMu       sync.Mutex
	uiaSessions map[string]*authSession
	// roomVersions are the room versions this server speaks: the ones it will create,
	// the ones it offers in a make_join, and the ones it will hold a room in. It is
	// configuration rather than a constant because the list grows with the specification,
	// and a deployment may want to offer fewer than it understands.
	roomVersions []string
	// federationEnabled is set by -federation. It decides whether the API layer
	// mounts the server-server routes and whether the outbox queues anything; the
	// signing key exists either way, because events are signed where they are created.
	federationEnabled bool
	// outboxTraffic is the signed client this server sends federation traffic with. The
	// API layer builds it and hands it over, because its configuration lives there.
	federationMu  sync.Mutex
	outboxTraffic *federation.Transport
	// outboxLocks serialise attempts per destination, which is what keeps the
	// specification's one-outstanding-transaction rule true inside one process.
	outboxMu    sync.Mutex
	outboxLocks map[string]*sync.Mutex
	// signingKeyMu guards the cached server signing key, so two concurrent first
	// requests cannot each mint a keypair.
	signingKeyMu sync.Mutex
	signingKey   *federation.KeyPair
	// livekit is the SFU this server signs MatrixRTC tokens for, or nil when calling is not
	// wired up at all. Every route, announcement and grant in internal/service/livekit.go reads
	// this one field to decide whether to exist.
	livekit *LiveKitConfig
	// sfuClient is the lazily built RoomService client for that SFU.
	sfuClient *liveKitSFU
	// now is overridable for tests.
	now func() time.Time
	// push is the state of the outbound push loop: its queue, its HTTP client, and
	// whether a loop is running at all. See [Service.StartPushDelivery].
	push *pushDelivery
}

// Option customises a [Service].
type Option func(*Service)

// WithClock injects a clock, which makes time dependent behaviour testable.
func WithClock(now func() time.Time) Option {
	return func(s *Service) { s.now = now }
}

// WithMaxUploadSize sets the media upload limit in bytes.
func WithMaxUploadSize(size int64) Option {
	return func(s *Service) { s.maxUploadSize = size }
}

// WithMediaReservationWindow sets how long POST /_matrix/media/v3/create keeps a
// media id that has not received its bytes yet.
// mediaOrphanGrace is how old an unclaimed file has to be before a sweep removes it. Writing goes
// file-then-row, so a young file may be an upload in flight; an hour is longer than any upload this
// server accepts and longer than the reservation window a client is told it has.
const mediaOrphanGrace = time.Hour

// WithMediaDir keeps content bytes in a directory instead of in the database. The row stays the
// authority over what exists - internal/service/mediastore.go carries the argument, including the
// measured store where rows and files disagreed by 2 288 pieces.
func WithMediaDir(dir string) Option {
	return func(s *Service) { s.mediaDir = filepath.Clean(dir) }
}

// OutboxAge is how long a queued federation item survives the housekeeping loop by
// default. The number is the one [persist.OutboxRepo.Prune] already argues for: a PDU that
// could not be delivered for a day is a PDU the rest of the room has moved past, and it is
// reachable again through the room's graph - while the retry that keeps promising it fills
// the queue until an operator stops reading it.
const OutboxAge = 24 * time.Hour

// WithFederationOutboxAge sets that horizon; zero keeps queued traffic until it is
// delivered, which is what a server that must not lose an event chooses.
func WithFederationOutboxAge(age time.Duration) Option {
	return func(s *Service) { s.outboxAge = age }
}

// OutboxHorizon reports the horizon this server keeps and prunes by, which is what
// `lattice federation-drop` prints so an operator drops with the same rule as the loop.
func (s *Service) OutboxHorizon() time.Duration { return s.outboxAge }

func WithMediaReservationWindow(window time.Duration) Option {
	return func(s *Service) {
		if window > 0 {
			s.reservationWindow = window
		}
	}
}

// WithRegistrationSecrets restricts self-service registration to clients that
// present one of these tokens, which turns the server into an invitation only
// one and replaces the open m.login.dummy registration flow.
func WithRegistrationSecrets(secrets ...string) Option {
	return func(s *Service) {
		for _, secret := range secrets {
			if secret = strings.TrimSpace(secret); secret != "" {
				s.registrationSecrets = append(s.registrationSecrets, secret)
			}
		}
	}
}

// WithPublicBaseURL publishes the URL clients should use in the well-known
// document and in login and register responses.
func WithPublicBaseURL(url string) Option {
	return func(s *Service) { s.publicBaseURL = strings.TrimRight(strings.TrimSpace(url), "/") }
}

// WithFederation turns the server-server layer on: the signing key of this
// homeserver is generated at start-up, and the API layer mounts the federation
// routes. Without it Lattice is a single-server homeserver, routes and database
// alike.
func WithFederation(enabled bool) Option {
	return func(s *Service) { s.federationEnabled = enabled }
}

// WithRoomVersions replaces the room versions this server speaks. Versions this
// server does not speak are refused at creation, and a room in a version it does not
// speak cannot be joined - which is why the join handshake says so by name rather than
// as a room it could not find.
func WithRoomVersions(versions ...string) Option {
	return func(s *Service) { s.roomVersions = versions }
}

// New builds a service for the given database and server name.
func New(db *persist.Database, serverName string, tokens *auth.TokenService, opts ...Option) (*Service, error) {
	s := &Service{
		db:                db,
		serverName:        serverName,
		hub:               realtime.NewHub(),
		tokens:            tokens,
		now:               time.Now,
		maxUploadSize:     DefaultMaxUploadSize,
		reservationWindow: DefaultMediaReservationWindow,
		outboxAge:         OutboxAge,
		content:           mediastore.Inline(),
		roomVersions:      append([]string(nil), SupportedRoomVersions...),
		uiaSessions:       map[string]*authSession{},
		push: &pushDelivery{
			client: &http.Client{Timeout: pushGatewayTimeout},
			queue:  make(chan pushTask, pushQueueDepth),
		},
	}
	for _, opt := range opts {
		opt(s)
	}
	// The counter is seeded from the highest position the database holds, not from the highest
	// event: a restarted server must not hand out positions it already issued, or the clients
	// holding a since token around that point stop seeing anything at all.
	pos, err := db.LatestStreamPos()
	if err != nil {
		return nil, err
	}
	s.stream.Store(pos)
	s.committed.Store(pos)
	// The signing key is minted at start-up whether or not the server-server API is
	// mounted, because every event this server creates is hashed and signed with it.
	// A server that started signing later would hold events that no other homeserver
	// can check, and rooms created before the first key existed cannot be repaired
	// afterwards: the signature and the hash are part of what those events are.
	if _, err := s.SigningKey(context.Background()); err != nil {
		return nil, err
	}
	// Default push rules are rows written once, when an account is created, so a rule this
	// binary learned after those accounts were made is simply missing from them - and a
	// client asking for it is told no such rule exists. Accounts are brought to the rule set
	// the running binary seeds here, the way the schema is brought up when the database is
	// opened.
	if err := s.RepairDefaultPushRules(context.Background()); err != nil {
		return nil, err
	}
	// Every timeline this server reads is sorted by a position it counts for itself, and the
	// events written before that column existed have none - which would sort a room's whole past
	// before anything counted. So the positions are counted once, here, the way the schema is
	// brought up when the database is opened.
	if err := s.RepairTopoPositions(context.Background()); err != nil {
		return nil, err
	}
	// Which event is a leaf is read off a table rather than off the graph, because the read is on
	// the path of every send - and a table that is only ever added to drifts into a set of
	// branches that stops matching the graph it names.
	if err := s.RepairGraphLeaves(context.Background()); err != nil {
		return nil, err
	}
	// Content lives outside the database when a directory was named for it. The directory is
	// created here rather than on the first upload because a server that cannot write to its own
	// media path should say so while it is starting, not while somebody is mid-upload.
	if s.mediaDir != "" {
		store, err := mediastore.FileStore(s.mediaDir)
		if err != nil {
			return nil, fmt.Errorf("opening the media directory %s: %w", s.mediaDir, err)
		}
		s.content = store
		// Files no row claims are garbage from a write that died; rows whose file is gone are
		// content this server has promised and can no longer deliver. Both are found here rather
		// than at the moment a client notices.
		if swept, err := s.sweepContent(mediaOrphanGrace); err != nil {
			log.Printf("media: the sweep of %s did not finish: %v", s.mediaDir, err)
		} else {
			value := swept
			s.mediaSweep.Store(&value)
		}
	}
	return s, nil
}

// DB exposes the storage layer to the API package.
func (s *Service) DB() *persist.Database { return s.db }

// FederationEnabled reports whether this process serves the server-server API.
func (s *Service) FederationEnabled() bool { return s.federationEnabled }

// Tokens exposes the token service to the API package.
func (s *Service) Tokens() *auth.TokenService { return s.tokens }

// ServerName returns the configured homeserver name.
func (s *Service) ServerName() string { return s.serverName }

// Hub returns the realtime hub used to wake long polling sync calls.
func (s *Service) Hub() *realtime.Hub { return s.hub }

// Now returns the current time using the injected clock.
func (s *Service) Now() time.Time { return s.now() }

// NowMS returns the current time in unix milliseconds.
func (s *Service) NowMS() int64 { return s.now().UnixMilli() }

// nextStreamPos allocates the next event stream position. Positions are shared
// by all rooms so a single token can describe a global sync position.
func (s *Service) nextStreamPos() uint64 {
	return s.stream.Add(1)
}

// StreamPos returns the position the counter has reached. It runs ahead of the
// store, because a position is taken before the row that carries it lands, so it
// is only fit for ordering writes among themselves.
func (s *Service) StreamPos() uint64 { return s.stream.Load() }

// healStreamPos moves the position counter above the highest position the database holds, and says
// whether it had to.
//
// A server allocates from a counter seeded at start-up, which is correct as long as it is the only
// writer. `lattice import-synapse` run against a database that is being served is not that: it takes
// a block of positions of its own, and every send afterwards collides - the operator sees
// "duplicated key not allowed" on PUT /send and no reason attached. Measured on 2026-12-07 after a
// 18 815-event history import: the database stood at 27 218 while the running server was still handing
// out positions from 8 4xx, and no message could be written until the server was restarted.
//
// So the collision is read as what it is: the counter is behind. The answer is to move it above the
// database and try the write again, not to ask an operator to restart a homeserver because a
// maintenance command was allowed to run while it was up. A conflict the counter was NOT behind is a
// different unique index - an event id this server already holds - and this says so by returning false
// rather than healing into a retry that cannot help.
func (s *Service) healStreamPos() bool {
	latest, err := s.db.LatestStreamPos()
	if err != nil {
		return false
	}
	for {
		here := s.stream.Load()
		if here > latest {
			return false
		}
		if s.stream.CompareAndSwap(here, latest) {
			log.Printf("stream: a writer outside this process holds positions up to %d; the counter moved above it "+
				"(was %d) and the refused write is retried once", latest, here)
			return true
		}
	}
}

// committedStreamPos returns the highest position whose change is stored. A sync
// answers from this, never from StreamPos: a reader that took the counter between
// a write taking its position and that write landing would answer from a position
// it never saw the change of, and every token after it then skips that change for
// good. A long poll is the reader that hits this most, because it reads at the
// moment it wakes — which is a breath after the write allocated its position.
//
// The answer only ever grows, so a room being forgotten (which deletes rows and
// with them the highest stored position) cannot hand a client a token behind one
// it already holds.
func (s *Service) committedStreamPos() uint64 {
	pos, err := s.db.LatestStreamPos()
	if err != nil {
		// A database that cannot answer is not a reason to answer from the unsafe
		// counter: the last known stored position is behind the writes either way,
		// and being behind only means a change is read twice.
		return s.committed.Load()
	}
	for {
		previous := s.committed.Load()
		if pos <= previous {
			return previous
		}
		if s.committed.CompareAndSwap(previous, pos) {
			return pos
		}
	}
}

// Token renders a stream position as a sync token.
func (s *Service) Token(pos uint64) string { return auth.StreamPos(pos) }

// ParseToken converts a sync token into a stream position, strictly.
//
// A client that hands over a position of the server this one replaced gets M_UNKNOWN_POS here, which
// is the letter of the specification. Endpoints that face a person's app want [Service.PositionOf]
// instead, because the client in this field cannot act on that answer (carriedpos.go).
func (s *Service) ParseToken(token string) (uint64, error) {
	pos, err := auth.ParseStreamPos(token)
	if err != nil {
		// A token this server cannot read is not a mistake in the request. It is a token some
		// other server issued - and in a migration it is the token every carried client sends,
		// because the person did not log in again and their app still holds the old position.
		// The spec's answer for that is M_UNKNOWN_POS, which a client acts on by throwing the
		// token away and syncing from the start. M_INVALID_PARAM is a hard error it keeps showing,
		// which turns a working account into one that looks broken.
		return 0, matrix.ErrUnknownPos("the batch token %q was not issued by this server", token)
	}
	return pos, nil
}

// Notify wakes all long polling sync calls. Call it after persisting new data.
func (s *Service) Notify() { s.hub.Notify() }

// LocalRoom reports whether this homeserver hosts a room.
//
// For a room version up to 11 that is a question about the identifier: the id names the
// server that made the room, so this server hosts it exactly when the id names this
// server. Room version 12 breaks that reading - the id is a hash of the room's create event
// and names no server at all - so the same question is asked of the room itself: the server
// named by the creator in that create event is the one that made the room, which is what
// the identifier used to say.
//
// Holding a copy is deliberately not the test. An invite leaves a room row behind on the
// invited server, and a past join leaves one where the user once was; a server that treated
// either as hosting would answer a join from its own copy instead of asking the room, and
// would write a membership the room has not agreed to - the two servers then hold different
// histories under one room id. The places that need the weaker fact ("do we know this room?")
// read the room row directly.
func (s *Service) LocalRoom(roomID string) bool {
	if !matrix.IsHashedRoomID(roomID) {
		return matrix.DomainOf(roomID) == s.serverName
	}
	room, err := s.db.RoomRepo.Get(roomID)
	if err != nil {
		return false
	}
	return matrix.DomainOf(room.Creator) == s.serverName
}

// LocalUser reports whether a user identifier belongs to this homeserver.
func (s *Service) LocalUser(userID string) bool {
	return matrix.DomainOf(userID) == s.serverName
}

// UserExists reports whether a local user account exists and is active.
func (s *Service) UserExists(ctx context.Context, userID string) bool {
	if !s.LocalUser(userID) {
		return false
	}
	user, err := s.db.UserRepo.GetByID(userID)
	if err != nil {
		if persist.IsNotFound(err) {
			log.Printf("user lookup failed for %s: %v", userID, err)
		}
		return false
	}
	return !user.Deactivated
}

// RoomOrAlias resolves a room ID or alias into a room ID.
func (s *Service) RoomOrAlias(ctx context.Context, idOrAlias string) (string, error) {
	if idOrAlias == "" {
		return "", matrix.ErrNotFound("no such room")
	}
	switch idOrAlias[0] {
	case '#':
		alias := matrix.Alias(idOrAlias)
		if !alias.Valid() {
			return "", matrix.ErrInvalidRequest("invalid room alias %q", idOrAlias)
		}
		if alias.Domain() != s.serverName {
			// The alias belongs to another server, which is the only one that knows what
			// it points at. Asking is what the specification's alias resolution is: an
			// answer of "not hosted here" without the question leaves a client with a room
			// it cannot reach although it named it exactly.
			return s.ResolveRemoteAlias(ctx, alias)
		}
		row, err := s.db.AliasRepo.Get(idOrAlias)
		if err != nil {
			if persist.IsNotFound(err) {
				return "", matrix.ErrNotFound("no such alias %s", idOrAlias)
			}
			return "", matrix.ErrInternal(err)
		}
		return row.RoomID, nil
	case '!':
		return idOrAlias, nil
	default:
		return "", matrix.ErrInvalidRequest("%q is not a room ID or alias", idOrAlias)
	}
}

// MustRoom resolves a room ID or alias and verifies the room exists.
func (s *Service) MustRoom(ctx context.Context, idOrAlias string) (*persist.Room, error) {
	roomID, err := s.RoomOrAlias(ctx, idOrAlias)
	if err != nil {
		return nil, err
	}
	room, err := s.db.RoomRepo.Get(roomID)
	if err != nil {
		if persist.IsNotFound(err) {
			return nil, matrix.ErrNotFound("no such room %s", roomID)
		}
		return nil, matrix.ErrInternal(err)
	}
	return room, nil
}

// FormatPos renders a stream position without the token prefix, for pagination
// tokens of room history.
func FormatPos(pos uint64) string { return strconv.FormatUint(pos, 10) }

// every runs tick on a ticker until ctx is cancelled or the returned stop function
// is called. The stop function waits for the pass that is already running, so a
// process that stops a loop holds no stray goroutine. A non-positive period
// switches the loop off instead of spinning, which is how an operator turns a
// background job off without a second setting for it.
//
// tick is handed the loop's own context: a pass that should end when the loop is
// stopped reads it, and a pass that must finish whatever the stop reason passes it
// up and keeps the caller's context instead.
func every(ctx context.Context, period time.Duration, tick func(context.Context)) func() {
	if period <= 0 {
		return func() {}
	}
	loopCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(period)
		defer ticker.Stop()
		for {
			select {
			case <-loopCtx.Done():
				return
			case <-ticker.C:
				tick(loopCtx)
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}
