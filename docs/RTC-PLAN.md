# Video calls over LiveKit — the plan

Split out of TODO.md on 2026-11-04. The MatrixRTC work (MSC4143/4195) is planned here with its own
L-numbered steps, so it does not collide with the release-plan numbering in
[STEPS-LOG.md](STEPS-LOG.md).


---

## Video calls over LiveKit — the plan (added 2026-11-03)

Element Call puts media in a LiveKit SFU, and the SFU admits nobody who cannot show a
JWT signed with its secret. On Synapse that JWT comes from a second service,
`lk-jwt-service`, because Synapse cannot be made to sign LiveKit tokens. It does not
have to be a second service any more: MSC4195 was accepted and merged, and its
endpoints are **homeserver** endpoints —
`POST /_matrix/client/v1/rtc/livekit/get_token` and a federation twin. Lattice can be
the thing that signs. Then the deployment is Lattice plus one LiveKit instance, and
the wiring that service needs from Synapse — MSC4502 application-service scopes,
MSC4512 request proxying, an MSC3861 OpenID token exchange, an admin-API hop to ask
"is this user in this room" — is not needed at all, because the access token in the
request header already says who is asking and room membership is a row in this
database.

What an operator passes is three flags:

```sh
bin/lattice -livekit-url wss://livekit.example.org:7880 \
            -livekit-key devkey -livekit-secret <64 random chars>
```

Three rather than two, because the SFU trusts a token only for the shared secret that
signed it: no configuration makes a URL and a key enough. Everything else is derived.
The URL announced to clients is exactly the one typed, never whatever the container
reports for itself — that is the whole of `lk-jwt-service` issue #161. With the three
unset the feature is off: `/rtc/transports` answers an empty list and
`/rtc/livekit/get_token` answers `M_UNRECOGNIZED`, like every other endpoint here that
is not implemented. `LATTICE_LIVEKIT_URL` and its siblings work in a container for
free, the way every other flag does.

### What is settled, and whose job it is

Verified 2026-11-03 against the proposals and LiveKit's `config-sample.yaml`. Statuses
from the MatrixRTC-in-2026 material dated 2026-10-19: MSC4140 merged, MSC4354 merged,
MSC4143 merged, MSC4195 merged, MSC4196 merged as an application.

| Piece | What it puts on the homeserver |
|---|---|
| MSC4143 MatrixRTC core | `m.rtc.slot` **state** events (`state_key` = `{application}#{slot}`, `status` `open`/`closed`, an `application` and optional `encryption` object) gate what may run; `m.rtc.member` **room** events say who is in it. A member counts as joined only while their member event is still sticky, an open slot exists, and their room membership is `join`. |
| MSC4143 discovery | `GET /_matrix/client/v1/rtc/transports` (unstable twin `org.matrix.msc4143`) is how a server announces its SFU now. The `org.matrix.msc4143.rtc_foci` key in `.well-known/matrix/client` is the older route, and Element Call ≥ 0.24.0 (2026-08-18) stopped reading it — do not add it. |
| MSC4354 sticky events | A PDU carries a **top-level** `sticky: {"duration_ms": …}`, which the client asks for through a `sticky_duration_ms` query parameter on `PUT /send/{type}/{txn}`. The server clamps the duration to 1 h, times it from `min(received_ts, origin_server_ts)`, delivers unexpired ones in a `sticky.events` sync section with `unsigned.sticky_duration_remaining_ms`, applies no history-visibility check to them, and **pushes its own unexpired sticky events to joined servers**. |
| MSC4195 LiveKit transport | The homeserver signs the JWT **and ensures the LiveKit room exists**, creating it when needed. Grants are prescribed: `sub` is the derived participant identity, `video.room` the derived room name, `roomCreate` **false**, `roomJoin` true, `canPublish` true for local users, `canSubscribe` true, `canUpdateOwnMetadata` false, `hidden` false — **plus `canPublishData` true, which the proposal does not write** (an absent field is LiveKit's zero value, false, and call E2EE carries its frame-key handshake over a reliable data channel; measured 2026-12-06 in [FINDINGS.md](FINDINGS.md)); `nbf` is now and `exp` is short, because self-hosted LiveKit cannot revoke a token yet. Users of other servers are served by relaying to that server's federation endpoint. |
| MSC4140 delayed events | The membership deadman switch: a client schedules a delayed `m.rtc.member` leave, and MSC4195 lets it delegate keeping that event alive to the homeserver, which then watches the SFU's participant webhooks rather than the client's connection. |
| MSC4196 the `m.call` application | The application type an ordinary client uses, and its default slot: `m.call`, slot `m.call#room`. |
| MSC4502 / MSC4512 | Application-service scopes and endpoint proxying: Synapse's way of letting the external service answer those endpoints. Named here so nobody integrates `lk-jwt-service` into Lattice by mistake — with the endpoints in this process, both are moot. |

Room names and participant identities are pseudonymised against the SFU, and both are
one hash:

```
livekit_room_name      = base64raw( SHA256( CanonicalJSON( [ room_id, slot_id ] ) ) )
livekit_participant_id = base64raw( SHA256( CanonicalJSON( [ sender, member.id ] ) ) )
```

`matrix.CanonicalJSON` exists already and `base64.RawStdEncoding` is the unpadded
form. Two rules to keep: never map two slots to one LiveKit room, and always map the
members of one slot to the same LiveKit room — that is what keeps the number of
connections proportional to the number of servers rather than of members.

Two things are pinned here because a review had them backwards, and backwards here means
an interop failure rather than a style difference. The client asks for a token with a
flat `member_id`, not with a `member` object carrying a `device_id`: that object shape
and the three-element identity hash around it belong to the legacy OpenID/`sfu/get`
flow the standalone service still supports. And issuance must not be gated on an open
slot or a live member event, because the MSC's own sequence has the client connect to
the SFU before it publishes the member event that records the connection — the check
belongs at the SFU's participant-joined webhook, with a short `exp` covering the gap.

### What the calling stack here runs today (measured on `genius`, 2026-12-05)

The operator's Synapse already has the whole thing, in podman on the same host as Lattice, so "what does
Lattice replace" has a measurable answer rather than a hypothetical:

| Container | Image | Role, and what Lattice would do instead |
|---|---|---|
| `livekit` | `livekit/livekit-server:latest` | the SFU, public as `https://livekit.vaulteq.com`. **Stays** — Lattice signs for it. |
| `synapse-livekit` | `element-hq/lk-jwt-service:latest` | signs JWTs on `127.0.0.1:6880`, published through Caddy as `https://jwt.matrix.enimatek.nl`. **This is the container Lattice replaces** — MSC4195 moved its job onto the homeserver, which is why this plan exists. |
| `livekit-redis` | `redis:7-alpine` | the SFU's own state. Stays; nothing in Matrix touches it. |
| `livekit-eturnal` | `processone/eturnal:latest` | a standalone TURN server, unrelated to MatrixRTC: LiveKit's embedded TURN is `enabled: false`, so this serves the legacy 1:1 `m.call` path MSC4531 deprecates. |

`livekit.yaml` (its secrets deliberately not copied here): `port: 7880`, `rtc.tcp_port: 7881`,
`rtc.port_range_start/end: 50000-60000`, `turn.enabled: false`, `redis.address: localhost:6379`,
`room.max_participants: 99`, **two key ids** under `keys:`, no `webhook.urls`, and no `room.auto_create`
key, so it sits at the default (create on demand). That `keys:` map is exactly what `-livekit-key` and
`-livekit-secret` must name: Lattice uses one of those two pairs and the SFU needs no change at all.
`lk-jwt-service` is configured the same way — `LIVEKIT_URL=https://livekit.vaulteq.com`, `LIVEKIT_KEY`,
`LIVEKIT_SECRET` — plus `LIVEKIT_FULL_ACCESS_HOMESERVERS=matrix.enimatek.nl`, and that last variable is the
thing this plan makes pointless: it exists because the service has to ask a homeserver, over an admin API,
whether a user is in a room, and room membership is a row in Lattice's own database.

**The client in this field speaks the legacy flow, not the merged MSCs.** Three independent signs, all from
the service's own log, last call 2026-11-29:

- participant identities read `@enimatek:matrix.enimatek.nl:DMLUGAXTSQ` — `mxid` **plus a device id**, the
  three-element legacy identity rather than MSC4195's `(sender, member_id)` pair;
- the service runs a `delayed_event_manager` with its own FSM (`Connected → Aborted`,
  `DelayedEventTimedOut`), so the deadman switch lives **inside the service** — which is what MSC4140/4195
  moved to the homeserver, and what L6 would take over;
- Caddy answers `jwt.matrix.enimatek.nl` with `Access-Control-Allow-Origin: "*"`. CORS matters only when a
  browser calls a token endpoint **cross-origin**, which is what the legacy `/sfu/get` flow does and a
  homeserver endpoint does not.

The LiveKit room name in those lines is 43 characters decoding to 32 bytes — the same shape as
`base64raw(SHA256(CanonicalJSON([room_id, slot_id])))`, so the derivation is not distinguishable from
MSC4195's by sight, and it does not need to be: a client learns the room name from the token rather than
computing it. What does need deciding before a cutover is the last bullet of L1.

### What is already in place

- `PUT /rooms/{roomId}/send/{eventType}/{txnId}` and `/state/{eventType}/{stateKey}`
  accept any event type, and `AppendEvent` builds the PDU itself, so `m.rtc.slot` and
  `m.rtc.member` already flow through this server today — as ordinary events.
- To-device messages are relayed, which is what `m.rtc.encryption_key` and the
  `m.per_member` media keys of MSC4143 ride on. Encrypted media needs nothing here.
- `github.com/golang-jwt/jwt/v5` is already a direct dependency: a LiveKit access
  token is an HS256 JWT, so signing one adds no dependency.
- MSC3861 `POST /user/{userId}/openid/request_token` and MSC3288
  `GET /_matrix/client/v3/voip/turnServer` are routed. The first means a separately
  deployed `lk-jwt-service` already gets most of what it needs from Lattice; it is the
  membership check that needs an application service, which is exactly the hop this
  plan removes.
- `power.DefaultState` is 50, so `m.rtc.slot` is already gated the way MSC4143 expects.

One thing is missing structurally: `EventDraft` is (room, type, state_key, sender,
content), so **there is no place for a top-level `sticky` object** and the current
event path cannot carry MSC4354 at all. That is the largest piece of work below.

### What is built (2026-12-05), and the one thing that was dropped on purpose

Branch `rtc-livekit`. L1, L2, L3, L4 and L5 are in, in that spirit if not in that order: stickiness
came first because the webhook's authorisation check reads it.

| Step | Where it lives |
|---|---|
| L1 | `internal/service/livekit.go` (derivations, grants, validation), `internal/api/rtc.go`, `/versions` flags in `capabilities.go`, `-livekit-url -livekit-key -livekit-secret` |
| L2 | `internal/persist/sticky.go` and the `sticky_expires_ts` column, `sticky_duration_ms` on `/send`, the `sticky.events` sync section, `pushStickyEventsToPeers` |
| L3 | `rtcSlotForCreation` in `internal/service/rooms.go` — a room is born with its `m.call#room` slot open, except a `public_chat` one |
| L4 | `internal/service/livekitfed.go`, plus `POST /_matrix/federation/v1/rtc/livekit/get_token` |
| L5 | `internal/service/livekitsfu.go` (three hand-rolled Twirp calls), `internal/service/livekitwebhook.go`, `StartLiveKitReconcile`, `persist.LiveKitRoom` |
| L7 | **built (2026-12-05, v0.2.39, amended by L11).** One call, one LiveKit room: a slot's id is canonicalised at every edge (`CanonicalRTCSlotID`), a token is signed for a slot the room opened — or never mentioned, see L11, and a LiveKit room recorded under the old spelling is forgotten at startup (`RepairLiveKitSlotNames`). Measured cause in FINDINGS — the clients in this field ask for `m.call#ROOM` while MSC4196 fixed the literal as `room`, and the LiveKit room name is a hash over (room, slot), so the two spellings made two rooms and neither side heard the other. |
| L8 | **built (2026-12-05, v0.2.40).** The membership gate reads the dialect the clients in this field write. A sticky `m.rtc.member` stays the primary claim; when nothing names the participant that way, the gate honours `org.matrix.msc3401.call.member` — the sender's room membership must be join, an explicit `membership: leave` ends it, the event's own `expires` is honoured from its `origin_server_ts`, and the SFU identity is matched both as MSC4195's hash and as the plain `membershipID` the standalone service issues. The reason was measured, not guessed: Lattice's own reconcile pass removed three participants, once a minute, with "no live m.rtc.member event in this slot names that participant" - which the operator experienced as reconnecting, connection lost, and a call that waits for media that never arrives. |
| L9 | **open, and not ours to close.** The legacy readings L8 needed are ledgered in [LEGACY.md](LEGACY.md) (rows L1 and L2) with their counts, exits and the upstream change each waits for, so chasing them is a question about a number rather than about judgement. |
| L10 | **open, and not ours to close.** The clients in this field still write `org.matrix.msc3401.call.member` and no `m.rtc.member`, so until matrix-js-sdk and the rust-sdk make that jump, a Lattice call runs on the legacy claim L8 just learned to read. Two things beside it are the operator's, not the server's: `webhook.urls` in `livekit.yaml` is still unset (enabling it restarts the SFU and drops live calls), and `/versions` tops out at `v1.11` where the peer answers `v1.17` - a client that gates on spec versions rather than feature flags reads this server as predating MatrixRTC. |
| L11 | **built (2026-12-06, v0.2.50).** A room that holds no `m.rtc.slot` event is a room where calling works. Measured: a direct message imported from Synapse answered every `get_token` with `403 slot m.call#room is not open` while both people were joined and dialling — MSC4196 has the *client* write that event into the `initial_state` of a `private_chat` `/createRoom`, so a room an older server wrote has none, and MSC4195 makes **room membership** the authorisation. Ledger row **L9** carries the counter (`SlotlessRoomUses`) and the exit. A closed slot is still refused, and so is anyone not joined. |
| L6 | **half built (2026-12-05).** MSC4140's delayed events are served — the routes, the `syd_` handles, the timer loop — so a client that schedules its membership can keep it alive here. What is not built is MSC4195's delegated leave, which hands that keeping to the server and the SFU's webhooks instead of the client's connection; the MSC calls it optional, and the client-side deadman switch works without it. |

**Two things the running server corrected afterwards**, on 2026-12-05, with v0.2.33: an SFU error code
must be compared as a value rather than as a substring of the sentence the code is wrapped in (the
"already gone" answer was never recognised, so the webhook reported failures for clean rooms while
every test passed), and MSC4354's parameter is read under **both** names, because the proposal is not
in a spec release and its clients send `org.matrix.msc4354.sticky_duration_ms` — honouring only the
stable name would have made every member event ordinary, and MSC4195 removes any participant no live
sticky member event names. FINDINGS.md, "Findings of 2026-12-05".

**Dropped, by the operator's instruction: legacy is not supported.** That is a decision with three
consequences, all of them visible to a client:

- no `/sfu/get`, no `/get_token` on a service URL, no MSC3861 OpenID exchange, no
  `org.matrix.msc4143.rtc_foci` key in `.well-known`. The measured field (above) is on that path, so
  **a takeover on this host needs the client upgraded** or calling stays where it is.
- no unstable twins. The routes are `GET /_matrix/client/v1/rtc/transports` and
  `POST /_matrix/client/v1/rtc/livekit/get_token` and nothing else, and `/versions` says so with
  `org.matrix.msc4143.stable` and `org.matrix.msc4195.stable`, which is precisely what the two MSCs
  prescribe for a server serving stable paths before the spec revision that carries them.
- the transport type is `m.livekit`, the specification's spelling. MSC4195's own list of
  implementation differences records that the reference implementations still send `livekit`; a
  client that filters on the shorter name will find no transport here. That is the known cost of
  "only the newest standard", stated rather than discovered.

What is *not* proven by any test in this repository is the thing M1 asks for: a browser, Element
Call, two accounts, a real SFU, and audio coming out. The stand-in SFU in `tests/compat/livekit_test.go`
records what Lattice asks for, which is the right level for decisions and the wrong level for media.

**Probed on the running SFU before any of it was trusted** (`livekit.vaulteq.com`, the operator's key
pair, one room created and read back), because the grant set for the token Lattice signs *for itself*
is not written in MSC4195 and both guesses about it were wrong: `roomAdmin` alone cannot create a
room, `roomCreate` alone cannot list or remove participants, `CreateRoom` is idempotent at the wire
level, and the "already gone" answer is `not_found` rather than the `participant_not_found` a guess
writes. The measurements and the code they changed are under "Measured against the running SFU" in
[FINDINGS.md](FINDINGS.md); the grant set is pinned by a test that reads the `Authorization` header
the stand-in SFU was handed. Nothing in `livekit.yaml` has to change for it: LiveKit reads what a
caller may do out of the token, so the pair under `keys:` needs no rights attached to it.

### Discovery: the three places a client may look (added 2026-12-06)

A client has to learn where the SFU is before it can ask for a token, and it may learn it in any of
three places. Lattice answered two of them, and an operator read the consequence in a room this
server hosted while this server minted tokens for the same SFU all day: *"Call is not supported. The
server is not configured to work with Element Call and no other call participant provides a usable
transport"* — `MISSING_MATRIX_RTC_TRANSPORT`.

| Where a client looks | What Lattice answers | Who reads it |
| --- | --- | --- |
| `GET /_matrix/client/versions` | `org.matrix.msc4143.stable`, `org.matrix.msc4195.stable` | matrix-js-sdk gates its transport fetch on the flag: without it the client never asks |
| `GET /_matrix/client/v1/rtc/transports` | `{"transports":[{"type":"m.livekit","url":"wss://…"}]}` | element-call's `TransportAutoDiscovery`: its first and preferred source |
| `GET /.well-known/matrix/client` | `org.matrix.msc4143.rtc_foci`, the same entry plus `server_name` | Element Web's `CallStore` fallback — and the only place a client that discovers a deployment through discovery looks |

The well-known entry carries `url` and `server_name`, never `livekit_service_url`: that field names a
standalone LiveKit JWT service, and here this server is the token issuer. It rides along in the copy
`/login` and `/register` hand back with a session, because it is the same document;
`TestTheCallTransportIsInBothPlacesAClientMayLook` pins that all three name one URL and that none of
them appears without an SFU.

**The same day, a second measurement: the wall was a name, not a door.** With all three places
answered, Element Web still reported the same sentence — while Smaltino called in the same room on the
same release, and our `/rtc/transports` answered 200 with the correct body throughout. From the
client's own source: element-call's LiveKit backend asks today for `transportTypes: ["m.livekit",
"livekit"]`, and `discoverLocalTransport()` throws `MISSING_MATRIX_RTC_TRANSPORT` when nothing in the
answer is in that list and no fallback was configured. A build from before MSC4195's rename asks for
`["livekit"]` alone. So the answer had to name one SFU twice, which is what `Service.RTCFoci` now
generates for both `/rtc/transports` and the well-known, oldest spelling second, and the transport and
token endpoints gained twins at their old unstable paths
(`unstable/org.matrix.msc4143/rtc/transports` answering `rtc_transports`, and
`unstable/{org.matrix.msc4195,io.element.msc4195}/rtc/livekit/get_token`). Ledger row
[L7](LEGACY.md#l7--one-sfu-under-both-transport-names-and-at-its-old-paths); no `livekit_service_url`
and no `/sfu/get` in any of it.

One 404 from that session is **not** ours to chase: Element Web also asks
`unstable/io.element.msc4195/rtc/livekit/delegate_delayed_leave`. Measured on the operator's own
Synapse, that path answers 404 there as well — the same Web build calls that deployment happily — so
the absence is tolerated, and MSC4195's delayed-leave delegation stays the L6 item it was.

What the clients in this field actually speak, read out of our own room state rather than guessed:

```
Element X, @tim:lattice.cybertim.net   foci_preferred: [{type: "livekit", url: "wss://livekit.vaulteq.com"}]
Element Web, @enimatek:matrix.enimatek.nl  foci_preferred: [{type: "livekit",
        livekit_alias: "!OaAibg6z…:lattice.cybertim.net", livekit_service_url: "https://jwt.matrix.enimatek.nl"}]
```

That is why an X-placed call worked and a Web-placed one did not: the newer client *carries* a
transport another client can use, while the older one publishes the form its own well-known taught
it. A Lattice-hosted room therefore has to publish a transport a Web client can read, and a Web build
that requires `livekit_service_url` needs an upgrade rather than a JWT service — see
[LEGACY.md](LEGACY.md).

### The steps (numbered L1.. so they do not collide with the release plan above)

Work them in the order **L1, L2, L3, L5, L4, L6**: everything up to and including L5
has to be reliable with one server and one SFU before cross-server token relays and
delegated leave add a second failure domain to every one of them.

#### L1. Announce the SFU and sign tokens for local users

- [x] `internal/service/livekit.go`: the two derivations above, and `JoinToken`
      building the MSC4195 grant set. Pin the derivations against vectors from outside
      this repo, and they already line up: with `matrix.CanonicalJSON` and
      `base64.RawStdEncoding`, verified 2026-11-03,
      `["!roomid:example.com","slot1234"]` hashes to
      `O8437W3+jmzMVjoIP3tNwbm+XxHQk2iKpOA7aqw3qSc` (MSC4195's own example) and
      `["@alice:example.com","memberABC"]` to
      `M3VnsLXrkbxIDINXO64u8PZzFyD9ZYFiQULR2dshWYs` (the one the Rust service tests).
      A silent change to a room name puts the participants of one call in different
      LiveKit rooms, and the bug looks like a media failure.
- [ ] Take the request and response shapes from the current MSC and the current
      clients, not from an older snapshot: `room_id`, `slot_id`, `url`, `member_id`
      and an optional `server_name`, all at the top level — the flat `member_id` is
      what the JS SDK's `LivekitGetTokenRequest` and the reference service's request
      structs use. A `member` object carrying `device_id` belongs to the legacy
      OpenID/`sfu/get` flow, which is also why that service still carries a legacy
      identity built from `(mxid, device_id, member_id)` rather than the current
      `(mxid, member_id)` pair. Copying the legacy shape by mistake means a client
      sends one thing and the server hashes another.
- [ ] Validate the three flags at startup rather than at the first call: the URL must
      parse, a `ws://` URL is allowed but warned about, and an empty key with a set
      secret (or the other way round) is a start-up failure rather than a call that
      fails an hour later. The startup line that reports settings taken from the
      environment prints flag names — `livekit-secret` appears there, its value never
      does — and that is the rule to keep.
- [x] Routes: `GET /_matrix/client/v1/rtc/transports` (plus the
      `unstable/org.matrix.msc4143/rtc/transports` twin) answering
      `{"transports":[{"type":"m.livekit","url":…}]}`, empty when unconfigured; and
      `POST /_matrix/client/v1/rtc/livekit/get_token` plus the
      `unstable/io.element.msc4195/rtc/livekit/get_token` twin that current clients
      call. Rate limit both like the other expensive writes.
- [ ] The rejections exactly as the MSC has them, and no more: requester not joined
      → 403 `M_FORBIDDEN`; `server_name` naming another server → 403 until L4 exists;
      `url` that is not the configured SFU → 400 `M_INVALID_PARAM`. Compare the URL
      after normalising scheme and host, not byte for byte. Do not invent further
      gates at issuance time: MSC4195's own sequence has the client get the token and
      **connect to the SFU before it publishes its `m.rtc.member` event**, so an
      issuance that demanded an open slot or a live member event rejects the join it
      is supposed to authorise. Slot and member validity are enforced where the MSC
      puts them — at the SFU's participant-joined webhook, in L5 — with the short
      `exp` bounding the window in between.
- [x] Identity comes from the access token. The `member_id` in the body says which of
      the requester's own memberships to derive the participant identity for; the
      sender half of that derivation is the authenticated user, never anything in the
      request. Same rule on the federation endpoint, where `user_id` must match the
      origin server's name. A test that one user cannot obtain a token for another
      user's `member_id` is the one that keeps this true.
- [x] `/versions`: advertise `org.matrix.msc4143` and `org.matrix.msc4195` in
      `unstable_features`, and only while configured. `org.matrix.msc4354` waits for
      L2 — advertising stickiness the server cannot yet deliver invites clients to use
      a path that silently drops their member events.
- [ ] `deploy/livekit/`: a compose file and a `livekit.yaml` whose `keys:` match the
      flags, `room.auto_create: true` for now, and the port list below. Flags without
      a runnable SFU are not easy, so this belongs in the step and not in a footnote.
- [x] `tests/compat/livekit_test.go`: the transports body with and without
      configuration; a table over the get_token accept/reject matrix; the issued JWT
      parsed back and its grants asserted field by field; and the impersonation case
      above.
- [ ] Done when Element Call in a browser completes a two-user local call against
      Lattice and a real LiveKit — and, in this deployment, when it does so with `synapse-livekit` **not
      running**. Settle that first, and settle it from a log line rather than from a spec: the evidence above
      says the client here speaks the legacy flow, whose token endpoint is `POST {livekit_service_url}/sfu/get`
      with an MSC3861 OpenID token on the service — not a homeserver endpoint. Keeping these calls working
      then takes one of two things: upgrade the client to one that reads `GET /rtc/transports` and posts to
      `/rtc/livekit/get_token`, or serve the legacy `/sfu/get` next to it and point `rtc_foci` in
      `.well-known` at Lattice. A takeover that silently breaks calling is worse than one legacy endpoint.

#### L2. Sticky events (MSC4354) — what makes a call reliable

Skipping this looks harmless and then shows up as a call that looks empty to whoever
joins late: `m.rtc.member` reaches them only through the timeline window, and MSC4143
tells clients not to connect to the transports of a member whose stickiness they cannot
compute.

- [x] `EventDraft.Sticky` carrying `duration_ms`, written into the PDU as `sticky`
      (unstable `msc4354_sticky` while that is what clients send). The hash covers it
      without a change: `hashWithout(event, "unsigned", "signatures", "hashes")`.
- [x] `sticky_duration_ms` on the send endpoint (unstable
      `org.matrix.msc4354.sticky_duration_ms`), strictly positive, clamped to
      3 600 000; store the expiry next to the event, computed from
      `min(received_ts, origin_server_ts)` so a forged future origin timestamp cannot
      extend a membership. The expiry is a column and expiry is a query — not a map of
      Go timers — because the set of live memberships has to be reconstructable after a
      restart, a database restore, and a sync resuming from an old token, and a timer
      list is none of those things.
- [ ] Sticky lifetime is its own thing, not the timeline's: an event can be current in
      the sticky set while outside the synced timeline window, and expired from the
      sticky set while staying in history. Retention or pruning of the timeline must
      not be what decides whether a membership is live. And no dedupe by sender: the
      clients key memberships on `(sender, type, content.sticky_key)`, keeping the last
      to expire, so several devices of one user are several memberships and collapsing
      them by user ID empties a call when someone's second device joins.
- [x] A `sticky.events` section per joined room in the sync response: deduplicated
      against the timeline, the RoomFilter's timeline filter applied **before** that
      dedupe, ignored users omitted, history visibility not applied, capped (100 is the
      suggested limit), each entry carrying
      `unsigned.sticky_duration_remaining_ms`.
- [ ] Federation: push this server's own unexpired sticky events to joined servers,
      including when a new server joins, and re-evaluate soft-failed unexpired sticky
      events when the authorising state changes. A per-sender cap (60 suggested), the
      oldest expired first, so one client cannot fill the send queue.
- [ ] Tests: expiry arithmetic and clamping as a unit table; a compat case that sends
      a member event, syncs with `timeline: {limit: 1}` and finds the event in
      `sticky.events`; cases for the dedupe and for an ignored sender; and one that
      restarts the server between the send and the sync, which is the case an
      in-memory design fails.
- [ ] Four landings rather than one commit: representation and persistence, then
      expiry and sync, then federation, then filtering and redaction with the compat
      cases. The PDU stays the source of truth throughout — an index for expiry, never
      a second copy of the event.

#### L3. Slots, and letting an ordinary member start a call

- [ ] Decide and record whether Lattice seeds an open `m.call#room` slot at room
      creation. `state_default` 50 means a member with power 0 cannot send `m.rtc.slot`
      today, and MSC4143 both keeps slots moderator-gated and recommends creating slot
      events at room creation where possible. Find out what Element Call sends in a
      room where the caller is a plain member before choosing.
- [ ] Nothing to do for room upgrades, and worth knowing before going hunting:
      `UpgradeRoom` (`internal/service/directory.go`) copies every state event except
      `m.room.create`, `m.room.member` and `m.room.tombstone`, so an open slot already
      survives an upgrade as MSC4143 recommends. A compat case that upgrades a room
      mid-call and reads the slot back in the new room would pin it.
- [ ] Check redaction of a sticky member event against what MSC4354 says: redaction
      strips `sticky_key`, so moderation by redaction works only for clients that
      remembered the event ID. A compat case, not a comment.

#### L4. Federation: tokens for users on other servers

- [x] `POST /_matrix/federation/v1/rtc/livekit/get_token` (plus the unstable twin),
      behind the existing X-Matrix middleware: reject when `user_id` is not of the
      origin server, when this server is not in the room, or when that user is not
      joined; 400 when `url` is not one of ours. Relay a peer's 403 and 400 to the
      client, and turn anything else into 502 `M_UNKNOWN`.
- [x] The client half: when `server_name` names someone else, sign the federation
      request, drop `server_name`, add `user_id`.
- [ ] Publishing from remote users: MSC4195 recommends allowing it, and the upstream
      service allows it by default. Allow, and name the flag here if it is ever
      narrowed.
- [ ] Worth understanding before writing it: this server's authorization can only ever
      cover this server's users and this server's SFU. A token for a foreign SFU comes
      back signed by the *other* homeserver, and that server decided the grants — the
      MSC says to accept external SFUs "with care" for exactly this reason. So there is
      no cross-server grant model to design here; there is a trust decision about which
      servers' signatures an SFU accepts, and `-livekit-url` naming one SFU keeps that
      decision small.
- [ ] Tests: a two-server case in `tests/federation`, including a banned user whose
      relayed request is refused, and a peer that answers malformed JSON or times out
      (502 `M_UNKNOWN`, nothing leaked). What goes back to a client is the peer's 403
      or 400 and nothing else: no signing material, no internal SFU address.

#### L5. Room creation, and getting rid of participants

- [x] Create the LiveKit room before answering get_token — MSC4195 requires it to exist
      — then set `room.auto_create: false` in the example config. With auto-create on,
      any holder of any token can create rooms on the SFU, which is also why
      `roomCreate` must stay false in the grants. Make the creation idempotent: two
      users asking at once both find no room, and one of them will get an
      already-exists error back. That case continues after checking the room is the one
      expected; every other creation error is a failure, not evidence of a race.
- [x] Remove the participant from the LiveKit room when a user leaves or is banned,
      with `revoke_token_ts` set to now. Removing a participant is not revoking their
      token: self-hosted LiveKit cannot revoke yet, so a removed participant can walk
      back in on the same unexpired JWT. That is why the enforcement point is the
      SFU's participant-joined webhook — re-check room membership on every join and
      remove again — and why `exp` stays short.
- [ ] Verify the webhook the way LiveKit signs it, not with a compare of a shared
      secret: the POST carries `Authorization: Bearer <JWT>` minted by the SFU from an
      API key, so it is parsed with the configured secret and the key checked against
      `-livekit-key` — which is exactly what the reference service's webhook receiver
      does. Handlers then have to be idempotent and safe against duplicate and
      out-of-order deliveries, and off the request-serving goroutines.
- [x] Reconcile rather than trust: webhooks are not a durable log, so one missed
      delivery must not leave someone connected for the rest of the hour. Periodically
      list the SFU's participants and compare them against MatrixRTC state, removing
      participants whose Matrix membership or open slot no longer holds and reporting
      LiveKit rooms nobody is in. This belongs on the existing maintenance loop
      (`StartMaintenance`), not in the request path, and it is what makes a Lattice or
      LiveKit restart recover on its own.
- [ ] Tests for exactly the parts that are easy to get wrong: a participant removed
      after a leave who then reconnects with the same unexpired JWT is removed again
      (the interesting half — that `RemoveParticipant` works is the easy half); a
      webhook POST signed with the wrong key is refused; two simultaneous token
      requests for one room end with one room and two tokens; a call survives a restart
      of Lattice and a restart of the SFU.
- [ ] Decide the dependency here rather than by accident, and the answer is no: the
      official `github.com/livekit/server-sdk-go/v2` exists, and its `go.mod` requires
      moby/buildkit, containerd, pion/webrtc, cel-go, psrpc, grpc, protobuf, zap and a
      cgo `opus` binding — a few hundred modules for the two RoomService calls this step
      needs (`CreateRoom`, `RemoveParticipant`), and a C toolchain in the graph while
      the release image builds `CGO_ENABLED=0`. Hand-roll those two Twirp calls on the
      HTTP client and JWT signing already in the tree; the SDK becomes interesting only
      if the participant listing and webhook handling above start costing more than the
      dependency would.

#### M1. A local call that survives its own edges — the gate before federation

Acceptance for L1+L2+L3+L5, all of it on one server with one SFU:

- [ ] Two accounts join, publish audio and video, and see each other.
- [ ] A third account joining late sees the two already in the call — the case sticky
      events exist for.
- [ ] Leaving removes the participant; rejoining works; a ban removes the participant
      and a ban mid-call removes them while connected.
- [ ] Closing the slot ends the call for new joiners — enforced where the decision is
      made, in the participant-joined check, with the slot's open state as part of what
      that check requires — while issuance itself keeps behaving as L1 defines it.
- [ ] Restarting Lattice loses no live membership, because the expiry is in the row.
- [ ] Restarting LiveKit leaves Matrix state alone, and the reconciliation loop clears
      whatever the SFU lost.
- [ ] Killing the webhook delivery (point `webhook.urls` at a black hole) still ends
      the membership within the reconcile period rather than never.

#### L6. Delayed events, and delegating the deadman switch

- [x] MSC4140's futures, as their own service file (`internal/service/delayed.go`,
      `internal/api/delayed.go`, `internal/persist/delayed.go`), built 2026-12-05:
      schedule a delayed event, restart it, send it early, cancel it, list what is owed.
      Served at the unstable paths the clients in this field use, plus
      `org.matrix.msc4140.delay` on `/send` and `/state`, because that is the shape Element X
      sends and the shape `synapse-livekit` fails.

      What it holds, and why each piece is there:
      - the answer to a scheduled event is `{"delay_id": "syd_..."}` and never an `event_id` —
        there is no event yet, and a client that got an id would look for a message that was not
        written;
      - the row is validated when it is scheduled *and* when it is sent, both times by the room's
        own rules, so a scheduled event is this sender's event and not a privileged one;
      - a handle belongs to the device that was given it (`user_id AND device_id` on every read,
        cancel and restart), which is what makes addressing by id alone safe;
      - a retried PUT with the same transaction id returns the same handle, so a client that lost
        the answer cannot end up with a second event it cannot cancel;
      - a delivery the room refuses permanently (`M_FORBIDDEN`, `M_NOT_FOUND`, `M_INVALID_PARAM`) is
        said once and kept as `status: failed` with the reason readable; anything else retries up to
        five times a minute apart;
      - a row left in `sending` by a process that died mid-delivery is reclaimed at startup, where
        nothing of ours can still be in flight.

      The loop is `-delayed-events-period` (2 s), which is one indexed query when nothing is due.
      Verified with `tests/compat/delayed_test.go` (five tests, seen red against both a flush that
      sends nothing and a `/send` that ignores the delay), plus `go vet`, `gofmt -s` and
      `golangci-lint` (0 issues) on 491 tests.

      **Measured reason this was the next step rather than an option (5-12):** Element X sends
      `?org.matrix.msc4140.delay=3600000` on its `m.call.member` (the peer's log for the LatteTest
      join), and the service Lattice replaces is failing that same mechanism right now —
      `POST /_matrix/client/unstable/org.matrix.msc4140/delayed_events/syd_*/restart` answers 401
      from the operator's host every ~50 s because its user token expired. A call started from an
      account on Lattice with that client needs these routes to exist, so "the client-side deadman
      switch works without it" holds only for clients that do not schedule.

      **Still to be seen in the field:** the same request against Lattice, from the operator's
      Element X. `org.matrix.msc4140` is advertised in `/versions`, so a client that asks before it
      uses the feature will find it.
- [ ] `POST /_matrix/client/v1/rtc/livekit/delegate_delayed_leave`, matching
      `delay_id` to an event this same user scheduled in this same room, one
      delegation per (room, slot, member, MXID), a later `delay_id` invalidating the
      earlier one.
- [ ] The same webhook handler L5 verifies and dispatches, extended to keep restarting
      the delegated event while the participant is connected and to send the leave when
      they are gone. Webhooks carry no delivery guarantee, so the reconciliation loop
      polls the SFU as well as listening to it.

### TURN, ports, and what the operator still runs

The answer to "do we have to integrate a TURN system as well" is no, and it is worth
writing down why not. LiveKit ships a TURN server and gives clients the credentials
itself, so Matrix is nowhere in that path:

- `turn: {enabled: true, domain: turn.example.org, udp_port: 3478, tls_port: 5349,
  cert_file/key_file or external_tls, relay_range_start/end,
  per_user_relay_allocation_limit, ttl_seconds: 300}` — embedded, and authenticated
  against the SFU's own signalling connection rather than against Matrix.
- A separate coturn instead: `rtc.turn_servers: [{host, port, protocol: tls, secret,
  ttl}]` on the LiveKit side, `use-auth-secret` plus `static-auth-secret` on the
  coturn side. LiveKit mints the time-limited credentials and hands them out; its
  sample config documents `secret_file`, a `ttl` defaulting to 4 h and capped at 24.
- Ports for the firewall: 7880 signalling (behind TLS), 7881 ICE/TCP, 50000-60000 UDP
  or a `udp_port: 7882-7892` mux, 3478/5349 for TURN. The URL `-livekit-url` announces
  is the TLS-wrapped 7880, not a media port.
- Lattice's `GET /_matrix/client/v3/voip/turnServer` — already routed, currently
  answering empty credentials — belongs to legacy 1:1 `m.call.invite` VoIP, which
  MSC4531 deprecates. Filling it from `-turn-*` flags is a separate optional item for
  whoever still runs those calls; it is not part of MatrixRTC and should not be
  presented as if it were.

"Provide the LiveKit instance and it all works out of the box" is honest once L1..L3
are done, with three things left on the operator's side: `keys:` matching
`-livekit-key` and `-livekit-secret`, `room.auto_create: false` from L5 on, and
`webhook.urls` from L6 on.

### Open, and needing a real deployment

- Token lifetime. The MSC wants a short `exp` because self-hosted LiveKit cannot
  revoke, while a call longer than the token needs a re-issue. Start at the hour the
  MSC's own example uses, then measure what Element Call actually asks for.
- Whether Element Call opens the slot as a plain room member (L3), and whether any
  client still reads `rtc_foci` from `.well-known` in practice: the guides disagree
  with each other, and an operator following either one gets a different answer.
  Measured here, `matrix.enimatek.nl` still publishes `rtc_foci` and its calls still
  work, so **this** field is on the old route (section above) — and it is the client's
  version that decides whether Lattice may drop it or has to answer it.
- Which unstable prefixes current clients really send — `io.element.msc4195` for the
  token endpoints, `msc4354_*` for the sticky fields, `org.matrix.msc4143` for
  transports. Serve the stable path plus the twin that the client in the field calls,
  and record here when a twin is dropped.
- `make endpoints` counts "Extra routes" for anything missing from the v1.19 index, so
  these endpoints will move that number without anything being wrong. Regenerate the
  index when a spec release includes MatrixRTC.
- Multi-SFU: `transports` is an array and MSC4195 is designed around several SFUs per
  server and per room. One URL per server first; a repeatable `-livekit-url` is a
  decision for later, not a gap in these steps.
- Failure behaviour to define per step, since Matrix and LiveKit have separate state
  and separate failure domains: LiveKit down means token issuance fails and the
  homeserver keeps working; a Lattice restart recovers stickiness from the database;
  a lost webhook is healed by reconciliation; a federation peer being unreachable
  fails remote tokens and never blocks a local call. Nothing in this feature may make
  the homeserver itself unavailable when the SFU is.
- No metrics: Lattice has no metrics subsystem, and inventing one inside a feature
  step is a decision in disguise. Failures here surface as log lines naming the room,
  the slot and the pseudonymised participant — never a JWT, a secret, or a raw
  participant identity that a log could be correlated back to. If counters are ever
  wanted, they are their own step.
- Ringing and invitations for MatrixRTC sessions (MSC4075) are not merged and are not
  part of these steps.
