package service

// LegacyRow is one piece of surface this server accepts that the current specification does not
// write, described far enough to be dropped later.
//
// The rows are the machine-readable half of docs/LEGACY.md. They exist because "we only support the
// newest standard" is a promise that silently turns into "we break your calls" once a compatibility
// reading is added without a place that remembers why it was added, what it costs, and what would
// have to change upstream before it can go. Whoever is chasing an upstream fix should not have to
// read this server's source to answer "what exactly do you still accept from us, and how would you
// know it stopped happening".
//
// Uses counts what this process has seen of the reading since it started, or -1 when nothing counts
// it. A zero is only evidence over days, which is why the row also names where to look.
type LegacyRow struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"` // legacy, unstable, or interop
	What  string `json:"what"`
	Added string `json:"added"` // the release that started accepting it
	Code  string `json:"code"`  // where the reading lives, checked to exist by a test
	Why   string `json:"why"`   // the measured reason, not a hypothetical
	Exit  string `json:"exit"`  // what has to be true before this may be deleted
	Chase string `json:"chase"` // who has to change for that to happen
	Uses  int64  `json:"uses"`
}

// LegacyAudit is docs/LEGACY.md as data, served at GET /_lattice/legacy.
//
// Keep the two in step: a row added here without a paragraph there is a reading nobody will ever
// find, and a paragraph without a row is one nobody will ever drop.
func LegacyAudit() []LegacyRow {
	return []LegacyRow{
		{
			ID:   "L1",
			Kind: "legacy",
			What: "org.matrix.msc3401.call.member read as a call-membership claim (state key " +
				"_<user_id>_<device_id>_m.call; membershipID or membership_id, device_id, expires, " +
				"membership, application as a string or as {type}); MSC4143's m.rtc.member stays the " +
				"primary claim and this is only consulted when nothing names the participant that way",
			Added: "0.2.40",
			Code:  "internal/service/livekitwebhook.go",
			Why: "the clients in the field where this server was deployed write the legacy event and " +
				"never m.rtc.member - the operator's peer holds 35 of the former and none of the " +
				"latter - so a gate that read only MSC4143 removed every caller once a minute, which " +
				"the operator reported as reconnecting, connection lost and waiting for media",
			Exit: "LegacyCallMembershipUses stops growing across a period of real calls, and the " +
				"room's state holds no legacy event whose author is joined; then delete " +
				"legacyCallClaims, legacyClaimLivesOn, legacyCallMemberHere, legacyClaimJoins, " +
				"persist.LegacyCallMemberOf, matrix.TypeLegacyCallMember, the fallback in " +
				"rtcMemberJoined, and the four tests that name the legacy dialect",
			Chase: "matrix-js-sdk (Element Web, Element Call), matrix-rust-sdk (Element X): write " +
				"m.rtc.member per MSC4143 and stop writing org.matrix.msc3401.call.member",
			Uses: LegacyCallMembershipUses(),
		},
		{
			ID:   "L2",
			Kind: "legacy",
			What: "an SFU participant identity equal to the plain membershipID, next to MSC4195's " +
				"base64(sha256(canonical [sender, memberID]))",
			Added: "0.2.40",
			Code:  "internal/service/livekitwebhook.go",
			Why: "the standalone LiveKit JWT service this server replaces issues the member id in the " +
				"clear, so one LiveKit room can hold participants admitted by either issuer; " +
				"measured as three identities of both shapes in one room",
			Exit: "this server is the only token issuer of the LiveKit deployment - every homeserver " +
				"that shares the SFU runs Lattice or another MSC4195 server - then drop the plain " +
				"identity from liveKitIdentityMatches and match the hash alone",
			Chase: "whoever runs the other homeservers that share livekit.vaulteq.com, and whoever " +
				"runs the standalone JWT service: retire it, or give it MSC4195's derivation",
			Uses: -1,
		},
		{
			ID:   "L3",
			Kind: "unstable",
			What: "MSC4354 stickiness accepted as sticky_duration_ms and as " +
				"org.matrix.msc4354.sticky_duration_ms, in the query string and in the body",
			Added: "0.2.33",
			Code:  "internal/api/events.go",
			Why: "the MSC is unreleased, so clients send the prefixed name; a non-sticky m.rtc.member " +
				"means MSC4195 removes the participant, which would end calls as they start",
			Exit: "MSC4354 lands in a released specification: keep the plain name, drop the prefixed " +
				"one after a release in which both are read and neither is written by clients",
			Chase: "the MSC editors and the clients that send the prefix today",
			Uses:  -1,
		},
		{
			ID:   "L4",
			Kind: "unstable",
			What: "MSC4140 delayed events served under /_matrix/client/unstable/org.matrix.msc4140/, " +
				"with org.matrix.msc4140.delay on /send and /state and the legacy delay parameter " +
				"beside it, and a scheduled event answered with delay and running_since beside " +
				"delay_ms and delayed_since_ts",
			Added: "0.2.38",
			Code:  "internal/api/delayed.go",
			Why: "Element X asks for the unstable path and sends org.matrix.msc4140.delay today - " +
				"measured on a live call, delay=3600000 - and the answer keeps the field names an " +
				"earlier revision of the proposal and the server in this field use, so a client that " +
				"reads its own scheduled event back sees what it expects",
			Exit: "delayed events are released: serve the stable path and the stable field, keep the " +
				"unstable pair for one release, then drop it and the field pair the answer carries",
			Chase: "the MSC4140 editors and the Element clients that use the unstable path",
			Uses:  -1,
		},
		{
			ID:   "L5",
			Kind: "interop",
			What: "the receipt EDU shaped as room, then receipt type, then user, then an object " +
				"holding event_ids and data - the shape a Synapse peer parses - rather than the " +
				"sketch in the specification, which omits the event id",
			Added: "0.2.30",
			Code:  "internal/service/fedsend.go",
			Why: "Synapse's on_receipt_edu reads that shape, and the operator's federation partner is " +
				"Synapse; the specification's own sketch loses the event the receipt points at",
			Exit: "not droppable while a peer parses the other shape; the honest status is a permanent " +
				"accommodation, written down so it is not mistaken for an oversight",
			Chase: "the specification, if its EDU sketch is ever corrected",
			Uses:  -1,
		},
		{
			ID:   "L6",
			Kind: "unstable",
			What: "simplified sliding sync served under its unstable path " +
				"/_matrix/client/unstable/org.matrix.simplified_msc3575/sync beside the stable " +
				"POST /_matrix/client/v4/sync, and advertised in /versions as both " +
				"org.matrix.simplified_msc3575 and .stable",
			Added: "0.2.19",
			Code:  "internal/api/sliding.go",
			Why: "clients written before MSC4186 was merged ask the unstable path; the same handler " +
				"answers both, so the cost is one route rather than a second dialect",
			Exit: "the clients in this deployment ask /v4/sync - the log shows no request on the " +
				"unstable path over a period of use - then delete the route registration and the " +
				"unstable entry in the /versions flag",
			Chase: "the clients: MSC4186 is merged, ask the stable path",
			Uses:  -1,
		},
		{
			ID:   "L7",
			Kind: "unstable",
			What: "one LiveKit transport announced under both type spellings - m.livekit first, " +
				"livekit second - in GET /v1/rtc/transports and in org.matrix.msc4143.rtc_foci; " +
				"plus the path twins GET /unstable/org.matrix.msc4143/rtc/transports (answering " +
				"rtc_transports beside transports) and POST " +
				"/unstable/{org.matrix.msc4195,io.element.msc4195}/rtc/livekit/get_token",
			Added: "0.2.45",
			Code:  "internal/service/livekit.go",
			Why: "a client built in the middle of MSC4195's rename asks for type \"livekit\" and " +
				"reads rtc_transports at the unstable path; this server answered 200 with " +
				"[{type: m.livekit}] and Element Web reported \"The server is not configured to " +
				"work with Element Call\" (MISSING_MATRIX_RTC_TRANSPORT) in a room its own server " +
				"hosted, while another client in the same room called without trouble. The type " +
				"name was the wall, not the SFU",
			Exit: "no client in this deployment asks a name other than m.livekit at /v1/rtc/transports " +
				"over a period of real calls: then delete LegacyLiveKitTransportType, the twin routes " +
				"and handleRTCTransportsUnstable, and announce one entry again",
			Chase: "matrix-js-sdk / element-call builds from before the rename, and any client still " +
				"pointing at a LiveKit JWT service: MSC4195 assigns m.livekit and the /v1 paths, and " +
				"the homeserver is the one that signs the token",
			Uses: -1,
		},
		{
			ID:   "L8",
			Kind: "interop",
			What: "a batch token this server did not issue (a /sync since, a /messages from, a " +
				"/relations or /threads from or to, a /keys/changes from or to) answered as if the " +
				"parameter had not been sent, instead of with M_UNKNOWN_POS",
			Added: "0.2.47",
			Code:  "internal/service/carriedpos.go",
			Why: "an imported account keeps the position its old server gave it, because the person " +
				"did not log in again - that is the acceptance criterion of the import. The " +
				"specification's answer is M_UNKNOWN_POS and the specification expects the client to " +
				"drop the token and sync from the start. matrix-js-sdk's src/sync.ts (develop, " +
				"2026-12-06) contains no such handling: it counts failures and after three puts the " +
				"client in SyncState.Error, retrying the same token - measured on the day " +
				"matrix.enimatek.nl moved here, where Element Web showed the error and never " +
				"recovered while the sliding-sync path restarted on its own",
			Exit: "CarriedPositionUses stops growing for thirty days while the accounts are in daily " +
				"use (GET /_lattice/legacy is the place that says so); then delete PositionOf's rule " +
				"and the -carried-pos flag and let every endpoint call ParseToken, which is strict",
			Chase: "matrix-js-sdk: handle M_UNKNOWN_POS on v2 /sync the way sliding-sync and " +
				"matrix-rust-sdk already do (drop the position, do a full sync) - the same argument " +
				"applies to any server a person migrates away from",
			Uses: CarriedPositionUses(),
		},
		{
			ID:   "L9",
			Kind: "interop",
			What: "a call token signed for a room that holds no m.rtc.slot event for the slot at " +
				"all (a slot the room never named is treated as open; a slot the room closed is " +
				"still refused)",
			Added: "0.2.50",
			Code:  "internal/service/livekit.go",
			Why: "MSC4196 has the client put the open slot event into the initial_state of a " +
				"private_chat or trusted_private_chat /createRoom - so that room members can call " +
				"without depending on an administrator sending the event later - which means a room " +
				"created before a client did that has no event to be found. Measured 2026-12-06 in a " +
				"direct message imported from Synapse: both people joined, both dialled, every token " +
				"request answered 403 slot m.call#room is not open in " +
				"!phWiIiQPMGzqTLIcJt:matrix.enimatek.nl, and the room's only call state was the " +
				"legacy org.matrix.msc3401.call.member rows the import carried. An absent event is " +
				"silence, not a refusal",
			Exit: "when SlotlessRoomUses stops growing for a release (watch GET /_lattice/legacy) " +
				"and no room imported from another server is left, drop the noEvent branch of " +
				"rtcSlotState so an absent slot event is refused again. Rooms Lattice creates already " +
				"carry the event - see TestCallSlotIsBornWithTheRoom",
			Chase: "nobody: this row retires when the rooms do, not the clients. A client that wants " +
				"a room's calls explicitly switchable writes the slot event with status closed",
			Uses: SlotlessRoomUses(),
		},
	}
}
