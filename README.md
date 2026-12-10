<p align="center">
  <img src="assets/lattice-banner.svg" alt="Lattice — a tiny Matrix homeserver written in Go" width="100%">
</p>

# Lattice

**A small Matrix homeserver: one Go binary, one SQLite file, no external services.**

Run it, register, and you have a homeserver. Turn federation on and your users join
rooms on other servers and their rooms receive yours. Encryption happens in the
clients; Lattice relays the key material, verifies the cross-signing keys that decide
what a client trusts, and stores key backups it cannot read. Turn calling on with
three flags and a LiveKit SFU does the media while Lattice signs the tokens and keeps
the room's call state honest.

Nothing here is a guess where the specification can be read, and nothing is claimed
that was not measured. Every behaviour this file states is backed by a test in this
repository or by a run against a real peer; where a behaviour is only believed, it is
written down as believed.

---

## What CI says

| | |
| --- | --- |
| Tests, on every commit | [![tests](https://img.shields.io/github/actions/workflow/status/enimatek-nl/lattice/ci.yml?branch=main&event=push&job=tests&label=tests)](https://github.com/enimatek-nl/lattice/actions/workflows/ci.yml?query=branch%3Amain+event%3Apush) |
| Fuzzing, on every commit | [![fuzz](https://img.shields.io/github/actions/workflow/status/enimatek-nl/lattice/ci.yml?branch=main&event=push&job=fuzz&label=fuzz)](https://github.com/enimatek-nl/lattice/actions/workflows/ci.yml?query=branch%3Amain+event%3Apush) |
| Complement (advisory, on `main`) | [![complement](https://img.shields.io/github/actions/workflow/status/enimatek-nl/lattice/ci.yml?branch=main&event=push&job=complement&label=complement)](https://github.com/enimatek-nl/lattice/actions/workflows/ci.yml?query=branch%3Amain+event%3Apush) |
| Security checks, on every commit | [![security](https://img.shields.io/github/actions/workflow/status/enimatek-nl/lattice/ci.yml?branch=main&event=push&job=security&label=security)](https://github.com/enimatek-nl/lattice/actions/workflows/ci.yml?query=branch%3Amain+event%3Apush) |
| Race detector, on every commit | [![race](https://img.shields.io/github/actions/workflow/status/enimatek-nl/lattice/ci.yml?branch=main&event=push&job=race&label=race)](https://github.com/enimatek-nl/lattice/actions/workflows/ci.yml?query=branch%3Amain+event%3Apush) |
| Release image | [![image](https://img.shields.io/github/actions/workflow/status/enimatek-nl/lattice/image.yml?branch=main&label=image)](https://github.com/enimatek-nl/lattice/actions/workflows/image.yml) |

Every run publishes its own report on the run's page: a table of packages with what passed, failed
and skipped and the names of the failures, and a table of fuzz targets with how many inputs each
tried and what it made of them. The fuzz inputs and logs are kept as an artifact for thirty days, so
a number in this file can be opened rather than taken on trust.

The security lane asks three questions the tests do not, and reports its table beside theirs
(`deploy/ci/security-scan.sh`):

| check | what it asks | measured 2026-12-10 |
|---|---|---|
| `govulncheck` | a published CVE in a library this code can actually reach | 0, over 27 modules (it resolves symbols, so "package present" and "reachable" are different claims). Its first run was red and right: GO-2026-6859 / CVE-2026-97054, an `MaxBytesReader` panic in HTTP/1 servers, was reachable — but in the toolchain CI had installed (`go.mod` pins the patch and `setup-go` obeys it), not in the shipped binary, which is built with go1.26.12. Both numbers are now the same |
| `gitleaks` | a credential in what we publish — scanned from `git archive HEAD`, the tree a release contains | 0, with the credential shapes named in `.gitleaks.toml`; a one-time history audit over 570 commits found no credential either |
| `gosec` | a dangerous Go pattern | 45 findings triaged to 0; the two real ones were log injection from peer-chosen values and `0o755` on a directory holding password hashes |

A repository's real security gap is usually neither of those: it is **access control** — whether user B
can read user A's room through some endpoint nobody thought to test. That is a suite a person writes, and
writing it is the next item in `docs/TODO.md` (`SEC-2`).

---

## Status, measured 2026-12-06

| | |
| --- | --- |
| Version | `Lattice/0.2.59` — live on `matrix.example.org`, the only homeserver this box serves: it moved from
  Synapse to Lattice on 2026-12-06, and the project's own instance on `lab.example.org` was decommissioned the next
  day, test data and all ([docs/SWITCHOVER.md](docs/SWITCHOVER.md)). `NRestarts=0`. Twelve fuzz targets run on
  every push and found three real bugs on the way to this release: an event citing an **empty event id** is now
  refused instead of arriving at about twenty callers as a parent no backfill can ask anybody about; a peer's
  declared **media type** can no longer carry a header line into this server's response and its media row, where it
  was replayed to every client asking for that cached content; and a **sliding-sync window** that begins past the end
  of a list now selects nothing, where it used to answer with the last room in the list as the new page — which a
  client paging forward over a list that is shrinking hits constantly. A sync window holds the events
  *its reader is allowed to see*, so a room stops reloading itself because somebody's ignore list or filter dug a
  hole the client then believes (`limited` is the flag, matrix-js-sdk's `resetLiveTimeline` the consequence); and
  `/context`, `/messages` and the rooms-scoped event read answer at `/v1` too, and `GET
  /event/{eventId}` - the read that takes an id and no room, which a rebuild ends up asking for - now
  exists at all: this server had no such route under **any** prefix, so that step died on
  `M_UNRECOGNIZED` and left the room empty. It takes a typing indicator **down** when its own timeout passes —
  writes it as stopped with a position of its own, wakes the open long polls and tells the peers, because a client
  that synced while the indicator was up had no way to learn otherwise — and it writes both unread counts on every
  sync, so a room that was read is told their number fell to zero instead of being left to wonder.
  Earlier releases in this line carry the self-healing stream counter,
  `lattice media-unspool -vacuum`, content bytes on the **filesystem** instead of inside the database
  (`-media-path`, `xx/yy/<key>`, streaming uploads and downloads, `GET /_lattice/media`), push notifications that a real
  push gateway accepts (`tweaks` is an object, not an action list), the late-joiner backfill, the `/send_join`
  state/chain fix, a call transport named twice so a client from the middle of MSC4195's rename can read it, the
  `canPublishData` grant LiveKit E2EE needs and MSC4195 forgot, a client position from a previous server served as a
  first sync instead of `M_UNKNOWN_POS`, and a federation well-known that names its port |
| Shape | one binary, one SQLite database, **40 flags**, no Redis, no Postgres, no workers |
| Client API | **130 paths** under `/_matrix/client/` (plus the well-known documents) and **10 media paths** |
| Server-server API | **44 paths** — federation and server keys, registered only with `-federation`; without it those paths answer `M_UNRECOGNIZED`. Plus three operator routes under `/_lattice/` |
| Specification | `/versions` answers **v1.0 → v1.11**, plus unstable: `msc3026` `msc3440` `msc3890` `msc4140` `msc4143.stable` `msc4195.stable` `msc4222` `msc4508.stable` `msc4538.stable` `msc4543.stable` `msc4551.stable` |
| Own tests | **543** under `tests/` plus **16** inside the packages themselves (`go test ./tests/... ./internal/...`), 2 skipped on purpose with their reason above the skip |
| Fuzzing | **12 targets**, each holding one invariant: a content path that may not leave its directory, a canonical JSON form that is the same document twice and indifferent to key order, a signature that proves only the bytes it was made over, the two key and signature decoders, the field readers of an arriving PDU, stored id lists and the filter grammar, push-rule matching that answers once and answers in time, event identity - an event is named by exactly the fields its room version's redaction keeps, checked in both directions - a peer's media answer staying a value rather than becoming one of our headers, and a sliding-sync window selecting a page of rooms that exists. A finding is minimised and kept in `testdata/fuzz/<target>/`, so `go test` replays it on every push: a push pays twenty seconds of looking per target (ninety on the weekly round), and keeping a finding forever costs one call. Over 153 million inputs so far, three real bugs refused - an empty event id in `auth_events`, a peer's declared media type carrying a header line, and a sliding-sync page past the end of a shrinking list answering with a room nobody asked for (docs/FINDINGS.md) |
| Upstream suite | Complement `e3fcff1`, run 47623677684: **client API 89 green / 15 red / 2 skipped of 106**, **federation 77 green / 14 red of 91** — and **no red outside a block list** |
| CI | `ci.yml` gates every push: `go vet`, `gofmt -s`, `golangci-lint 2.15.0` and the suites (~90 s), with Complement advisory on `main`. The two expensive questions are asked, not assumed: Complement on `workflow_dispatch` (~110 containers, ~4 min) and the fuzz search on the same button (`fuzz`, seconds per target) |
| Maturity | **beta for people you invite.** Not open registration: device-key objects are stored without verifying their signatures, so an account can present keys it did not sign. See [PLAN.md](docs/PLAN.md#identity-and-devices) |

---

## What works today

"Works" means: built, tested here, and — where a peer is needed — seen by a peer.

| Domain | State | Notes |
| --- | --- | --- |
| Accounts and sessions | **yes** | registration — the open `m.login.dummy` flow, a token-gated flow (`-registration-token`), or switched off (`-disable-registration`) — login/refresh/logout including `m.login.token`, devices, whoami, deactivate, `set-admin`. Rate limiting per device and per address |
| Rooms and state | **yes** | create/join/leave/invite/knock/ban/kick, aliases, tags, members, power levels (an explicit `0` lowers, as written), **room versions 1–12** with new rooms defaulting to **11** — which means the derived-id shapes of 11 and 12 are hashed, verified, sent and read, since a v11+ event carries no `event_id` of its own — redactions that keep their signature's form, state resolution over the graph |
| Reading a room | **yes** | `/messages` walks the graph's order, tokens mean what the specification says they mean, `/context`, `/relations`, `/search`, `/event`, `/hierarchy` |
| Late joiners | **yes** | the state a join hands over, **and the past**: a page that runs out locally asks a peer over `/backfill`, keeps asking while the client asked for more, and closes the holes each walk named |
| Sync | **yes** | v2 `/sync` with filters, lazy-loaded state carrying the heroes, room summaries in the specified block, unread counts and per-thread counts (MSC3771); sliding sync `/v4/sync` with long-poll delivery the client acknowledges |
| Receipts and reads | **yes** | keyed by (room, user, type, **thread**) so an unthreaded and a threaded read coexist, `/read-markers`, fully-read, one `m.receipt` per room and thread |
| Notifications | **yes** | the specification's default push rules (seeded per rules-version 5), overrides and conditions, pushers (including `event_id_only`), and a real `notify` request to the gateway a pusher names, with retries and a worker so a dead gateway cannot stall a message |
| Encryption plumbing | **yes** | `/keys/upload|query|claim`, one-time and fallback keys, cross-signing with self-signature checks, key backup with its `auth_data` verified against the master key, `/send-to-device`, device-list announcements |
| Federation | **yes** | signed `X-Matrix` both ways, `/send` transactions with a per-destination queue and backoff, `make_`/`send_` join·leave·knock, `invite`, state v1/v2/v3, `event`, `event_auth`, `backfill` in both directions, `get_missing_events`, `publicRooms`, `query/*`, `/user/devices`, key claim/query, federated media, `openid/userinfo`, `timestamp_to_event`, server keys with rotation |
| Calls (MatrixRTC) | **yes** | LiveKit SFU behind three flags: MSC4143/MSC4195 tokens, room and slot naming that matches the SFU, a reconciler that cannot seat someone twice, an optional webhook, and **MSC4140 delayed events** so a client that schedules `m.call.member` gets a `delay_id` it can cancel |
| Media | **yes** | upload, download, thumbnails, remote media through the local homeserver, size and content-type guards; bytes on the filesystem under `-media-path` (`xx/yy/<key>`, row as authority), streaming both ways, `lattice media-unspool` for rows written before a directory, `GET /_lattice/media` for what is where |
| Operators | **yes** | `lattice add-user · remove-user · users · set-admin · import-synapse · media-unspool`, a federation queue you can read (`GET /_lattice/federation/queue`), a legacy-usage ledger (`GET /_lattice/legacy`), a content-store status (`GET /_lattice/media`), graceful shutdown, and start-time repairs that rebuild what a crash left inconsistent |
| Migrating from Synapse | **built, not yet certified** | `lattice import-synapse` reads a Synapse **SQLite** database read-only and carries accounts, passwords (pepper and NFKC), devices, keys, cross-signing, one-time pool, account data, SSSS secrets, key backup, push rules, pushers, filters, live sessions and room membership + state; `-media avatars\|recent\|all` carries the content **under the ids the state already names** (1.6 MB of avatars on the measured source) and `-history-since 90d` carries the conversation (26.5 MB); `-verify` answers twelve questions per account as one JSON document. Runbook: [docs/MIGRATE.md](docs/MIGRATE.md) |

---

## What is not there yet

By domain, with the honest word for each. Read [docs/PLAN.md](docs/PLAN.md) for the
order and the reasoning.

| Domain | Word |
| --- | --- |
| **Presence** | absent. No `m.presence`, no online/offline. Three Complement names wait on this and nothing else |
| **Application services** | absent, so **no bridges** — no IRC, no Telegram, no `matrix-hookshot` |
| **OIDC / next-auth** | absent. Passwords and tokens only; no SSO, no external IdP |
| **3PIDs and email** | absent: no add/verify email, no password reset by email, no identity server |
| **Device-key signatures** | *stored, not verified.* The short road to "open registration"; today a device can present keys it did not sign |
| **Threads** | partial. Relations, per-thread counts and thread receipts work; `/threads` bundling (MSC3856) and thread pagination do not — `TestThreadsEndpoint` is red |
| **Ignored users** | *not honoured where history is read.* `/messages`, `/context`, `/search`, `/relations` and the sliding-sync window still show what an ignored person wrote. MSC3023 expectations are written as two skipped tests, seen red, waiting for the code |
| **Search** | substring. Correct AND-ing and paging, no stemming, no rank that is not a word count |
| **URL previews** | partial. `GET /_matrix/media/v3/preview_url` answers, but `TestUrlPreview` is red: the oEmbed half of the answer is not there |
| **Account data edge cases** | mostly there; `TestRoomForget`, `TestRoomDeleteAlias` red, `TestRegistration` wants a shared-secret setup the harness does not build |
| **Partial-state `/send_join`** | honours `omit_members` now (green), but this server never *asks* with it, so a join of a very large room still pulls the whole member list |
| **A refused device-list announcement** | *is forgotten.* A peer that answers 4xx once is told the ephemeral part is dropped and is never told again — the shape behind our one flickering test. Fix queued in [PLAN](docs/PLAN.md#federation) |
| **Observability** | logs only. No `/metrics`, no tracing, no HA story, and **backup-and-restore is untested** (it is a file copy, which is exactly why it should be rehearsed) |
| **Knocking** | works locally and over federation at the protocol level; not exercised by a real client in this deployment |

---

## Try it

```bash
go build -o lattice ./cmd/server
./lattice -addr :8008 -server-name localhost
curl -s localhost:8008/_matrix/client/versions | head -c 120
```

Register and send a message from any Matrix client pointed at that URL, or:

```bash
./lattice add-user alice -password 'correct horse' -db ./lattice.db -server-name localhost
```

Federation on a laptop needs a name a peer can reach. The cheapest honest setup:

```bash
./lattice -federation -server-name example.com \
          -federation-advertise example.com:443 -ca-cert /path/to/peer-ca.pem
```

Containers, Caddy and systemd units: `deploy/`. What each of the 40 flags does is in
`./lattice -h`, and the flag list is generated from the same table the server reads.

---

## Federation, in three sentences

Requests are signed `X-Matrix` and verified against the peer's published signing key,
fetched from `/_matrix/key/v2/server` at the address `/.well-known/matrix/server` names
(or the server name on :8448). Traffic waiting on a peer lives in the database: one
outstanding transaction per destination, exponential backoff capped at ten minutes, and
a start-time repair for retry times written by older bugs. A refusal is answered
proportionally — a transport failure keeps the queue, a peer that read the bytes and
said no loses the ephemeral part (device-list updates, typing) while events retry — and
`GET /_lattice/federation/queue` says what is waiting and why.

Two rules this repository learned the expensive way and keeps writing down:
**a route's existence is proven by an unsigned request** (401 `M_UNAUTHORIZED` means the
route is registered and the signature middleware spoke; 404 `M_UNRECOGNIZED` means it
does not exist), and **a parameter's name is part of the contract** — a `/backfill` that
reads `since` while every peer sends `v` answers every question about a room's past with
its newest hundred events, confidently and wrongly. [docs/FINDINGS.md](docs/FINDINGS.md)
holds that week's measurements.

---

## How this project handles legacy

Matrix ships features as unstable prefixed names, and clients — including the ones this
deployment runs — keep sending the older dialect long after a stable name exists.
Lattice does not pretend to be pure, and does not hide what it accepts either.

1. **Every non-specification dialect we read is a row in a ledger.**
   [docs/LEGACY.md](docs/LEGACY.md) is that ledger, and `internal/service/legacy.go`
   holds it as data, served to administrators at `GET /_lattice/legacy`. Today: six rows
   — the legacy `org.matrix.msc3401.call.member` claim, the unhashed SFU participant id,
   MSC4354's prefixed stickiness field, MSC4140's unstable path and reply shape, the
   Synapse-shaped receipt EDU, and sliding sync's `/v4` prefix.
2. **A row must name code that exists and an exit someone can act on.** A unit test
   (`tests/unit/legacy_test.go`) fails if a row points at code that is gone, so the
   ledger cannot drift from the source it describes.
3. **Anything that can be counted is counted**, and a counter that does not exist is
   reported as `-1` — "nobody looks" — never as zero. Zero has to mean something.
4. **What we deliberately refuse to carry is a list too**: the legacy `/sfu/get` call
   flow, the pre-MatrixRTC 1:1 call state events, and `LIVEKIT_FULL_ACCESS_HOMESERVERS`.
   Refusals are as documented as acceptances, so a client that knocks on them can be
   pointed at a sentence rather than a 404.
5. **Dropping legacy is a procedure, not a decision.** For a row: stop accepting for new
   rooms or new clients, watch the counter across a real period of use, then delete the
   code and the row, and say which release did it. The ledger is written so a person
   outside this project can read it and remove the reason we carry the dialect.

---

## Where the documents live

| File | What it is |
| --- | --- |
| [docs/PLAN.md](docs/PLAN.md) | **the direction**: every domain, what is built, what is next, what is later, what is not carried |
| [docs/TODO.md](docs/TODO.md) | **the open work**: one line per item, grouped by the same domains as the plan, with what proves it |
| [docs/LEGACY.md](docs/LEGACY.md) | the dialects we read that are not the specification, each with its exit |
| [docs/COMPLEMENT.md](docs/COMPLEMENT.md) | the upstream suite: how to run it, the tallies, what each red name waits on |
| [docs/FINDINGS.md](docs/FINDINGS.md) | the evidence log, append-only: what was measured, and the rule it left behind |
| [docs/RTC-PLAN.md](docs/RTC-PLAN.md) | calling and LiveKit in depth |
| [docs/IMPORT-PLAN.md](docs/IMPORT-PLAN.md), [docs/MIGRATE.md](docs/MIGRATE.md) | the Synapse takeover: the mapping, the steps, the runbook |
| [docs/SWITCHOVER.md](docs/SWITCHOVER.md) | flipping a live `matrix.example.org` from Synapse to Lattice on one host: phases, the Caddy line to change, and the two kinds of rollback |
| [docs/coverage.md](docs/coverage.md), [docs/spec-coverage.md](docs/spec-coverage.md) | endpoint-by-endpoint coverage against the specification index |
| [docs/ARCHIVE-2026-12.md](docs/ARCHIVE-2026-12.md) | the frozen working history: day-by-day handovers, release notes v0.2.18 → v0.2.43, the old red tables |
| [docs/STEPS-LOG.md](docs/STEPS-LOG.md) | how the first 26 steps were built |

---

## Development

```bash
go build ./... && go vet ./... && gofmt -s -l .
go test ./tests/...            # 506 tests: unit, compat (real HTTP), federation (a two-server cluster)
make complement-image          # the image the upstream suite runs
make lint                      # golangci-lint 2.15.0
```

Tests are the currency here. A fix is not done when the code compiles but when an
assertion was **seen failing before the change and green after it**, and the reason goes
above the assertion rather than a loosened expectation. Where a behaviour cannot be
proven from this repository, the file says so instead of implying it.
