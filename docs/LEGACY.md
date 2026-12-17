# Legacy surface this server carries

**What this file is for.** The commissioning instruction for the RTC work was *"only the newest
default standard — legacy and such need not be supported in Lattice"*. That instruction holds as the
default, and this file is where the exceptions to it are kept. A compatibility reading that is not
written down here should be treated as a bug, and one that is written down here is a debt with a
name, a price, and a way out.

The machine-readable form of the same ledger is served at `GET /_lattice/legacy` (admin token), and
`internal/service/legacy.go` holds the rows. A unit test
(`tests/unit/legacy_test.go`) refuses a row that names no code, or code that no longer exists, so
this ledger cannot quietly drift away from the source it describes.

**The rule for adding one.** Say what the field measurement was, not what a client might do; name
the exit; name who has to change for that exit; and count its use if the reading is on a hot path.
**The rule for dropping one** is at the bottom of this file.

| Row | Kind | What is accepted | Since | Where |
| --- | --- | --- | --- | --- |
| [L1](#l1--the-legacy-call-membership-event) | legacy | `org.matrix.msc3401.call.member` as a call-membership claim | 0.2.40 | `internal/persist/sticky.go`, `internal/service/livekitwebhook.go`, `internal/service/livekit.go` |
| [L2](#l2--the-unhashed-sfu-participant-identity) | legacy | the plain `membershipID` as an SFU participant identity | 0.2.40 | `internal/service/livekitwebhook.go` (`liveKitIdentityMatches`) |
| [L3](#l3--msc4354s-unstable-stickiness-name) | unstable | `org.matrix.msc4354.sticky_duration_ms` beside `sticky_duration_ms` | 0.2.33 | `internal/api/events.go` |
| [L4](#l4--msc4140s-unstable-shape-and-synapses-stored-field-names) | unstable | delayed events on the unstable path, `org.matrix.msc4140.delay`, Synapse's stored field names | 0.2.38 | `internal/api/delayed.go`, `internal/persist/delayed.go` |
| [L5](#l5--the-receipt-edu-shape-a-synapse-peer-parses) | interop | the receipt EDU shaped for Synapse's `on_receipt_edu` | 0.2.30 | `internal/service/fedsend.go` |
| [L6](#l6--sliding-syncs-unstable-path) | unstable | sliding sync under `org.matrix.simplified_msc3575` beside `/v4/sync` | 0.2.19 | `internal/api/routes.go`, `internal/api/sliding.go` |
| [L7](#l7--one-sfu-under-both-transport-names-and-at-its-old-paths) | unstable | one LiveKit transport announced as `m.livekit` **and** `livekit`, and served at MSC4195's old unstable paths | 0.2.45 | `internal/service/livekit.go` (`RTCFoci`), `internal/api/rtc.go` |

---

## L1 — the legacy call membership event

**What is read.** A state event of type `org.matrix.msc3401.call.member` at the key
`_<user_id>_<device_id>_m.call`, whose content may carry `membershipID` (or `membership_id`),
`device_id`, `expires`, `membership`, and `application` either as the string `m.call` or as
`{"type": "m.call"}`. It counts as a claim on a call seat when it does not say `leave`, has not run
past its own `expires` (measured from the event's `origin_server_ts`), and its author is still joined
to the room.

**Why it is here.** Measured, not assumed. The operator's federation partner holds **35** of these
events and **zero** `m.rtc.member`; the clients in use (Element Web with matrix-js-sdk/Element Call,
Element X with the rust-sdk) write the legacy event. A gate that read only MSC4143 therefore removed
every caller in a live call, once a minute, in this server's own log:

```
14:31:32 livekit: removed @operator:lab.example.org:pj8QOet5T1 from 0QotORou…: no live m.rtc.member event in this slot names that participant
14:31:32 livekit: removed @operator:matrix.example.org:DMLUGAXTSQ from 0QotORou…: no live m.rtc.member …
14:31:32 livekit: reconcile removed 3 participant(s) whose Matrix membership had ended
```

The SFU's own close reasons for that window: **16× `SERVICE_REQUEST_REMOVE_PARTICIPANT`** (us) against
4× `CLIENT_REQUEST_LEAVE` (the user hanging up) and 5× `IDLE_TIMEOUT`, all connections `udp`. What the
operator reported — "reconnecting", "connection lost", "waiting for media" — was this server ending
calls the room permitted.

**Where.** `persist.LegacyCallMemberOf`, `matrix.TypeLegacyCallMember`, and in the service:
`legacyCallClaims`, `legacyClaimLivesOn`, `legacyCallMemberHere` (asked by SFU identity, which is what
the webhook and the reconcile pass carry) and `legacyClaimJoins` (asked by sender and member id, which
is what `LiveKitParticipantAllowed`/`RTCMemberIsJoined` carry — the two shapes must agree, or an
operator's check contradicts the server's own removals).

**What stays strict.** MSC4143's sticky `m.rtc.member` is asked **first** and is the primary claim. A
`membership: leave` ends the legacy claim, a claim past its own `expires` ends, and a person who left
the room is removed — each of those is tested. `expires` is not courtesy: the legacy dialect has no
other way to end a session whose browser never sent its leave.

**How to tell whether it is still needed.** It counts. `service.LegacyCallMembershipUses()`, on
`/_lattice/legacy` as `uses`, and in the log:

```
livekit: a call seat rests on the legacy org.matrix.msc3401.call.member claim; this server reads that dialect only until the clients write m.rtc.member (docs/LEGACY.md)
livekit: 4 call seat(s) so far rest on the legacy org.matrix.msc3401.call.member claim (docs/LEGACY.md: the count is what says when the reading can go)
```

**Exit.** The counter stops growing over a period of real calls **and** the room's state holds no
legacy event whose author is joined. A zero since a restart only says "no call since this restart",
so read it across days, not minutes.

**The lever, measured 2026-12-17.** Until v0.2.72 this server implemented MSC4354 without
advertising `org.matrix.msc4354` in `/versions`, and the flag is precisely what the clients ask:
matrix-js-sdk gates sticky sending on it (`UNSTABLE_MSC4354_STICKY_EVENTS`, client.ts) and Element
Call chooses `matrix_2_0` over `compatibility` by reading it. With the flag live, the exit above is
a question of client versions and days, not of the homeserver. (An earlier version of this paragraph
attributed the mobile `CLIENT_REQUEST_LEAVE` of 2026-12-17 to a sticky-only client refusing a room
that held this row; the fourth FINDINGS entry of that day measured the real cause - the phone's
account simply had no power to write either dialect - and the dialect refusal remains unproven in
the field.)

**Who to chase, and what to ask.** matrix-js-sdk / Element Call and matrix-rust-sdk / Element X: write
`m.rtc.member` (MSC4143) and stop writing `org.matrix.msc3401.call.member`. One sentence for the
conversation: *a homeserver that is told to remove whoever is not entitled can only act on the state
you write, so a server that must serve both dialects is a server that can be blamed for ending a call
it could not see.*

---

## L2 — the unhashed SFU participant identity

**What is accepted.** A participant whose identity equals the plain `membershipID` (the
`<user_id>:<device_id>` string), next to MSC4195's
`base64(sha256(canonical JSON [sender, memberID]))`, which is what this server mints.

**Why.** The standalone LiveKit JWT service this server replaces issues the member id in the clear.
One LiveKit room therefore holds participants admitted by either issuer — measured as both shapes in
the operator's room. Refusing the plain form is not strictness either: those participants are named
by the same room state, so the entitlement check does not need the hash to know them.

**Exit.** This server is the only token issuer for the LiveKit deployment — every homeserver sharing
that SFU runs Lattice or another MSC4195 server. Then match the hash alone.

**Who to chase.** Whoever runs the homeservers that share `sfu.example.org`, and whoever runs the
standalone JWT service: retire it or give it MSC4195's derivation.

---

## L3 — MSC4354's unstable stickiness name

**What is accepted.** `sticky_duration_ms` **and** `org.matrix.msc4354.sticky_duration_ms`, in the
query string and in the body.

**Why.** The MSC is unreleased, so clients send the prefixed name. A non-sticky `m.rtc.member` means
MSC4195 removes the participant — reading only the stable name would end calls as they start.

**Deliberately not emitted.** The unstable *response* names (`msc4354_sticky` section,
`unsigned.msc4354_sticky_duration_ttl_ms`): a client that cannot see a running session is the first
thing to settle if that ever shows up in a call.

**Exit.** MSC4354 lands in a released specification; keep the plain name, drop the prefixed one after
a release in which both are read and no client writes the prefix.

---

## L4 — MSC4140's unstable shape, and Synapse's stored field names

**What is accepted.** Delayed events on
`/_matrix/client/unstable/org.matrix.msc4140/…`, `org.matrix.msc4140.delay` on `/send` and `/state`
with the older `delay` parameter beside it, and a scheduled event answered with `delay` and
`running_since` beside `delay_ms` and `delayed_since_ts`.

**Why.** Element X asks the unstable path and sends `org.matrix.msc4140.delay` today — measured on a
live call with `delay=3600000`. The field pair in the answer follows the server already in this field
so a client that reads its own scheduled event back sees what it expects; the error code
`ORG.MATRIX.MSC4140_DELAY_TOO_LARGE` is byte-equal to Synapse's for the same reason.

**Exit.** Delayed events are released: serve the stable path and stable field, keep the unstable pair
for one release, then drop it together with the Synapse-shaped column pair.

---

## L5 — the receipt EDU shape a Synapse peer parses

**What is sent.** `room → receipt type → user → {event_ids, data}`, which is what Synapse's
`on_receipt_edu` reads, rather than the sketch in the specification (which omits the event id
altogether).

**Why.** The federation partner in this deployment is Synapse. This row exists so the choice reads as
a known accommodation rather than as an oversight.

**Exit.** Realistically none while peers parse the other shape — the honest status is permanent, and
the specification's EDU sketch is what would have to be corrected.

---

## L6 — sliding sync's unstable path

**What is served.** `POST /_matrix/client/unstable/org.matrix.simplified_msc3575/sync` beside the
stable `POST /_matrix/client/v4/sync`, advertised in `/versions` as both `org.matrix.simplified_msc3575`
and `org.matrix.simplified_msc3575.stable`.

**Why.** Clients written before MSC4186 was merged ask the unstable path. One handler answers both, so
the cost is a route registration rather than a second dialect.

**Exit.** No request on the unstable path in the access log over a period of use; then delete the
route and the unstable `/versions` entry.

---

## L7 — one SFU under both transport names, and at its old paths

**What is served.** One LiveKit SFU, announced twice: `{type: "m.livekit", url, server_name}` first
and `{type: "livekit", url, server_name}` after it, in `GET /_matrix/client/v1/rtc/transports` and in
`org.matrix.msc4143.rtc_foci` of the client well-known. Plus the paths this transport had before
MSC4195 was given stable names: `GET /_matrix/client/unstable/org.matrix.msc4143/rtc/transports`
(which answers `rtc_transports` beside `transports`) and
`POST /_matrix/client/unstable/{org.matrix.msc4195,io.element.msc4195}/rtc/livekit/get_token`.

**Why, measured.** Two field reports on 2026-12-06, both from a room this server hosted.

1. Element Web refused every call it tried to start or join: *"The server is not configured to work
   with Element Call and no other call participant provides a usable transport"*
   (`MISSING_MATRIX_RTC_TRANSPORT`, `Domain: lab.example.org`). Another client — Smaltino — made
   and received calls in the same room on the same release.
2. The transport endpoint answered 200 the whole time, with `[{type: "m.livekit", url: …}]` in the
   body. The client's own source closes the gap: element-call's LiveKit backend asks for
   `transportTypes: ["m.livekit", "livekit"]` *today*, and `discoverLocalTransport()` throws exactly
   that error when no entry matches its list and no fallback was configured. A build from before the
   rename asks for `["livekit"]` and finds nothing in an answer that is otherwise correct.

So the wall was a **type name**, not the SFU, not the token, not the room. Naming one thing by both
of its names is cheaper than telling a person their browser client cannot call, and it is reversible:
the entries are generated from one function (`Service.RTCFoci`) and the paths are twins of one handler
each.

**What is *not* carried by this row.** No `livekit_service_url` appears in either entry, and there is
no `/sfu/get`. Both entries describe an SFU whose token this homeserver signs; a client that requires
`livekit_service_url` requires a standalone LiveKit JWT service, and this row is not a license to
invent one. That refusal is in "Not carried", and it stays.

**Exit.** Nothing asks a name other than `m.livekit` at `GET /_matrix/client/v1/rtc/transports`, or at
the unstable paths at all, across a period of real calls. Then: delete `LegacyLiveKitTransportType`,
the twin routes and `handleRTCTransportsUnstable`, and let `RTCFoci` return one entry again —
which is the shape `TestTheCallTransportIsInBothPlacesAClientMayLook` and
`TestRTCTransportsAreAnnouncedOnlyWithAnSFU` were amended *away from* on 2026-12-06, with the reason
written above the assertions.

**Chase.** matrix-js-sdk / Element Call builds older than the MSC4195 rename, and Element Web's widget
flow that still calls `unstable/io.element.msc4195/rtc/livekit/delegate_delayed_leave`: MSC4195
assigns `m.livekit` and the `/v1` paths.

---

## L8 — a batch token from the server this one replaced, answered as a first sync

**What is accepted.** Any client position this server did not issue — `/sync`'s `since`, `/messages`'
`from`, `/relations`' and `/threads`' `from` and `to`, `/keys/changes`' `from` and `to` — is treated as
though the parameter had not been sent, and counted. A `/sync` therefore answers a full sync; a backward
`/messages` page answers the newest events, because a backward page from position zero would be empty
and an empty page reads as an empty room. `-carried-pos reject` (env `LATTICE_CARRIED_POS`) restores the
specification's `M_UNKNOWN_POS` for every one of them.

**Why, measured.** An account carried over by `lattice import-synapse` keeps the position it synced at
on the old homeserver, because the whole point of the import is that the person does not log in again.
Synapse writes that position as `s1054_110_0_…`; this server numbers its stream differently, so the
first request after a takeover cannot be honoured.

The specification's answer to that is `M_UNKNOWN_POS`, and the specification expects a client to act on
it by throwing the token away and syncing from the start. On 2026-12-06 — the day matrix.example.org
moved here — that expectation was checked against the client in the field and did not hold:

- Element Web showed `M_UNKNOWN_POS` for `s83141_1201662_…` and stayed there.
- `matrix-js-sdk`'s `src/sync.ts` (develop, fetched the same day) does not contain the string
  `M_UNKNOWN_POS` anywhere. Its error path increments `failedSyncCount`, starts keep-alives and after
  three failures sets `SyncState.Error` — retrying the same token.
- The sliding-sync path, which Element X uses, restarts transparently (matrix-rust-sdk pull 1193 says
  so and the field agreed): those clients recovered on their own.

A server may reasonably insist that clients implement the specification. It may not reasonably insist
it on the day of a migration the server itself chose, so the leniency lives here, with a counter, rather
than in every client that would otherwise have to be patched first.

**What it costs, and what it cannot tell.** One full sync per device, once: every response carries a
position this server issued and clients store it. The rule cannot distinguish "the token of the server
this one replaced" from "a token mangled in transit" — both are unreadable and a batch token is opaque —
which is why it is logged once per distinct token and counted in `GET /_lattice/legacy`.

**Exit.** `CarriedPositionUses` stops growing for thirty days while the accounts are in daily use. Then
delete `PositionOf`'s rule, the `-carried-pos` flag and this row, and let the endpoints call
`ParseToken`, which is strict.

**Chase.** matrix-js-sdk: handle `M_UNKNOWN_POS` on v2 `/sync` the way sliding-sync and
matrix-rust-sdk already do. The argument is not specific to this server — it applies to any homeserver
a person migrates away from.


## L9 — a room that never named a slot is a room where calling works

**What is accepted.** A call token is signed for a room that holds **no `m.rtc.slot` event** for the slot
at all. A slot the room *closed* (an event whose `status` is anything other than `open`) is still refused,
and so is anybody who is not joined to the room. Counted as `SlotlessRoomUses` in `GET /_lattice/legacy`.

**Why, measured.** MSC4196 does not open a slot from the server: it has the **client** put the open
`m.rtc.slot` event into the `initial_state` of a `private_chat` or `trusted_private_chat` `/createRoom`,
"so that a plain member can start a call without depending on a room administrator to send the slot event
later". A room written by an older server has therefore never seen one, and MSC4195 makes *room
membership* the authorisation for a token — not the presence of a state event.

The field measurement was a direct message imported from Synapse on 2026-12-06. Both people were joined,
both dialled, and every token request answered:

```
403 M_FORBIDDEN  slot m.call#room is not open in !<room-id>:matrix.example.org:
                 the room holds no open m.rtc.slot event for this slot
```

The room's only call state was a pile of legacy `org.matrix.msc3401.call.member` rows the import had
carried (row L1). Calls had worked on the previous server because that one — `lk-jwt-service` — trusted
membership. Reading an absent event as a refusal turned every imported room, and every room created by a
client whose slots flag is off, into a room where calls are forbidden; an absent event is silence, not a
refusal.

**What it costs, and what it cannot tell.** A room cannot *disable* calling by forgetting the event,
because forgetting and refusing look the same from here. A room that wants calls off writes the event with
`status: closed`, which is honoured, and MSC4196's own wording about the preset default implies the same
distinction. Rooms this server creates get the open slot at creation (already shipped,
`TestCallSlotIsBornWithTheRoom`), so the fallback only ever fires for rooms that came from elsewhere.

**Exit.** `SlotlessRoomUses` stops growing for a release and no room imported from another server is left;
then drop the `noEvent` branch of `rtcSlotState` in `internal/service/livekit.go` so an absent slot event
is refused again.

**Chase.** Nobody's client: this row retires when the rooms do. What *is* worth chasing is MSC4196's
server-side alternative — writing the open slot into a room that has none, a one-time repair pass — which
would retire the row without waiting for rooms to be rebuilt.

## Not carried, on purpose

Saying what was refused is as much a part of this ledger as what was accepted — it is what "only the
newest standard" bought.

- **`/sfu/get` and `/sfu/match`**, the client API of the standalone LiveKit JWT service. Clients talk
  MSC4143's `/_matrix/client/v1/rtc/*`. Consequence, stated plainly: a client old enough to know only
  `/sfu/get` cannot call on this server.
  The same refusal shows one step earlier, in discovery: the transport this server publishes —
  `/.well-known/matrix/client` under `org.matrix.msc4143.rtc_foci`, and `/rtc/transports` — names the
  SFU by `url` and never by `livekit_service_url`, because there is no JWT service behind it. A client
  that understands only `livekit_service_url` finds no transport here and says so out loud, in words
  worth handing to whoever runs it: `MISSING_MATRIX_RTC_TRANSPORT`, "The server is not configured to
  work with Element Call and no other call participant provides a usable transport".
- **Legacy 1:1 VoIP call control.** `m.call`, `m.call.invite`, `m.call.candidates` are delivered as
  ordinary events, but this server implements no legacy call state machine and runs no TURN: it
  answers `GET /_matrix/client/v3/voip/turnServer` with a completely empty object, the spelling
  Synapse uses for "none configured" - clients branch on the absence of `uris`, and an empty array
  is truthy in JavaScript, so answering `{"uris": []}` makes matrix-js-sdk build `{urls: []}` into
  `RTCPeerConnection` and die on "ICE server parsing failed: Empty uri" before the call starts
  (measured 2026-12-17, Element Web voice button; the old `livekit-eturnal` that would have served
  this path is retired and served 0 allocations in life - RT-10).
- **`LIVEKIT_FULL_ACCESS_HOMESERVERS`.** Not needed: room membership is a local row here, so the
  check is a query rather than a list of trusted servers.
- **Synapse's database tables that have no Lattice counterpart** (`user_ips`, `user_directory`,
  `profile_updates`, `push_rules_stream`, third-party IDs, media, room history) — see
  `docs/IMPORT-PLAN.md` for the measured list and the reason each is left.

## How to drop a row

1. **Read the evidence, over days.** `GET /_lattice/legacy` (`uses`), the log lines named in the row,
   and for state-shaped rows a look at what the rooms actually hold.
2. **Confirm the upstream change landed**, not just was promised: a release note, a version, and a
   client that writes the new thing in a room on this server.
3. **Delete the reading, its tests, its row here, and its row in `internal/service/legacy.go` in one
   commit.** A row that survives its code is worse than no ledger: it teaches people that this file
   lies.
4. **Say what breaks, for whom** in the release note. Anyone whose client still writes the old thing
   will meet a refusal, and the refusal should name the reason rather than be a 500.
