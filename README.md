<p align="center">
  <img src="assets/lattice-banner.svg" alt="Lattice — a tiny Matrix homeserver written in Go" width="100%">
</p>

# Lattice

[![tests](https://img.shields.io/github/actions/workflow/status/enimatek-nl/lattice/ci.yml?branch=main&event=push&job=tests&label=tests)](https://github.com/enimatek-nl/lattice/actions/workflows/ci.yml?query=branch%3Amain+event%3Apush)
[![security](https://img.shields.io/github/actions/workflow/status/enimatek-nl/lattice/ci.yml?branch=main&event=push&job=security&label=security)](https://github.com/enimatek-nl/lattice/actions/workflows/ci.yml?query=branch%3Amain+event%3Apush)
[![race](https://img.shields.io/github/actions/workflow/status/enimatek-nl/lattice/ci.yml?branch=main&event=push&job=race&label=race)](https://github.com/enimatek-nl/lattice/actions/workflows/ci.yml?query=branch%3Amain+event%3Apush)
[![fuzz](https://img.shields.io/github/actions/workflow/status/enimatek-nl/lattice/ci.yml?branch=main&event=push&job=fuzz&label=fuzz)](https://github.com/enimatek-nl/lattice/actions/workflows/ci.yml?query=branch%3Amain+event%3Apush)
[![complement](https://img.shields.io/github/actions/workflow/status/enimatek-nl/lattice/ci.yml?branch=main&event=push&job=complement&label=complement)](https://github.com/enimatek-nl/lattice/actions/workflows/ci.yml?query=branch%3Amain+event%3Apush)
[![image](https://img.shields.io/github/actions/workflow/status/enimatek-nl/lattice/image.yml?branch=main&label=image)](https://github.com/enimatek-nl/lattice/actions/workflows/image.yml)
[![release](https://img.shields.io/github/v/tag/enimatek-nl/lattice?label=release)](https://github.com/enimatek-nl/lattice/tags)

Lattice is a Matrix homeserver written in Go: **one binary, one SQLite file, no external services**.

- **Small to run.** No Redis, no PostgreSQL, no workers, no message bus — 44 flags and one file to back
  up.
- **Spec-first.** 180 of the 234 endpoints in the specification index are implemented, plus 59 routes
  clients ask for that the index does not name. Where the specification can be read, it is read.
- **Measured.** Every claim in this file is backed by a test in this repository or by a run against a
  real peer. Where something is only believed, it is written down as believed.

**Lattice is beta** software, for a homeserver you invite people to:

- It runs a household today — accounts, end-to-end encryption plumbing, federation, MatrixRTC calls,
  media, push notifications — and took over a live Synapse on 2026-12-06 without anyone logging in again.
- Releases are cut when there is something verified to ship, and each one says what it measured.

This does **not** mean:

- It is not ready for open registration. Device-key objects are stored without verifying their
  signatures, so an account can present keys it did not sign.
- It has no application services (so no bridges), no OIDC/SSO, no 3PIDs or email, no
  high-availability mode, no `/metrics`, and its backup-and-restore procedure has never been rehearsed.

## Requirements

To build: Go 1.26.12 or later. To run: nothing else — the database is embedded.

For a federating deployment you also need a domain name, a valid TLS certificate, and a well-known
entry or SRV record. For calls, a [LiveKit](https://livekit.io) SFU, which Lattice signs tokens for.
For push notifications, a push gateway (`matrix.org`'s works).

## Get started

```bash
git clone https://github.com/enimatek-nl/lattice && cd lattice
go build -o lattice ./cmd/server

./lattice -addr :8008 -server-name localhost
curl -s localhost:8008/_matrix/client/versions | head -c 120
```

Point any Matrix client at `http://localhost:8008`, or create an account from the command line:

```bash
./lattice add-user alice -password 'correct horse battery staple' -db ./lattice.db -server-name localhost
```

Federation on a laptop needs a name a peer can reach:

```bash
./lattice -federation -server-name example.com -federation-advertise example.com:443
```

Docker images, Caddy config and systemd units are in [`deploy/`](deploy). `./lattice -h` lists every
flag, generated from the same table the server reads.

## Status

Measured on `main`, 2026-12-12.

| | |
| --- | --- |
| Version | `Lattice/0.2.59`, live on `matrix.example.org` since 2026-12-06, `NRestarts=0` |
| API surface | **231 routes**: 165 client, 10 media, 45 server-server and key distribution (registered only with `-federation`), 4 operator routes under `/_lattice/`, plus the well-known documents and the `_synapse/admin` shapes Element asks for |
| Flags | **43**, listed by `./lattice -h`, generated from the same table the server reads |
| Specification | `/versions` answers **v1.0 → v1.11** plus 11 unstable flags; the MSC4143 and MSC4195 flags appear only when calling is configured |
| Room versions | **1–12**, new rooms default to **11** — so derived event ids are hashed, verified, sent and read |
| Own tests | **597 tests** and **12 fuzz targets** (`go test ./tests/... ./internal/...`), 2 skipped with their reason above the skip |
| Upstream suite | Complement `e3fcff1`, run on `main` 2026-12-12: client API **92 green / 0 red / 2 skipped of 94 asked**, federation **78 green / 0 red of 78 asked**. What a full run does not ask is named in the two block lists (14 client, 13 federation), and no red has ever appeared outside one ([docs/COMPLEMENT.md](docs/COMPLEMENT.md)) |
| Maturity | beta, invite-only — see the two lists above |

## What works

"Works" means built, tested here, and — where a peer is needed — seen by a peer.

| Domain | Notes |
| --- | --- |
| Accounts and sessions | Registration (open, token-gated, or off), login/refresh/logout, devices, deactivate, `set-admin`, rate limiting per device and per address |
| Rooms and state | Create/join/leave/invite/knock/ban/kick, aliases, tags, power levels, room versions 1–12, redactions, state resolution over the graph |
| Reading a room | `/messages`, `/context`, `/relations`, `/search`, `/event`, `/hierarchy`, `/timestamp_to_event` |
| Late joiners | The state a join hands over **and the past**: a page that runs out locally asks a peer over `/backfill` |
| Sync | v2 `/sync` with filters, lazy loading and room summaries; sliding sync `/v4/sync` with acknowledged long-polls |
| Presence | Derived from activity on Synapse's clock (online 60 s, unavailable 5 min), streamed in `/sync` to the people who share a room — the reader themself included — and told to peers as `m.presence`: a server arriving late is handed who is there, a peer that goes quiet is repeated at 25 min and forgotten at 30. A `presence` section of a filter is accepted and ignored: nobody can ask for less of it yet |
| Reads and receipts | Keyed by room, user, type **and thread**; `/read-markers`, fully-read markers |
| Typing | `PUT /typing` both ways, and the indicator ends on its own: a sweep writes the lapse and wakes the open long-polls, so a name does not sit "typing" until the client reloads |
| Notifications | Specification default push rules, overrides and conditions, pushers, real `notify` requests with retries and a worker per gateway; MSC4028's encrypted-event rule (off until a client asks) lets a client judge mentions in encrypted rooms |
| Encryption plumbing | `/keys/upload·query·claim`, one-time and fallback keys, cross-signing with self-signature checks, server-side key backup, `/send-to-device`, device-list announcements |
| Federation | Signed `X-Matrix` both ways, per-destination queues with backoff, joins/leaves/knocks, state v1/v2/v3, key sharing, federated media, server keys with rotation |
| Calls (MatrixRTC) | LiveKit behind three flags: MSC4143/MSC4195 tokens, slot naming that matches the SFU, a reconciler that cannot seat someone twice, MSC4140 delayed events |
| Media | Upload, download, thumbnails, remote media through the local server, bytes on the filesystem under `-media-path`, streaming both ways |
| URL previews | A page's Open Graph — or `oEmbed`, mapped as Synapse maps it — answered from the page itself, its picture re-hosted here, `cache_age` as its lifetime. **Off until `-url-previews`**, and then only for a signed-in caller: non-public addresses are refused at the dial (CGNAT and unique-local included), and a consent wall or an error page yields no card |
| Operators | `add-user · remove-user · users · set-admin · import-synapse · media-unspool · federation-drop`, a federation queue readable per destination (attempts, next try, last error) that also stops retrying what it dropped, a legacy-usage ledger, start-time repairs |
| Migration from Synapse | `lattice import-synapse` carries accounts, passwords, devices, keys, cross-signing, account data, SSSS, key backup, push rules, pushers, filters, live sessions, rooms, media and history — built and measured, not yet certified ([docs/MIGRATE.md](docs/MIGRATE.md)) |

## What is missing

| Domain | Word |
| --- | --- |
| Application services | Absent, so **no bridges** |
| OIDC / SSO | Absent. Passwords and tokens only |
| 3PIDs and email | Absent: no verification, no password reset by email |
| Device-key signatures | Stored, **not verified** — the one gate between beta and open registration |
| Threads | Relations, per-thread counts and thread receipts work; MSC3856 bundling and thread pagination do not |
| Ignored users | Not honoured where history is read: `/messages`, `/context`, `/search` and `/relations` still show what an ignored person wrote |
| Search | Substring, with correct AND-ing and paging; no stemming, no real ranking |
| Partial-state joins | `omit_members` is honoured when a peer asks; this server never asks, so a big room still pulls its whole member list |
| Observability | Logs only. No metrics, no tracing, no HA |

Read [docs/PLAN.md](docs/PLAN.md) for the order and the reasoning, [docs/TODO.md](docs/TODO.md) for the
open items with what will prove each one.

## Testing

Five jobs run on every push, and each publishes its report on the run's page.

| Job | Asks |
| --- | --- |
| `tests` | `go vet`, `gofmt -s`, `golangci-lint 2.15.0`, and 597 tests: unit, compat over real HTTP, and a two-server federation cluster |
| `race` | The same suites under `-race` — the one bug class you cannot see by reading |
| `fuzz` | Every fuzz target once, 20 s each (90 s weekly). Over 153 million inputs so far, three real bugs refused: an empty event id in `auth_events`, a peer's declared media type carrying a header line into our own response, and a sliding-sync page past the end of a shrinking list answering with a room nobody asked for |
| `security` | `govulncheck`, `gitleaks`, `gosec` — see below |
| `complement` | The upstream Matrix suite, advisory on `main` and blocking on demand |

A finding is minimised and committed to `testdata/fuzz/<target>/`, so `go test` replays it on every push
forever for one call. Expensive rounds — the full Complement run, a long fuzz search — run on
`workflow_dispatch`, the same cost decision rather than a hidden one.

A fix is not done when it compiles, but when an assertion was **seen failing before the change and green
after it**, with the reason written above the assertion instead of a loosened expectation.

## Security

`deploy/ci/security-scan.sh` runs three tools that are not tests, and reports them beside the others.

| Tool | Question | Measured |
| --- | --- | --- |
| `govulncheck` | A published CVE in a library this code can reach | 0, over 27 modules. Its first run was red and right: CVE-2026-97054 (an `MaxBytesReader` panic in HTTP/1 servers) was reachable — through CI's own toolchain, not the shipped binary, which is built with go1.26.12 |
| `gitleaks` | A credential in what we publish | 0, scanning `git archive HEAD`; the shapes it looks for are named in `.gitleaks.toml` |
| `gosec` | A dangerous Go pattern | 45 findings triaged to 0; the two real ones were log injection from peer-chosen values and `0o755` on a directory holding password hashes |

The gap none of these tools can close is **access control**: whether user B can read user A's room
through an endpoint nobody thought to test. That suite is the next piece of work
(`SEC-2` in [docs/TODO.md](docs/TODO.md)).

## Unstable prefixes and legacy dialects

Matrix ships features as prefixed unstable names, and clients keep sending the older dialect long after
a stable name exists. Lattice neither pretends to be pure nor hides what it accepts.

1. Every non-specification dialect it reads is a row in [docs/LEGACY.md](docs/LEGACY.md), held as data in
   `internal/service/legacy.go` and served to administrators at `GET /_lattice/legacy`. Today: six rows.
2. Each row names code that exists and an exit someone can act on. `tests/unit/legacy_test.go` fails when
   a row points at code that is gone, so the ledger cannot drift from the source.
3. Anything countable is counted, and a missing counter is reported as `-1` ("nobody looks"), never as
   zero.
4. What is deliberately **refused** is a list too, so a client knocking on one of those doors can be
   pointed at a sentence instead of a 404.
5. Dropping a dialect is a procedure: stop accepting, watch the counter over real use, delete code and
   row, and record which release did it.

## Documentation

| File | What it is |
| --- | --- |
| [docs/PLAN.md](docs/PLAN.md) | The direction: every domain — built, next, later, not carried |
| [docs/TODO.md](docs/TODO.md) | The open work, one line per item, with what proves it |
| [docs/FINDINGS.md](docs/FINDINGS.md) | Append-only evidence log: what was measured and the rule it left behind |
| [docs/LEGACY.md](docs/LEGACY.md) | Dialects we read that are not the specification, each with its exit |
| [docs/COMPLEMENT.md](docs/COMPLEMENT.md) | The upstream suite: how to run it, the tallies, what each red name waits on |
| [docs/RTC-PLAN.md](docs/RTC-PLAN.md) | Calling and LiveKit in depth |
| [docs/IMPORT-PLAN.md](docs/IMPORT-PLAN.md), [docs/MIGRATE.md](docs/MIGRATE.md) | The Synapse takeover: mapping, steps, runbook |
| [docs/SWITCHOVER.md](docs/SWITCHOVER.md) | Flipping a live server from Synapse to Lattice: phases and the two kinds of rollback |
| [docs/coverage.md](docs/coverage.md), [docs/spec-coverage.md](docs/spec-coverage.md) | Endpoint-by-endpoint coverage against the specification index |
| [docs/ARCHIVE-2026-12.md](docs/ARCHIVE-2026-12.md) | Frozen working history: handovers and release notes v0.2.18 → v0.2.43 |

## Contributing

```bash
go build ./... && go vet ./... && gofmt -s -l .
go test ./tests/... ./internal/...
make lint                # golangci-lint 2.15.0
make complement-image    # the image the upstream suite runs
```

The issue list lives in [docs/TODO.md](docs/TODO.md) rather than in GitHub Issues: every item carries the
proof that will close it. Anything a maintainer would otherwise have to remember is written down in
`docs/`, because a homeserver whose behaviour only one person remembers is a homeserver nobody else can
run.
