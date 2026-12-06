# TODO — the open work

One line per item, in the domain order of [PLAN.md](PLAN.md). A line states the want and
**what will prove it**; anything longer belongs in the plan or in
[FINDINGS.md](FINDINGS.md). History lives in [ARCHIVE-2026-12.md](ARCHIVE-2026-12.md).

**Switching a live Synapse over** is a runbook, not a queue: [SWITCHOVER.md](SWITCHOVER.md) is the
measured plan for replacing the Synapse on `vaulteq.com` (and its JWT service) with a second Lattice
instance answering `matrix.enimatek.nl` — 6 local accounts (`enimatek`, `weena`, `max`, `sophie`,
`pico`, `tokbot`), 36 rooms, 260 current state events, 59 devices, 264 MB of SQLite, 4.5 GB of media
that does not come, no `password_config` so the imported hashes carry an empty pepper, no
appservices so no bridges lost. Its section 6 is the list of decisions for the operator — `@tokbot`
in or out, `-sessions` yes or no, how long Synapse stays present, what happens to the media, which
release tag goes in — and none of those are code.

## State of things (measured 2026-12-06)

| | |
| --- | --- |
| Live | **`Lattice/0.2.50` on both instances**, `NRestarts=0`. **v0.2.51** (`5c687b9`) is cut next and carries the push fixes: `tweaks` as the object a gateway accepts, and no more deleting a pusher over a 400 about our own body |
| `main` | nothing unreleased |
| `matrix.enimatek.nl` | **switched over** (2026-12-06, from 15:24 UTC): the name answers from `lattice-enimatek` behind podman NAT on `127.0.0.1:8010`, Synapse is stopped but present and still answers its admin port 8101. Five accounts imported with `-sessions`, so nobody logged in again: 22 devices, 56 keys, 1 501 account-data rows, 1 key backup, 27 pushers, 26 sessions, 173 rooms / 278 memberships; `-verify` 70 questions, 0 not ok. `@tokbot` stayed behind on purpose. Runbook and the repairs it needed: [SWITCHOVER.md](SWITCHOVER.md) §12–13 |
| Own tests | **506**, 2 skipped on purpose (the MSC3023 expectations) |
| Complement | pinned `e3fcff1`; at `b5c5dda` (run 47623677684): **client API 89/15/2 of 106**, **federation 77/14 of 91**; block lists 15 + 14, **nothing red outside them** |
| Known flake | `tests/federation/keys_test.go` device-list family — lost twice in CI on docs-only commits, green on rerun; caused by **FE-1** below, not by the test |

## House rules that survive a rewrite

1. A fix is done when an assertion was **seen red before the change and green after it**;
   the reason goes above the assertion, never a loosened expectation.
2. Fixes go to `main` and ship together in one release; individual fixes are not tagged.
3. Complement is not a push gate (cost). Run it by hand before a release; a run with zero
   results is a failure, not a pass.
4. A route's existence is proven by an unsigned request: 401 `M_UNAUTHORIZED` means the
   route is registered, 404 `M_UNRECOGNIZED` means it is not.
5. A parameter's name is part of the contract — `since` vs `v`, `omit_members` vs
   `partial_state`, `m.call#ROOM` vs `m.call#room` each cost a bug this month.

---

## Identity and devices

* [ ] **ID-1 — Verify a device key's own signature on `/keys/upload`.** Today the shape is
      checked, not the signature: an account can publish keys it did not sign. *Proof:* a
      compat test uploads a mis-signed object and expects `M_INVALID_PARAM`, and the
      cross-signing tests still pass for correctly signed keys.
* [ ] **ID-2 — Verify the key server's signature over a peer's `keys/query` answer.** What
      is checked today is self-signature only, so a peer's word about its users' devices is
      taken on trust. *Proof:* a federation test signs the answer with a wrong key and
      expects the result refused.
* [ ] **ID-3 — Answer a key query about *this* server's own name from the local keyring.**
      Asked by a peer that includes our own name in a `notary` list. *Proof:* a federation
      test queries our own server name and gets our own signed answer.
* [ ] **ID-4 — MSC4508 scope memory:** a room that re-enters a list's range owes the client
      its current list state, not a stale one. *Proof:* existing sliding-sync list tests
      extended with a leave-and-return.
* [ ] **ID-5 — MSC3391 `DELETE` on account data**, and `m.fully_marked` where it is still
      missing. *Proof:* compat tests per endpoint.

## Rooms and state

* [ ] **RM-1 — Room-version upgrade that carries the state across** (the reference
      implementation passes the state; we do not) and `TestPushRuleRoomUpgrade` — a push
      rule naming a room by alias should follow it through an upgrade (MSC2313).
      *Proof:* both Complement names plus an own test that reads state after the upgrade.
* [ ] **RM-2 — Decide what an upgraded room may do afterwards:** nothing on the path that
      accepts an event reads a tombstone today.
* [ ] **RM-3 — Restricted joins: verify the authorising server's signature** rather than
      trusting the claim in `m.room.member`. *Proof:* a federation test that forges the
      authorising event.
* [ ] **RM-4 — `TestRoomForget`, `TestRoomDeleteAlias`** — the two room-lifecycle names
      still red in the block list.

## Reading a room, and the past

* [ ] **RD-1 — Honour `m.ignored_user_list` where history is read:** `/messages`,
      `/context`, `/search`, `/relations` and the sliding-sync window. The expectations are
      already written and skipped in `tests/compat/ignored_reads_test.go`, every assertion
      seen red. *Proof:* un-skip them green; MSC3023 also requires state events of an
      ignored user to still be sent.
* [ ] **RD-2 — MSC2675 as-of reads are not applied to `/threads`, `/members?at=` or
      `/state/{eventId}`.** *Proof:* the existing as-of tests, extended to those three.
* [ ] **RD-3 — `TestJumpToDateEndpoint`:** `timestamp_to_event` should walk the graph, not
      stream positions. *Proof:* that Complement name green.
* [ ] **RD-4 — A real search index** — full text with stemming, and a rank that is not a
      word count. *Proof:* `TestSearchPagination` and a stemming case.
* [ ] **RD-5 — As-of state costs one lookup per key**; the complete answer is resolution
      over the event's ancestry, or per-event snapshots.
* [ ] **RD-6 — Lazy loading is recomputed per response** instead of remembered per device.

## Sync

* [ ] **SY-1 — `TestSync`:** the remaining deviations are presence (which this server does
      not have) and state events appearing where the filter says they should not.
      *Proof:* that name green in a hand-run.
* [ ] **SY-2 — `TestSyncTimelineGap`.**
* [ ] **SY-3 — `state_after` on `/sync`**, and the top-level `presence` /
      `org.matrix.msc3814.e2ee` sections filled or removed rather than left empty.
* [ ] **SY-4 — Sliding sync as a stock-0.19 client reads it:** `invite_state` where MSC4186
      writes `stripped_state`, plus MSC4531/4548/4551's remaining rules (initial receipts
      and list state when an extension first turns on). Tracked as ledger row L6.

## Receipts, reads and notifications

* [ ] **PU-1 - Push notifications arrive after the switch.** Proof: `@enimatek` and `@weena` each get
      one on a DM. Two defects stood in the way and both are fixed on main (`5c687b9`): the notify body
      sent `tweaks` as the push-rule action list, which the real gateway answers with
      `400 tweaks is of invalid type` (measured against `https://matrix.org/_matrix/push/v1/notify`), and
      a 400 was read as "this pushkey is dead", so attempts deleted the registrations they depended on.
      Their pushers are therefore gone from this server and must be brought back:
      `lattice import-synapse … -only push -force`, or let the app register again. Then read the
      gateway's answer in the log — every path that forgets a pusher now names itself.

* [ ] **NT-1 — `TestThreadedReceipts`** — the one threaded-receipt name Complement holds
      red; the MSC4102 in-sync name is green.
* [ ] **NT-2 — MSC4306/4308 thread subscriptions**, with the `postcontent` push-rule kind.
      *Proof:* `TestBumpTags` and `TestThreadParticipationPushRule` green.
* [ ] **NT-3 — A rule without conditions always matches** and this server disagrees; a
      push-rule unit test pins the specification's wording.
* [ ] **NT-4 — The rest of what v1.17 says the default rules are** (split from the v1.11
      work already done).

## Federation

* [ ] **FE-1 — Stop forgetting a refused device-list announcement**: keep a pending set per
      destination, mark `(destination, user)` dirty when the ephemeral part is refused, and
      re-send it on the next successful transaction. *Proof:* `tests/federation/keys_test.go`
      stops flickering over twenty runs, and a new test refuses one EDU, heals the peer, and
      sees the announcement arrive without another change.
* [ ] **FE-2 — Ask for partial state when joining** (`omit_members`, MSC3706). Answering it
      is green since this week; joining a large room still pulls every member.
      *Proof:* a two-server test with a hundred members where the answer's `members_omitted`
      is true and the joiner's state still resolves.
* [ ] **FE-3 — A join has no budget of its own**: a key document is fetched under ten
      seconds and a slow server can hold the whole handshake.
* [ ] **FE-4 — Do not ask a peer for state a join already handed over.**
* [ ] **FE-5 — Rejected-event bookkeeping** (`/missing_events` and the rejected-event
      routes) — four Complement cases.
* [ ] **FE-6 — Federation `POST /v1/publicRooms` at v1** (both public-room routes were
      registered at `/v3`).
* [ ] **FE-7 — Outbound address policy**: what a name may resolve to before this server
      dials it (the SSRF question, asked of ourselves).
* [ ] **FE-8 — Wire `OutboxRepo.Prune` to maintenance** — the queue keeps what a peer never
      received, forever.
* [ ] **FE-9 — Publish local room-directory entries outward** (`/query/directory` answers;
      the publishing side is thin).
* [ ] **FE-10 — Audit the outbound surface the way the invite was audited**: every path that
      hands a stored event to a peer goes through `transportPDU`; the audit should be a
      table in FINDINGS, not a memory.
* [ ] **FE-11 — Knocking exercised** by a real client across a server boundary, not only by
      our own two-server cluster.

## Calls (MatrixRTC)

* [ ] **RT-13 - Calls are unstable: "livekit InternalError", both sides on "waiting for media" after a
      while.** Measured 2026-12-06, and the findings point away from Lattice: zero removals by us in the
      log, the standalone JWT service is no longer running (so it stopped fighting us for the same SFU
      room), and every participant connects `udp` directly — a phone on Wi-Fi or a NAT that breaks later
      has no relay (RT-10). Also `webhook.urls` is still unset, so a token is never revoked early and a
      stale participant can hold a seat. Proof wanted: LiveKit's own SFU log lines during a failing call,
      plus the same call with TURN enabled.

* [ ] **RT-1 — Read MSC4354 stickiness on `/state` too** (Synapse reads it there; Element
      writes `m.call.member` on `/state`). *Proof:* a compat test that sets stickiness via
      `/state` and expects the participant to survive past the token's lifetime.
* [ ] **RT-2 — Ledger row L1**: `org.matrix.msc3401.call.member` is still the dialect the
      clients here write. The operator is chasing the SDKs; the row and its counter stay
      until a real period of calls shows it unused.
* [ ] **RT-3 — MSC4195 `delegate_delayed_leave`**, so keeping a call alive is the server's job rather
      than the client's timer. Measured 2026-12-06: Element Web knocks on
      `unstable/io.element.msc4195/rtc/livekit/delegate_delayed_leave` and gets 404 here *and* from the
      operator's Synapse, and calls work on that Synapse — so the absence is tolerated and this is not
      the field failure. It stays wanted: it is what makes a call survive a closed tab.
* [ ] **RT-4 — The M1 gate**: two accounts, two browsers, a real call, measured — the
      session-long soak (30 minutes) has never been done since the reconcile fix.

* [ ] **RT-12 — Give the rooms that have none their open slot.** MSC4196 names the server-side
      alternative to the client writing `m.rtc.slot` at `/createRoom`: write it once into the rooms that
      predate it, so an absent slot event can mean "not enabled" again and ledger row L9 can be dropped.
      *Proof:* a room imported without one holds an open `m.call#room` afterwards, `SlotlessRoomUses`
      stops growing, and calls in it keep working.
* [ ] **RT-11 — Restart pi-courier on the box that runs it** (it is not on vaulteq.com: no unit, no
      container, nothing in `~/iac`). It synced as @pico with a Synapse position and met the refusal
      v0.2.47 removed; a client that exits on that error stays exited until somebody starts it again.
      *Proof:* a message sent to it is answered, and `podman logs lattice-enimatek` shows no further
      `a batch token from another server arrived` line naming that device.

* [x] **RT-5 — What the operator's Element Web speaks, answered by measurement.** Publishing the
      well-known `rtc_foci` did not fix it, and the reason was not the door but the **name**: their
      build asks for a transport of type `livekit` and our answer said only `m.livekit`, which
      element-call turns into `MISSING_MATRIX_RTC_TRANSPORT` while `/rtc/transports` answers 200.
      One SFU is now announced under both spellings and served at MSC4195's old unstable paths
      (ledger row L7, release v0.2.45). Smaltino, asking `m.livekit`, never noticed either way.
* [x] **RT-6 — v0.2.45 confirmed in the field: Web↔Web calls work.** The transport-name fix landed it.
* [ ] **RT-7 — Confirm the `canPublishData` grant with Element X (v0.2.46).** The one-directional
      "waiting for media" — X saw no video from a peer while that peer saw X — traces to a grant
      MSC4195 does not write and LiveKit defaults to false, which blocks the E2EE frame-key handshake
      on the data channel. *Proof:* that same call with video in both directions while the SFU still
      logs `encryption: "GCM"` on the published tracks: encrypted *and* visible. If one direction
      still stalls, the next thread is LiveKit's own `dependencyDescriptorExtID mismatch` line.
* [ ] **RT-8 - An ended MSC4354 claim is not retired when its replacement arrives**, so the sticky
      read keeps answering with a claim the member ended and the SFU gate keeps seating them (up to
      the hour the MSC allows; these clients ask ten minutes). Retire the replaced claim where the
      replacement is appended, for events written here and for events arriving over federation.
      Proof: `go test ./tests/compat/ -run TestReconcileClearsASeatWhoseClaimHasEnded` (written,
      skipped with the reason).
* [ ] **OPS-1 - An operator view of the sessions this server holds**: who, which device, from where,
      last seen, and an action to end one. A takeover with `-sessions` imports every access token the
      source had, and today nobody on the host can audit what arrived - each person can only end their
      own sessions inside Element. Proof: an `lattice list-sessions` filled by a test with two accounts
      and an expired token.
* [ ] **RT-10 - Relay for calls, the modern way.** `livekit-eturnal` only ever served legacy 1:1 ICE
      (`turns:turn.vaulteq.com` on a port nothing listens on, while eturnal serves 3478) and is retired
      with Synapse - docs/SWITCHOVER.md 5.4. LiveKit's own TURN sits at `turn: enabled: false`, so the
      MatrixRTC path has no relay at all today. Measure before configuring: one call from a phone on
      cellular data (not the Wi-Fi); if Wi-Fi works and cellular does not, enable LiveKit's `turn:`
      block (domain + ACME certificate) and retest. Enabling it restarts the SFU and drops live calls,
      so it is a planned action, not a fiddle.
* [ ] **RT-9 - Say who sits on the SFU.** `live_kit_seats` now records every join token this server
      signs, which is what separates "their claim ended" from "we never seated them". Only the
      reconcile pass reads it; an operator view of the seats per room is the next use.

## Media

* [ ] **ME-1 — `TestRoomImageRoundtrip`** and **ME-2 — `TestUrlPreview`** (previews come
      after the outbound-URL policy in FE-7, not before).
* [ ] **ME-3 — `POST /_matrix/media/v1/report`.**
* [ ] **ME-4 — Carry the media under its own id** (plan: `docs/IMPORT-PLAN.md` M11). Every imported
      account has an `avatar_url` (measured: `mxc://matrix.enimatek.nl/FVgrKYOVRXxSmTkJrQbKHmsT` for
      `@enimatek`) and the bytes stayed on Synapse. The id is a name, not a location: a takeover keeps
      the domain, so the bytes can be written into Lattice's store **with the same media id** and every
      `mxc://` already in imported events resolves - nothing is rewritten. Measured on the source:
      `local_media_repository` claims 3 371 rows / 1 190 MB while the disk holds **383 MB**, so the walk
      goes file-first and reports the row-without-file as an orphan; and the avatars the imported state
      references are **8 objects, 1.4 MB**, so the visible half is nearly free. Shape:
      `-media none|avatars|recent|all` with `-media-since` and `-media-max` caps; remote caches (2.4 GB
      + 1.6 GB thumbnails) and `quarantined_by` rows stay, thumbnails are generated. The cost is stated:
      content lives in the database, so backups follow what is imported. *Proof:* a sample download
      byte-equal to the source file with the row's `Content-Type` and `upload_name`; an avatar rendering
      in a client; a re-run reporting "already here"; the orphan count matching the gap above.
* [ ] **ME-5 — A window on the timeline** (`docs/IMPORT-PLAN.md` M12). Rooms arrive with state but no
      timeline, so they open empty. The source says the ask is cheap: 90 days is 20 152 events / 28.6 MB,
      everything is 85 633 / 83.3 MB. `-history-since 90d` stores them as ordinary timeline events (not
      outliers - `hiddenFromTimeline` filters those out of every read), seeds positions from this server's
      own counter, repairs the graph leaves, and notifies nobody. Honest caveat, same as imported state:
      they carry the old signing key `ed25519:a_tPNY`, so peers dedupe them by id while a peer that never
      saw them cannot verify - the report counts them. *Proof:* `/messages` pages back past the import
      moment in an imported room, `/search` finds a carried message, and a peer still accepts a *new*
      event sent into that room.

## Operators and operations

* [ ] **OP-1 — `/metrics`**: queue depth and age per destination, events per minute, sync
      connections, backfill asks and what they returned, legacy counters. *Proof:* a test
      that scrapes it and finds the names with plausible values.
* [ ] **OP-2 — Rehearse backup and restore** and write the drill down: a file copy of a live
      SQLite database is easy to get wrong, and it is currently untested.
* [ ] **OP-3 — Signing-key rotation drill** against a peer that cached the old key.
* [ ] **OP-4 — An admin surface beyond the four routes**: user list/get/update/reset, room
      list/details/delete, force-join, purge.
* [ ] **OP-5 — Legacy counters that survive a restart** (`legacy_usage` table) and counters
      for the L3/L4/L6 unstable names, so a zero over days means something.
* [ ] **OP-6 — Soft delete is a standing trap** across the 37 models and it leaks: every
      soft-deleted row is a query that must remember the filter.

## Migrating from Synapse

* [ ] **IM-1 — Announce imported devices** to the peers that share a room
      (`m.device_list_update`), which is the step that makes a takeover visible to the rest
      of the network. *Proof:* a second Lattice re-queries the imported keys after a run and
      finds them without being told.
* [ ] **IM-2 — Unique index including the fallback flag** (`uq_otk_user_device_key`) so a
      one-time key and a fallback key with the same id can coexist instead of one being left
      behind. Needs a migration.
* [ ] **IM-3 — The lab takeover with the operator present**: cross-signing verifies in
      Element from a fresh device, SSSS unlocks, key backup restores, no re-login, still in
      the channels. Until then the feature is *built, not certified*.
* [ ] **IM-4 — The "whole server, twice" rehearsal** (M9) that proves idempotency at scale.

## Quality gates

* [ ] **QA-1 — Take the block lists down as names go green** (15 client-API, 14
      server-server) and keep the run honest: zero results is a failure.
* [ ] **QA-2 — Decide what `/versions` may claim**: the list stops at **v1.11** while the
      endpoint index this server implements reaches further. Either raise the claim with the
      endpoints behind it, or keep it and say why.
* [ ] **QA-3 — A scheduled full Complement run**, if the cost can be bounded, so upstream
      drift is caught before a release rather than during one.
* [ ] **QA-4 — Fuzz targets for PDU parsing**, and a load harness for the read paths
      (T-4040, T-4096b).
* [ ] **QA-5 — `grep` the `omitempty` class by construction**, not by report: an absent
      field and an empty one are different answers in this API.

## Questions to measure, not to guess

The `retry` audit's open T-numbers. Each one is a question with an experiment attached, and
none of them should become code before the answer is written in FINDINGS.

* [ ] **T-4068** — does `/members` stream as MSC4222 wants (`from`/`to`)?
* [ ] **T-4105** — can a room be upgraded *into* version 12?
* [ ] **T-2005a** — is our state resolution compared against another implementation's
      answers, on the same graphs?
* [ ] **T-4090** — is left-room `state` gated per room or per event?
* [ ] **T-4102** — can the single-event accept path authorise against a room's create event
      when the room is v12?
* [ ] **T-4026** — why did a peer refuse to re-verify our `invite_room_state`? Needs a
      second real peer to answer.
* [ ] **T-4040 / T-4096b** — what do the read paths and the user directory actually cost?

## Deliberately not carried

Not work. Stated so a person hitting it reads a sentence instead of a 404.

* **Application services** — so no bridges, in any form.
* **OIDC / next-auth, SSO, external identity providers.**
* **3PIDs** — email, phone, identity server, password reset by email.
* **Presence** — no `m.presence`; three Complement names wait on it and nothing else.
* **Legacy calling**: the `/sfu/get` flow, pre-MatrixRTC 1:1 `m.call.*` state, and
  `LIVEKIT_FULL_ACCESS_HOMESERVERS`.

The dialects we *do* read, that are not the specification, are the six rows of
[LEGACY.md](LEGACY.md).
