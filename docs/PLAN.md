# PLAN — where Lattice is going, domain by domain

Written 2026-12-06, replacing a plan that had grown inside `docs/TODO.md` for two
months. That history is frozen in [ARCHIVE-2026-12.md](ARCHIVE-2026-12.md).

Three documents, no overlap:

* **README.md** — what exists today, measured. Badges and numbers, short sections; it links here for
  any sentence longer than three.
* **PLAN.md** (this file) — the direction per domain: what is built, what is next, what
  is later, what is deliberately not carried.
* **TODO.md** — the open items, one line each, in the same domain order, with the test
  that will prove each one.

## How to read a domain

Every domain gets the same four words, and they mean specific things here:

* **Built** — implemented, and proven by a test in this repository or by a run against a
  real peer. Not "written".
* **Next** — the work is understood enough to state what will prove it. This is the queue.
* **Later** — wanted, but the design or the dependency is not settled; no order implied.
* **Not carried** — a deliberate refusal, kept visible so a person hitting it reads a
  sentence instead of a 404.

Two standing rules over all of it:

1. **A claim needs a measurement.** Where a behaviour is believed rather than seen, the
   document says so in the same breath.
2. **Fixes land on `main` and ship together.** One release bundles a stretch of work;
   individual fixes are not tagged. Complement does not gate pushes (cost, not doubt) and
   is run by hand before a release.

---

## Identity and devices

**Built.** Registration (open, admin-gated, or `m.login.token`), login, refresh, logout,
device management, whoami, deactivation, `set-admin`. Rate limiting keyed by device, and
by client address before a device exists. `/keys/upload`, `/keys/query`, `/keys/claim`,
one-time and fallback keys, cross-signing with self-signature verification, key backup
whose `auth_data` is checked against the account's master key, `/send-to-device`, and
device-list announcements to the servers that share a room.

**Next.**
*Verify device-key signatures.* Nothing today checks that a device-key object is signed by
the key it publishes. This is the single item between "invite people you know" and "open
registration": an account can present keys it did not sign, and its own cross-signing
cannot be trusted by a client that has no reason to trust it yet. Proved by a compat test
that uploads a mis-signed object and expects refusal, plus a Complement name already red
for other reasons.

**Later.** Inbound federation of device keys as the *only* source (`/user/devices` is
queried today; the caching and the gap-detection rules could be tightened), key backup
versioning niceties, per-device rate-limit tuning once there are metrics to tune against.

**Not carried.** No OIDC / next-auth, no external identity provider, no SSO. No 3PIDs: no
email, no phone, no identity server, no password reset by email. A deployment that needs
those is not this project's deployment, and pretending otherwise would leave a person
locked out with no way to reach an administrator who is not this binary.

---

## Rooms and state

**Built.** Create, join, leave, invite, knock, ban, kick, aliases, tags, member lists,
power levels read as written (an explicit `0` lowers), **room versions 1–12 supported**
with **11** as the version new rooms get — so the derived-id shapes of 11 and 12 are handled
end to end — redactions that lose their content in the form the room version's own algorithm
produces, state resolution
over the graph, tombstones and upgrades.

**Next.** Nothing open, beyond the reading-side items below. Room-version coverage is a
*watch* item: the newer versions are understood where real rooms exercised them (the
Synapse source being migrated has 18 v12 rooms of 32), not where a test invented them.

**Later.** Space-aware behaviour beyond `/hierarchy` (a room list that understands
spaces), room-version upgrade paths for rooms created here, restricted rooms' `allow`
rules beyond the current `m.room.join_rules` handling (MSC3083's edge cases are visible in
the Complement red list).

---

## Reading a room, and the past

**Built.** `/messages` in graph order with the token rule the specification states
(a backward page starts *at* the named event, a forward page past it), `/context`,
`/relations`, `/search`, `/event`, `/hierarchy`, and — since this week — **the past of a
room this server joined**: a backward page that runs out locally asks a peer over
`/backfill`, keeps asking while the client asked for more, closes the events each walk
named but did not receive, and repairs the room's leaves afterwards so the next message
does not fork the room. `TestMessagesOverFederation` — red for as long as this project
kept a tally — is green on both of its subcases.

**Next.**
*Honour the ignored-user list where history is read.* `/messages`, `/context`, `/search`,
`/relations` and the sliding-sync window still show what an ignored person wrote, and the
specification is blunt about it (MSC3023). The expectations are already written as two
skipped tests, each assertion seen red before it was skipped.
*Ask for partial state when joining.* This server answers `omit_members` correctly and,
when it joins, still pulls every member of a room that may have thousands.

**Later.** Stemming and a rank that is not a word count in `/search`; the oEmbed half of
`/relations` aggregations (edit history and polls as the client expects them).

---

## Sync

**Built.** v2 `/sync` with filters, lazy-loaded state that carries the heroes'
memberships, room summaries nested in the specified `summary` block, unread counts and
per-thread counts (MSC3771) measured from what the reader actually read — the furthest of
the fully-read marker, `m.read`, `m.read.private` and the reader's own join — rather than
from the sync cursor. Sliding sync on `/v4/sync` with long-poll delivery that counts as
delivered when the client acknowledges it, MSC4186's cancel-and-resend honoured.

**Built: presence, since 2026-12-12.** The `presence` section of a `/sync` carries
`m.presence` events for the people who share a room with the reader, and only for those
people. The answer is derived from activity the way Synapse derives it — online for a
minute after a request, unavailable up to six, offline past that, with the three intervals
taken from Synapse's own configuration defaults — and an account's own statement
(`PUT /presence`, or a sync's `set_presence`) is a claim with a timestamp: it may lower the
answer, never raise it, and the next piece of activity passes it by. What counts as
activity is measured, not assumed: a sync and anything that changes something, **not** a
read — otherwise a client polling its own profile cancels its owner's "unavailable" one
request at a time, which is how one account in this deployment could not stay away from its
own room list. A change is remembered as the sentence told (`announced` on the row) rather
than inferred from timestamps, and it takes a position from the same counter as events, with
`presences` added to the list of tables a sync token covers; a lapse recomputed from both
sides of its own moment looks like no change at all, and the dot would never go out. A sweep
every `PresenceExpiryPeriod` writes the transitions the clock creates, so leaving a room
unanswered is something a client is told about without being asked.

**Built since, over federation.** Presence is told, never asked: a transition or a statement of a
local account travels as an `m.presence` `push` EDU to every server that has a joined user in a room
with it, and a server that has just arrived in a room is handed who is already there — without that
handover a person who was online before the join has nothing left to announce and reads offline on
that server until they happen to do something. A peer still holding somebody online is repeated every
25 minutes and forgotten after 30 (Synapse's `FEDERATION_PING_INTERVAL` and `FEDERATION_TIMEOUT`),
what arrives is stored as *their* sentence and never repeated onward, and it is refused unless the
speaker's domain is the account's own.

**Next.** The remaining `TestSync` deviations (state events arriving where the filter says
they should not) and `TestSyncTimelineGap`; presence filters (a filter's `presence` section
is accepted and ignored).

**Later.** The stable sliding-sync path (`/sync` with `pos`) once the clients in this
deployment ask for it — tracked as ledger row L6, because until they do, dropping `/v4`
would break the room list for a real person.

---

## Receipts, reads and notifications

**Built.** Receipts keyed by (room, user, receipt type, **thread**), so an unthreaded and
a threaded read of one event coexist and `/sync` sends one `m.receipt` per room and
thread; `/read-markers`; the specification's default push rules with their conditions (seeded
per rules-version 5); overrides;
pushers including `event_id_only`; and a real `notify` request to the gateway a pusher
names — one request per recipient per gateway and format, from a bounded queue with
retries, so a dead gateway cannot hold up an accepted message.

**Next.** `TestThreadedReceipts`, the one threaded-receipt name Complement still holds
red, and `TestPushRuleRoomUpgrade` (a push rule that names a room by alias should follow
the room through an upgrade).

**Later.** Notification highlighting rules beyond the specification defaults (threads that
matter, mute-by-room), push rules per device.

---

## Federation

**Built.** Signed `X-Matrix` both ways with keys fetched where the delegation says;
`/send` transactions with a per-destination queue, one outstanding transaction, backoff
capped at ten minutes and a start-time repair for retry times an older bug wrote; `make_`
and `send_` for join, leave and knock; `invite` (with the outcome per peer visible to the
inviter, and `GET /_lattice/federation/queue` for the operator); state v1/v2/v3, `event`,
`event_auth`, `backfill` in both directions, `get_missing_events`, `publicRooms`,
`query/directory`, `query/profile`, `/hierarchy`, `/user/devices`, key claim and query,
federated media, `openid/userinfo`, `timestamp_to_event`, server keys with rotation.
Membership handshakes are proven against real peers (`matrix.example.org`,
`peer.example.org`), including the partial-state answer an MSC3706 peer asks for.

**Next.**
*Stop forgetting a refused device-list announcement.* A refusal costs the ephemeral part,
which is right — and final. A peer that answered 4xx once during a restart is never told
again, so its cache stays empty until the next change; the specification's own repair (the
receiver notices a gap in `stream_id`s and asks `/user/devices/{user}`) needs the peer
reachable, which is exactly what our flakiest test removes. Build a pending-announcement
set per destination: mark `(destination, user)` dirty on a refusal, re-send it on the next
successful transaction. This is also the last flicker in our own gate.
*Knocking across a boundary*, exercised rather than implemented.

**Later.** Room-directory federation (`/query/directory` answers today; publishing a
local room's entry outward is thinner than the spec allows); `get_visibility`; a
`/timestamp_to_event` that a client actually calls; the rejected-event family that four
Complement names wait on.

**Not carried.** Application services — no "compat" shim, no partial re-implementation.
That means **no bridges** in this deployment, and it is stated as a limit rather than
discovered by a person trying to bridge IRC.

---

## Calls (MatrixRTC)

**Built.** LiveKit behind three flags (`-livekit-url`, `-livekit-key`, `-livekit-secret`):
MSC4143 room state and MSC4195 tokens — including the fact that Lattice's own token needs
both `roomAdmin` and `roomCreate`, measured against the SFU; slot naming canonicalised so
two clients cannot open two LiveKit rooms for one call; a reconciler that cannot seat the
same participant twice; an optional webhook (`/_lattice/livekit/webhook`); and **MSC4140
delayed events** — schedule, cancel, restart, list — with the same `txn_id` yielding the
same `delay_id`, so a client that lost the answer can still cancel the event. Calls have
been made in this deployment, across federation, from Element Web and Element X.

**Next.** The L8 question the ledger already carries: clients still write
`org.matrix.msc3401.call.member`, which Lattice reads under row L1 while the operator
chases the SDKs toward `m.rtc.member`. (The line that used to lead here - reading MSC4354
stickiness on `/state` too, "as Synapse does" - was measured and dropped 2026-12-17: Synapse
parses stickiness on `/send` and the delayed-event body only, and the legacy `/state` dialect
has no stickiness to read; FINDINGS has the measurement.)

**Later.** A call-quality signal worth reading (the SFU's own metrics, forwarded, not
invented here); 1:1 legacy fallback — explicitly *not* carried, see below.

**Not carried.** The legacy `/sfu/get` flow that `synapse-livekit` served; the pre-MatrixRTC
1:1 `m.call.*` state; `LIVEKIT_FULL_ACCESS_HOMESERVERS` (room membership is a local row
here, so a blanket grant would be a hole, not a shortcut).

---

## Media

**Built.** Upload, download, thumbnails, remote media proxied through this server with
size and content-type guards, federated media routes, CORS as configured. Content bytes
live on the filesystem: `-media-path` (default a `media` directory beside `-db`) holds
`xx/yy/<key>`, and the row keeps the authority over what exists (`storage`, `storage_key`,
`sha256`, `size`). Rows written before a directory existed carry their own bytes and keep
serving, and `lattice media-unspool` moves them row by row, verifying each hash before it
rewrites the row. Uploads and downloads stream, so a server's memory is a buffer and not
the largest file it was ever sent. `GET /_lattice/media` answers where bytes live, how many
downloads met a file that is gone, and what the start-time sweep removed.

**Next.** `TestRoomImageRoundtrip`, and a thumbnail cache on disk
(now that content is a file, a scaled copy can be one too).

**Built: URL previews, with an address policy.** `GET /_matrix/media/v3/preview_url` reads what a page
says about itself and re-hosts its picture, so the client loads the image from here rather than from a
site that never agreed to be an image host. It is switched off until an operator switches it on, and
that is not shyness: the URL comes from whoever can paste a link, and behind an ordinary homeserver
proxy lies the operator's own network.

* **The guard is a dial rule, not a string rule.** Non-public addresses are refused where the socket is
  opened, below the resolver, because a name is whatever its DNS record says tonight: `example.org`
  pointing at `169.254.169.254` is the oldest trick in this book, and a check on the URL would wave it
  through. Every redirect hop dials again, so every hop is checked. Go's own `IsGlobalUnicast` is not
  enough on its own - it calls carrier-grade NAT `100.64.0.0/10` and IPv6 unique-local `fc00::/7`
  "global" - so both are refused by name.
* **Two refusals a news site teaches you.** A consent wall is not the article: a page on another host
  whose address names where to send the visitor back to is a gate, and its title and picture are its
  own. A refusal is not a page either: a WAF's "406 Forbidden" has a title too, and quoting it under a
  journalist's name is worse than showing nothing. Both answer an empty preview, which shows no card.
* **What a page says beats what a page contains**, and what a page *points at* beats both: an oEmbed
  pointer (`<link rel="alternate" type="application/json+oembed">`) is the site telling us what the
  preview is, so its answer wins, mapped field for field the way Synapse maps it - including the odd
  corners (a photo uses the full image, a video becomes `video.other`, titles are unescaped because a
  widely used plugin double-escapes them). Its `cache_age` is obeyed as a lifetime and never appears in
  the answer.
* **Limits, because the page is somebody else's.** A page is read up to a megabyte and *not refused* for
  being larger (its head is at the front); an image over the limit is dropped rather than half stored,
  because half a picture is not a smaller picture. A preview is cached for an hour and a "no preview"
  for five minutes, with a cap, because a link pasted into a busy room is rendered by every client that
  sees it.
* **The log names a host, never a URL.** A user's link can carry a token in its query; a Go transport
  error can carry a proxy, a port or a DNS server. Both are ours to keep and nobody else's to read.

Two known edges, written down rather than fixed quietly. The gate test compares host *names*, so a
redirect that stays within one machine addressed by two names is read as leaving it - which is why
`-url-preview-allow-private` and `-url-preview-networks <CIDR>` exist as the operator's explicit yes.
And a refused preview is cached for five minutes, so a site that was briefly down stays unpreviewed for
five minutes: cheap to hold and cheaper than a retry storm on somebody's dead link.


**Later.** Server-side virus scanning hooks, a media-retention policy you can set, quarantining.

---

## Operators and operations

**Built.** One binary and one file. `lattice add-user · remove-user · users · set-admin ·
import-synapse · media-unspool · help`, all reading `-db`/`-server-name` from the same
environment as the server. A published image for both architectures, a quadlet/systemd deployment, Caddy in
front, an environment file (`~/.config/lattice.env`) that carries secrets and is not in
any repository. Start-time repairs that rebuild what a crash left inconsistent (graph
positions, forward extremities, delayed events still marked sending). Admin-only routes
for the federation queue and the legacy ledger. Registration can be switched off with one
flag.

**Next.** `/metrics` — a small, honest set (events per minute, sync connections, backfill
asks and what they returned) — because every diagnosis this month was made by reading a log,
and some of them arrived too late. Queue depth and age per destination already have an answer
(`GET /_lattice/federation/queue` and `lattice federation-drop`); the rest still does not.

**Later.** **Backup and restore rehearsed** (a file copy of a live SQLite database is easy
to get wrong, and it is untested); a rotation drill for the signing key; HA — stated as out
of scope for a single-file server, but the *boundary* should be written down rather than
discovered.

---

## Migrating from Synapse

**Built.** `lattice import-synapse`: reads a Synapse **SQLite** database opened read-only,
probes its own catalogue rather than trusting a remembered schema, and reports — per
account, per section, with reasons for every dropped field — what it would move. It writes
identity and profile, passwords (verbatim with Synapse's pepper and NFKC spelling, or
reset, or locked), devices, device keys, the current cross-signing keys, the one-time and
fallback pools, account data, SSSS secrets, server-side key backup, push rules and
pushers, saved filters under the ids clients already hold, live sessions so a signed-in
client stays signed in, and room membership with the room's current state. Two sections
belong to the server rather than to a person and are chosen by their own flags:
`-media none|avatars|recent|all` writes the old server's content **under the ids the state
already names** - an MXC id is a name, not a location, and a takeover keeps the domain, so
nothing is rewritten - and `-history-since 90d` carries the conversation into the timelines
as ordinary events, with redactions applied and the graph ends repaired. `-dry-run` sizes
both before anything moves (on the measured source: 43 avatars and 1.6 MB, or 380 MB for
everything; 90 days of conversation is 19 277 events and 26.5 MB across 16 rooms).
`-verify` answers twelve questions per account in one JSON document and exits non-zero when
a difference is real. The takeover of a same-domain server is the acceptance criterion:
**the person does not log in again, and is still in their channels.**

**Next.** The trust layer, which is the part that is not a copy: announce the imported
devices to the peers that share rooms (`m.device_list_update`), keep the unique index that
lets a one-time key id survive a collision, and then — with the operator present — a lab
takeover where **cross-signing verifies in Element from a fresh device** and the SSSS
secret unlocks and the backup restores. Scrollback in a migrated room depends on the same
week's backfill work, now landed.

**Built since that warning.** Content lands in files, so `-media all` writes 380 MB into a
directory instead of into a database that will never give the space back. `-media-path` is
passed to the import with the same value the server runs with - which is the one way this
migration can go quietly wrong, since bytes written to a directory nobody reads are media
ids that resolve to nothing.

**Later.** `-verify` answering questions about content and the window (it compares the
per-account sections today), third-party IDs, the "whole server, twice" rehearsal that
proves idempotency at scale.

**Not carried.** Private key material that the source never published; `deleted_pushers`
gravestones; `user_ips`, `user_directory`, `profile_updates`, `push_rules_stream` —
derived tables with no store here.

---

## Legacy: the programme, not the list

The list is [LEGACY.md](LEGACY.md) and the machine-readable rows behind it. The programme
is four sentences, and it is here so it survives a rewrite of the list:

1. Every dialect we read that is not the specification is a row with a name, the code that
   reads it, and **an exit someone can act on** — a unit test fails when a row stops
   matching the source.
2. Counters are offered where they can be counted; a counter that does not exist answers
   `-1`, "nobody looks", and is never shown as zero. A zero has to be evidence.
3. Refusals are published as a list of their own, so "we don't carry that" is a document
   rather than a 404.
4. Dropping a row is a procedure — stop accepting, watch a real period of use, delete, and
   name the release that did it — and the outside world is being asked in parallel to
   remove the reason we carry it, which is the only way any of this ends.

---

## Quality gates

**Built.** `ci.yml` on every push and PR: `go vet`, `gofmt -s`, `golangci-lint 2.15.0`,
and 506 own tests in ~90 s. Complement pinned to a commit (`e3fcff1`), run by
`workflow_dispatch` with `suites` and `run` inputs, block lists honoured, and — since
this week — **zero results is never green**: a run that deployed nothing used to report
success, and that is now an exit code. Releases publish on a `v*.*.*` tag.

**Next.** Take the block lists down as names go green (15 client-API and 14
server-server today, with nothing red outside them); make the device-list family
deterministic (the federation item above); keep the rule that an assertion is seen red
before it is seen green.

**Later.** A periodic (nightly?) full Complement run on a schedule, so upstream drift is
caught before a release rather than during one — only if the cost can be bounded; a fuzz
target for PDU parsing.
