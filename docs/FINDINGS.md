# Findings, gotchas and decisions not to re-derive

Operational knowledge: what a future session must not re-derive, what needs a human or a network
rather than a code step, what is deferred on purpose, the commands, and the house rules for this
repository. Step-by-step findings live in [STEPS-LOG.md](STEPS-LOG.md).

## Typing is a state, not a queue: 158 statements about people who stopped a day ago (measured 2026-12-13)

"Hanging typing indicators again" - and the first measurement said the server is right: a throwaway
pair in a fresh room, one typing with `timeout: 3000`, the other syncing, got
`{"typing": true, "user_ids": ["@typrov1:…"]}` and then, after the timeout,
`{"typing": false, "user_ids": []}`. The take-back still works (it has since v0.2.55) and the table
held nothing lapsed-but-set.

Two other measurements explained the rest, and one of them found a defect.

**The typer was really typing.** `@pico` renews its typing state about every fourteen seconds, so its
indicator is not stuck: the courier's typing heartbeat (pi-courier issue #363) keeps the board alive
while a turn runs - a build or a test that produces no events would otherwise let the indicator lapse
after ten seconds and leave the room wondering whether the bot died. It stops at turn end and a hard
cap of thirty minutes releases a room whose turn never came. So: a name under "is typing" next to a
bot that has been given work is the design saying "still busy". Not a Lattice bug, and worth knowing
before the next report costs an investigation.

**The queue held 158 typing EDUs for one room, addressed to a peer that had not answered for a day,
the oldest 23 hours old.** Typing was queued with no identity at all - the old comment argued that
"the same statement twice is the same statement" - which is true of the delivery and false of the
queue: a renewal is a new statement about the same subject, and a destination that cannot be reached
collects every one of them. When that peer returns, it receives 158 messages each saying *right now*
somebody is typing, in one burst. That is how a server that queues faithfully hands out phantom
typing indicators, and it is the same class of mistake as delivering a state after its moment: a late
typing statement is not old news, it is a false one.

Two rules, both small:

* **a statement replaces the one that waits.** Typing is queued with the identity
  `typing:<roomID>:<userID>` per destination through `OutboxRepo.Replace`, which updates payload and
  time on the existing row. The queue holds the last word, not every word - and a stop therefore
  overtakes the starts that came before it rather than queueing behind them.
* **a statement older than its own meaning is not delivered.** `TypingStatementLifetime` is one
  minute - the longest lifetime a client may ask for is thirty seconds - and `flushDestination` prunes
  what is older before it packs anything, naming the number in the log. Rolled out, this pass alone
  removes the 158.

**The trap that made the first version wrong: an item born without a time.** `queueForPeers` is what
stamps `created_ts` on the way into the outbox; the statement path called `Replace` directly and so
wrote rows with `created_ts = 0`, which every age rule reads as *infinitely old* - the fresh statement
was pruned the moment it was queued, and the peer was told nothing at all. The stamping is now
`stampOutboxItems`, used by both paths, and the rule is worth keeping: **an item that enters the queue
without a time is, to everything that reads ages later, ancient.**

Both halves pinned in `tests/federation/typingqueue_test.go` and seen red first: three renewals
leaving three statements, "saying somebody stopped left 4 typing statement(s), want one", and - with
the prune disabled - "two.example was told @alice is typing from a statement written three minutes
earlier".

## Mentions in encrypted rooms: one rule, two names, and the precedence that makes a mute a mute (built 2026-12-12)

"Mentions & keywords" is greyed out in a settings screen with the words *your home server does not
support this option in encrypted rooms*, and a mention in such a room sends no push. The screen is not
being coy: it is looking for a push rule with a particular id, and the server does not have one.

**The rule is MSC4028** (`.m.rule.encrypted_event`): an **override** rule that matches every
`m.room.encrypted` event and notifies, placed "just after `.m.rule.master`", whose only job is to hand
the event to the client so the client can decrypt it and re-run the rules. A homeserver cannot know
whether an encrypted message mentions the person it was encrypted for - the mention is inside the
ciphertext - and a room set to "mentions only" silences the underride that would otherwise push
encrypted messages, so nothing arrives and nothing can be judged.

**What was measured before building any of it.** `GET /_matrix/client/v3/pushrules` on a fresh account
of the live server carries every other default of v1.11 (twelve override rules, the content rule, the
underrides) and no encrypted-event rule. And the "did the switch break it?" question answered itself:
`msc4028_push_encrypted_events` is absent from the retired Synapse's `homeserver.yaml`, and Synapse
defaults it to **off** - so the option was unavailable here under Synapse too. Also measured over the
GitHub API: `matrix-js-sdk`'s `pushprocessor.ts` does not mention 4028 at all, so on Element *Web* the
gate is not there; what changes for Web is the outcome, not the menu.

**Two names, one switch.** Synapse shipped the rule while the MSC was open, under
`.org.matrix.msc4028.encrypted_event`, `default: true`, `default_enabled: false`
(`rust/src/push/base_rules.rs`, PR 16361), and today's settings screens ask for *that* name. The MSC's
own name is `.m.rule.encrypted_event`. Both are seeded, and `SetPushRuleEnabled` moves them together -
because evaluation stops at the first rule that matches, a lone enabled twin would keep pushing every
encrypted event after a person had just switched the rule off. The names are not a choice somebody
made; they are one proposal's stable name and the unstable name that got deployed first.

**Seeded switched off, on purpose.** The rule is a `notify` on every encrypted event, and every `notify`
writes a notification row - so left on by the server it would turn every encrypted message in every
encrypted room into an unread notification. The counts a client shows are built from the rules this
server was able to read, and "everything in an encrypted room is news" is a claim about our own eyes,
not a setting anybody asked for. Same class as the `unread_notifications` finding of v0.2.56: a number
you send is a sentence, including a number you did not mean to send. A client that wants the mentions
setting turns it on, which is what Synapse's own default does.

**The change that mattered was not the rule.** The MSC leans on one sentence of the specification -
user-defined rules are evaluated before server defaults, `.m.rule.master` above everything - and this
server did not do it. `push.OrderRules` grouped by kind and left the rest to the row order, and a rule a
client writes lands at the same stored position with a later row id, so it sorted *after* the defaults.
That meant a room muted by hand - which is exactly the shape the MSC names: an override rule whose id
is the room, with an empty action list - lost to `.m.rule.is_user_mention` and friends. Building
MSC4028 on top of that would have pushed encrypted events into rooms whose owner had explicitly asked
for silence. Mutation proof of the pin: with the partition removed, the compat test reports *"a room the
person muted by hand still pushed"*.

Why the two settings do not collide: **mentions-only is a room-kind rule, a mute is an override rule**.
One override rule above every server default and below the account's own rules therefore wakes the
client for the first and stays quiet for the second. `TestAMutedRoomStaysSilentWhileTheClientDecides`
drives both rooms and both cases.

**Condition shape, and the audit that keeps it honest.** The MSC asks for `event_property_is` on `type`;
the rule is seeded as the `event_match` with `pattern: m.room.encrypted` that shipped servers have been
handing clients for years. The drift audit (`TestPublishedDefaultRulesAreTheSpecificationsDefinitions`)
would otherwise have flagged both ids as "not in the specification's ruleset", so they are recorded in
`msc4028RuleDefinitions` next to the v1.11 list - checked against something, not excused.

`DefaultRulesVersion` went 5 to 6, so the start-time repair brings the rows to accounts that already
exist - including imported ones - while leaving what a person switched off switched off (pinned by
`TestAnAccountWrittenBeforeTheEncryptedEventRuleIsGivenIt`). Not released: the bundling rule keeps it on
main until the next cut.

## URL previews: what a page says, what a wall says, and where a guard has to sit (measured 2026-12-10)

`GET /_matrix/media/v3/preview_url` had been announced in this README as "answers, the oEmbed half
does not". It answered nothing: the handler was a stub returning `M_NOT_IMPLEMENTED`. The correction is
worth recording because the claim was *generous in the direction that hides work*, and because the
oEmbed half it promised is not in the specification at all - `grep oembed` over the Client-Server API
returns nothing, while Synapse has `synapse/media/oembed.py` and 15 related files. So: the specification
defines an endpoint with a 200 and a 429, and everything interesting is a server's own decision.

Four things the build settled, three of them by measurement rather than by opinion.

**A preview guard has to sit below the resolver.** The URL is the user's choice, so the question is not
"does this URL look internal" but "will this process open a socket to an internal address". A check on
the parsed URL is waved through by a DNS record that answers `example.org` with `169.254.169.254`;
`net.Dialer.Control` receives the address after resolution and is the only hook where that is visible,
so that is where the rule lives, and each redirect hop is checked because each hop dials again. Two
ranges Go itself calls public are refused by name: carrier-grade NAT `100.64.0.0/10` and IPv6
unique-local `fc00::/7`, both inside somebody's network by definition.

**Measured what happens without it**, by deleting the check in a throwaway copy of the tree: the same
preview request that the policy had refused with `M_INVALID_PARAM` came back `200` and read this
server's own API as a preview of itself. The guard is not decoration, and the demonstration is the
reason the flag `-url-preview-allow-private` is named to be uncomfortable rather than short.

**A consent wall and an error page are not previews.** Taken from asaroton's `url_preview.rs` and worth
the rule: a page on another host whose address names where to send the visitor back to is a gate, and a
firewall's 406 has a title too. Answering either with what it says puts a card about a wall under the
article's name, which is worse than no card - so both answer an empty object, which the specification
permits, with the reason in the log.

**Two silent parser bugs, found because the test was written red first.** The self-description of a page
is read with `golang.org/x/net/html`, and the first version of the loop was wrong twice in the same
direction - it found *nothing* and raised *no error*, which is how a preview feature appears broken
rather than broken. First, `for tokenizer.Next() == StartTagToken` ends at the first non-tag token,
which on a real page is the newline after `<html>`: every tag after that is unread. Second,
`<meta property="og:title" content="…" />` - how most of the web writes an empty element - is reported
as `SelfClosingTagToken`, not `StartTagToken`, so reading only start tags reads a head full of metadata
and returns an empty document. Both are pinned by `TestBothSpellingsOfAnEmptyElementAreRead`, and the
walk now hands every tag over a fully drained attribute map, so the tokenizer cannot be left mid-tag by
a future branch.

A rule this file did not have and now does: **an empty result is a suspicious result**. Anything that
parses, matches or filters and comes back empty on input that plainly contains something is treated as a
failure of the reader until proven otherwise - the code almost never reports "I understood nothing".

## The security sweep of 2026-12-10: what the tools said, and the four decisions they forced

Three tools were run against the tree and are now in CI on every push (`deploy/ci/security-scan.sh`,
reported beside the tests and fuzz tables):

* **`govulncheck` v1.11.0** — 0 vulnerabilities reachable from our code, over a graph of **27 modules**.
  One module advisory existed (`GO-2026-5932`: `golang.org/x/crypto/openpgp` is unmaintained and unsafe
  by design); we import `x/crypto/bcrypt` only, and `go list -deps | grep -c openpgp` answered **0**.
  `x/crypto` was raised to v0.61.0 anyway, because an advisory costs nothing to remove. Note what the
  tool is for: it resolves *symbols*, so "vulnerable package present" and "vulnerable function
  reachable" are different claims and only the second one is ours to act on.
* **`gitleaks` v8.30.1** — 0 credentials in the published tree. Two findings came out of the run itself:
  **the default rules are unusable here** (71 hits on the working tree, all fixtures — a homeserver's
  tests must hold things shaped like tokens to test that the server refuses them), so `.gitleaks.toml`
  turns them off and names the credential shapes that would be a leak *here*: `syt_` access tokens, JWTs,
  LiveKit key-and-secret pairs, bcrypt hashes, private-key blocks, cloud and GitHub tokens. A credential
  shaped like none of those is not caught, and the file says so rather than implying otherwise.
  The second finding is about scope: a directory scan sweeps `.git/` internals and this machine's
  untracked 25 MB chat transcript, so the check now scans **`git archive HEAD`** — exactly what a
  checkout and a release contain. That makes the claim precise ("nothing we publish holds a
  credential") and makes it impossible for a local run to upload a transcript into a security artifact.
  A history scan was run once as an audit: 11 findings across 570 commits, **none of them a credential**
  — four were the LiveKit *key id* (the public half, 15 characters) in a runbook, two docs and a
  fixture, and the redaction pass of 2026-12-07 already removed those from the tree.
* **`gosec` v2.30.0** — 45 findings at the start, **0 after triage**. What was real and is fixed:
  **log injection** (two sites logged a peer-chosen path, origin and error message; a `\n` in a media id
  is a new journald entry carrying this server's program name), now behind `matrix.LogSafe` and pinned by
  `tests/unit/logsafe_test.go`; and **directory and file permissions** (`0o755` → `0o700` for the content
  store, `0o644` → `0o600` for generated output) in a directory that holds password hashes and tokens.
  What was triaged rather than changed: 8 "SQL concatenation" hits are all in `internal/synapseimport`
  and a test fixture, where the interpolated text is this package's own column constants and the mxids go
  as bound parameters against a source opened `mode=ro` — each got a `#nosec` *with the reason on the
  line*, not a blanket suppression; `G115` (21× the uint64 stream position into an int64 column, wrapping
  needs 9,2e18 events) and `G101` (2× a fake token in a fixture) are excluded in the script with the
  reason written beside the exclusion so it stays arguable.

Two things the run taught about the test suite, both worth more than the findings:

* **The gate caught a difference between CI's toolchain and production's, and it was a vulnerable one.**
  `govulncheck` on the runner reported **GO-2026-6859 / CVE-2026-97054** reachable - an HTTP/1 server that
  uses `MaxBytesReader` can panic when the automatic `"Connection: close"` races with a header the handler
  writes, and Lattice is an HTTP/1 server that wraps every upload body in `MaxBytesReader`. It was not a
  finding about our code at all: `go.mod` said `go 1.26.10` and `actions/setup-go` honours that exact
  patch, while the image is built from a `golang:1.26-alpine` base that had moved on. Measured from the
  deployed binary (`strings` on `/usr/local/bin/lattice` inside the published image reads
  `GOVERSION=go1.26.12`), **production was never affected** - the CI runner was the only place compiling
  against the unpatched runtime, and it stayed red until the number matched. Both places now name
  `1.26.12`: `go.mod` and `FROM golang:1.26.12-alpine`, because "1.26" is not an answer to "was the
  binary we ship built against the fixed runtime?".
* **`-race` was never in CI** (`make test` had it since the start). Running it found no data race and one
  broken assumption: `TestRateLimitShape` asserted that the *second* send into a burst-of-two bucket at
  5 tokens/second must be refused, which is a claim about the machine finishing three requests inside
  200 ms. Under `-race` the clock wins and the test failed with a 200. It now asks until refused, which
  is true on a fast machine and a slow one, and it replays the *refused* transaction id — replaying an
  accepted one would answer from the idempotency cache and watch nothing.
* **Time-based code needs an injected clock.** The limiter can only be tested against the wall clock, and
  that is the class of bug the test just had. Recorded as an open item rather than fixed in passing.

Finally, what no scanner here does and none will: **access control**. A homeserver's security is one
object-level-authorisation question asked 400 times, and the answer is a suite of two accounts and a
list of endpoints, written by a person. That is the largest remaining gap, larger than any of the tool
output above.

## A restart kills the process instead of stopping it: the shutdown budget is shorter than a sync long-poll (measured 2026-12-10, during the v0.2.59 rollout)

`podman-compose up -d --force-recreate lattice-enimatek` reported, on every rollout:

```
StopSignal SIGTERM failed to stop container lattice-enimatek in 10 seconds, resorting to SIGKILL
```

Both halves of the cause are in `cmd/server/main.go`, and they line up badly:

* `signal.NotifyContext(..., os.Interrupt, syscall.SIGTERM)` — the signal is caught, and the log says
  `shutting down`;
* `server.Shutdown(context.WithTimeout(context.Background(), 10*time.Second))` — and `Shutdown` waits
  for **active requests**. A `GET /sync?timeout=30000` is an active request for thirty seconds.

`Shutdown` does not cancel the contexts of the requests it is waiting for, and the servers here set no
`BaseContext`, so cancelling the application context reaches neither a long-poll nor a handler. Ten
seconds pass, podman's default stop timeout passes with them, and the process is killed. What that
actually costs: `stopPush`, `stopTyping`, `stopLiveKit`, `stopOutbox`, `stopDelayed`,
`stopMaintenance` and the database close never run. SQLite survives it — WAL is crash-safe, and
`integrity_check` on the copy taken right after says ok — so this is not corruption, it is a server
that has never once shut down cleanly, and every housekeeping loop is stopped by signal nine rather
than by being asked.

Two ways out, neither of them free, deliberately not taken mid-rollout:

* **give it time**: `stop_grace_period: 35s` in the inventory and a matching budget in the code. A
  restart then takes up to half a minute, and everything is asked politely. Cheap, no behaviour change
  for clients.
* **make cancellation reach the long polls**: `server.BaseContext = ctx`, so a request's context is
  cancelled when the process is asked to stop and the thirty-second waits end at once. Honest, but it
  also aborts queries that were midway and would otherwise have answered, so a shutdown hands out
  errors where waiting hands out results — and a `/sync` that returns an error at the wrong moment is
  exactly the kind of thing users notice.

Worth knowing before either is chosen: `stop_grace_period` is per container, so it belongs in the
inventory file beside the service, not in a runbook.

## A sliding-sync page past the end of a shrinking list answered with the last room (found by fuzzing, fixed 2026-12-10)

`slidingRangeBounds` puts the window a client asked for against the rooms it has, and it did that with
`min(range_[0], total-1), min(range_[1], total-1)`. Both ends clamped is right for a window that starts
inside the list and runs off it, and wrong for one that starts past it: `range: [10,12]` over five rooms
became `4..4`, so the response carried **the room at index 4** - a room the client did not ask for,
delivered as the new page. A client that pages forward while the list shrinks under it (a leave, a
filter change, a room the user was kicked from) hits this constantly, and what it sees is a duplicate
room landing at the bottom of its list.

The rule now written into the function: a window that begins at or past the end selects nothing, which
is what the empty answer already looked like for an empty list (`0, -1`, and the caller loops
`for i := from; i <= to`).

Worth noting where this came from. Nothing about it is a crash, and no hand-written test wrote
`range: [10, 12]` over five rooms, because a person writing a test about windows writes ones that
fit. The seed that found it was the third line of a fuzz target, typed as the obvious nasty case: *what
if the client pages past a list that shrank?*

## A peer's media answer could write a line into our response header - found by fuzzing, fixed at the boundary (measured 2026-12-10)

`FuzzAPeersMediaAnswerStaysAValue` handed `splitMediaMultipart` a peer's media answer whose JSON
first part declared `{"media_type":"text/plain\r\nX-Hostile: 1"}`. That string is what
`RemoteMedia` stores in `persist.Media.ContentType`, and `internal/api/media.go` writes
`w.Header().Set("Content-Type", media.ContentType)` for every client that asks for that cached
content afterwards. A peer's words, in our header, on repeat.

What Go actually does with such a value was measured rather than assumed, because the two candidate
answers lead to very different severities: it is **not** response splitting. Go writes
`Content-Type: text/plain  X-Hostile: 1` - the CR and LF become spaces, so no second header line
appears - while a NUL passes through unchanged. So the damage is a header that carries peer text and
is not a valid media type (clients then fall back to guessing about the content), not a request
smuggled past a proxy.

The fix is at the boundary, in the one function that reads the answer:

* `peerMediaType` keeps a declared type only while it holds no control character at all; a type that
  cannot be trusted counts as not declared, so the type comes from the content part's own header and
  finally `application/octet-stream`.
* `peerName` strips the control characters instead of dropping the name - the name is what a client
  offers as a save name, and losing it over one byte is a worse outcome than cleaning it.
* the non-multipart leniency (a peer answering with plain media, no multipart at all) now refuses an
  unusable type instead of passing it through, and still passes `image/png` through unchanged.

Two details worth keeping, both measured:

* **the bytes have to arrive as JSON escapes.** JSON forbids a literal control character inside a
  string, and Lattice's parser refuses one (`invalid character '\r' in string`). It was my own test
  that first wrote the raw CR and got refused - the strictness is correct, and `\r\n` in the document
  is what becomes the real thing.
* **a refusal must return nothing.** The target asserts that when `splitMediaMultipart` errors it
  hands back no type, no name and no body, so a caller can never read "the peer answered nothing"
  as "the peer answered with empty content". The first hostile seed stayed green for exactly this
  reason: the answer had no second part, was refused, and leaked nothing.

Pinned by `TestAMediaTypeThatSpeaksAsAHeaderIsNotPassedOn` and
`TestAMediaTypeOfNothingUsableIsARefusal`, each seen red against the code before the fix.

## What names an event, per room version - checked field by field against Synapse's own tables (measured 2026-12-09)

A fuzz target aimed at event identity claimed a collision: at room version 9 an event and a copy with
`redacts` changed had the *same* id, and at version 11 so did one with `origin` changed. Both are
correct, and the only way to know that was to read the peer's code instead of arguing from memory.
Synapse (`synapse/crypto/event_signing.py`) computes the reference hash as `prune_event(event)` - the
version's redacted form - then drops `signatures`, `age_ts` and `unsigned` and hashes the canonical
bytes. Lattice does the same thing: `ReferenceHash = hashWithout(Redact(asPublished(event, version)),
"signatures", "unsigned")`. So an event is named by exactly the fields its version's redaction keeps.

What that settles for the fields people argue about:

* **`redacts`** is not in the redacted form below room version 12, so it never takes part in an id
  there. From version 12 it lives *inside* `content`, where the content filter of `m.room.redaction`
  keeps it - which is what `contentKeysV11[matrix.TypeRedaction] = {"redacts"}` already does, and what
  Synapse's Rust redaction rules do too (`add_content_field(redaction_field::REDACTS)`).
* **`origin` and `prev_state`** leave the event, and with it the id, from version 11 on; versions 1
  through 10 still protect them.
* **`event_id`** is removed before hashing from version 3 on (`asPublished`), which is the same rule
  that forbids an `event_id` inside a room v11 invite (the federation fix of 2026-12-05).

The fuzz target states the contract in both directions, which is the part worth keeping: changing a
field the version keeps must move the id, and changing one the version drops must not. The second half
is why a signature survives a redaction. A target asserting only the first half calls correct code a
collision - the mistake to remember is that "two documents, two hashes" is not the invariant; "the
hash covers the redacted form" is.

Two surfaces are covered from today, both clean: event identity (name stable, sign then verify,
redaction reaching a fixed point, an absent `content_hash` never verifying) over **37,5 million**
inputs, and the push-rule matcher (the same rule and event answer the same way twice, matching
finishes inside a second) over **32,0 million**.

## A 21 MB build binary sat in the published tree since the first commit; the blob stays, the tree does not (measured and cleaned 2026-12-09)

`.complement-build/lattice` - 21 868 706 bytes of statically linked server, plus its revision stamp -
was tracked and published. It came in with the repository's **first** commit (`51e6a57`, 2026-11-09),
which swept an agent working directory in alongside it; `.agent-work/` was removed later and this was
the part nobody noticed for a month. My first guess was my own `git add -A` during a Complement
hand-run, and checking was cheap and wrong-me: one commit in all of history ever touched the path.

Nothing reads it. `grep` across the scripts, `Makefile`, `docs/` and `.github/` returns zero
references, because the Complement image is built from source by the Dockerfile and by the workflow.
So its whole cost was clone size and one surprise.

Two decisions, recorded so neither is re-litigated:

* **the tree**: `git rm -r --cached`, deleted locally, and `.gitignore` now ignores
  `/.complement-build/` *and* any compiled binary at the root (`/lattice`, `/lattice-*`) - the
  general rule rather than the one directory, because the class is "whatever a build left behind".
* **the history**: left alone, on the operator's word. One blob, once, no secrets and no private
  names in it - it is a build of exactly this published source. Removing it means `git filter-repo`,
  a force-push, **59 tags with new ids** and 415 rewritten commits, which ages every clone and every
  document that cites a commit sha. That is the same reasoning as `docs/REDACTION.md`'s rule about
  the old names, applied to size instead of to names.

The habit this buys: read `git status` before `git add -A`, and treat a binary appearing in the status
list as a question rather than as content.

## A fuzz target earns its keep on the invariant, not on the crash (built 2026-12-09)

The suite was 541 hand-written test functions and **zero** fuzz targets - every one of them a shape a
well-behaved peer sends. Eight targets later (`Fuzz…` in `internal/matrix`, `internal/service` and
`tests/unit`), the round was ~19 million inputs and it earned one real finding and three lessons.

**The finding.** `{"auth_events":[""]}` - an empty string in an id list - was handed to every caller
of `idsOfPDUList`, and there are about twenty: the auth chain walk, the graph, `topoPosition`, the
forward extremities, the missing-parent queue. An empty id is not an unknown event: it is looked up,
missed, and then reported as *a parent this server has never seen*, which no backfill can fill because
there is no id to ask a peer about. Fixed in two places, deliberately both: `applyIncomingPDU` refuses
such an event with the field named, and the reader drops the entry for the paths that read a document
without judging it (the prototypes a join or a knock is built from). The minimised input is committed
at `internal/service/testdata/fuzz/FuzzPDUFieldReadersRefuseWhatTheyCannotRead/peer-cites-an-empty-id`
and `go test` replays it on every push, which is the whole economy of this: the search is expensive,
its findings are not.

**Three reds that were mine, each a trap for the next target.**

* *Two names that are one name.* A document with a key twice holds one key and the **last** value wins,
  decided by `encoding/json` before this server sees it. "The same document typed in another key order"
  therefore has to require two different names, or the target is red on JSON's own rule.
* *A name that is not valid UTF-8 is one name too.* `` and `¥` both arrive as the replacement
  character, so a target that splices raw bytes between two quotes is comparing one document with
  itself. Escape the names as a client's JSON does, then skip the pairs that collapse on the way in.
* **`ed25519.GenerateKey` has ignored its `rand` argument since Go 1.20.** Seeding it per input is a
  superstition; my second key pair came from `len(mutation)` and the first from `len(objectRaw)`, both
  2, so one signature "verified two different keys". Make the pairs once, and compare them when the
  property depends on them differing.

The rule these three add up to: the invariant has to be the property the **code** owes. A reader may
return a string with spaces in it (`storedIDsOf` was flagged for that by a target of mine and was not
wrong); if the property belongs to a writer, test the writer.

**What the clean half says.** The content path refused everything the fuzzer could name (`..` in six
spellings, nul bytes, names that are only separators, 1.27 million inputs): a row may name content, it
may not name a file, and `File.path` holds that line. The canonical form is a fixed point over 1.9
million documents and does not care in which order their keys were typed. A signature proved exactly
the bytes it was made over: not another key, not one added field. Push-rule matching finished inside
its budget. Those are not proofs, they are coverage bought cheaply - and they are the coverage the
hand-written suite structurally cannot have, because hand-written cases are written from the shapes we
already knew.

**Process, once.** Undoing an experiment with `git checkout <file>` throws away the *uncommitted* work
in that file, which is how I lost this fix ten seconds after writing it. Copy the file aside first.

## A timeline window holds what its reader may see, because `limited` is the word that reloads a room (measured 2026-12-08)

A person's own session, their own filter, their own room. Their filter (`filter=3`) is
`{"room":{"state":{"lazy_load_members":true},"timeline":{"unread_thread_notifications":true}}}` - no
timeline `limit`, so our default of ten applies - and the sync carries
`org.matrix.msc4222.use_state_after=true`, which we ignore (TODO CL-3).

What a client makes of the flag is not interpretation, it is a handful of lines of `sync.ts`:

```ts
} else if (joinObj.timeline.limited) {
    let limited = true;
    for (let i = timelineEvents.length - 1; i >= 0; i--) {
        if (room.getTimelineForEvent(timelineEvents[i].getId()!)) { limited = false; break; }
    }
    if (limited) { room.resetLiveTimeline(…); client.resetNotifTimelineSet(); }
```

So `limited` means "hole", and the only rescue is the client recognising an event it was handed. Its
own comment names the case that matters - *"particularly important in the case that we already have
all of the events in the timeline"* - and a just-sent reaction is exactly the event a client cannot
recognise yet: its local copy still carries a `~` id and matches later through
`unsigned.transaction_id`.

Two things about our window were wrong, and both are ours:

* the count of "what lies beyond the window" was the room's `TimelineCount(since)` - every event -
  taken against a window already narrowed by the reader's ignore list, the MSC2675 gate and the
  filter's own types. Filtering therefore *created* holes. Smallest form, now a test: three messages
  from an ignored sender produced `"events":[],"limited":true` - an empty timeline calling itself
  incomplete, `prev_batch` pointing at the newest of the three it withheld.
* the window was filled before filtering, so events a reader may never see consumed it: five from an
  ignored sender plus two of his own, asked with `limit=2`, returned his two and still said
  `limited: true`.

The rule now: read `limit + 50` rows, apply the reader's filters, count *that*, hand over the newest
`limit` and leave the rest behind `prev_batch`. `limited` is raised when the page itself ran out or
when more visible events exist than the window holds. Synapse has always done the equivalent by
applying filters inside its `SELECT`; this is our shape of the same rule, and the gap half of the old
helper survives: a delivered event naming a parent this server never got is incomplete whatever the
count says.

What this does **not** claim: a busy room that writes more *visible* events than the window still
raises the flag, and a client holding none of the delivered events still rebuilds. That is shared with
Synapse, and what made it costly here was the rebuild's own path - it walks to `/context`, which we
served only under `/v3`, so `Room.refreshLiveTimeline` got `M_UNRECOGNIZED` and the room came up empty
(TODO ME-7). Aliases for `/context`, `/messages` and `event/{id}` on `/v1` ship in the same release.

Two things this taught me about rolling out on this box, both measured on 2026-12-09 while releasing
v0.2.57 and v0.2.58:

* **`podman-compose restart` and `podman-compose up -d` do not pick up a pulled image.** The compose
  file names `ghcr.io/enimatek-nl/lattice:latest`; a `podman pull` moves what that name points at and
  leaves the reference in the file untouched, so compose considers the container current and does
  nothing - `restart` restarted 0.2.56 and `up -d` printed the service name without recreating it.
  The step that works is `podman-compose up -d --force-recreate lattice-enimatek`, with the service
  named (the bare form treats the whole file as the intent and would recreate the other live
  containers). Under quadlet this never showed, because systemd builds the container from the image
  each time it starts the unit. Before recreating: `podman inspect lattice-enimatek >
  ~/switch/backups/lattice-enimatek.inspect.<stamp>.json`, and keep the previous image id (0.2.56 is
  `734efc4763f4`) so a rollback is one edit of the image line plus the same recreate.
* **`GET /event/{eventId}` did not exist on any prefix.** I had recorded "only `/v3`" after checking
  the rooms-scoped read; the by-id read the client actually asked for (`M_UNRECOGNIZED` in a
  browser's network tab) is a different endpoint, and the probe on the live server showed `v3`
  missing it too. A prefix audit answers the question one level too low: check the endpoint, then the
  prefixes.
* `PUT /_matrix/client/v3/user/{userId}/account_data/{type}` wants the **full** user id and refuses a
  bare localpart with `403 M_FORBIDDEN cannot write the account data of another user` - measured with
  all three spellings on the live server (raw MXID 200, percent-encoded MXID 200, `name` alone 403).
  Correct in substance, one code away from Synapse, which answers `400` for an id that is not a full
  MXID; my own probe wrote `@name` without a domain and spent two runs blaming the server for it.

* Stopping the container took longer than podman's ten seconds and podman resorted to `SIGKILL`, once
  per restart. The process does listen for `SIGTERM`; what does not finish in time is the shutdown
  waiting for requests that are open by design - a `/sync` long-poll of thirty seconds. TODO OPS-5.

## An mxc id is a name, not a location, and the old server’s media table disagrees with its own disk (measured 2026-12-06)

The importer used to leave content behind on the reasoning that "re-uploading changes MXC ids". That is
true of re-uploading and was never true of importing: a reference is `mxc://<server>/<media id>`, a
takeover keeps the server part, so writing the bytes into Lattice **under the id Synapse gave them**
makes every `mxc://` inside the imported state resolve again. Nothing is rewritten because nothing was
renamed. What the source measured once the walk existed:

* **The layout is a split of the id, not a random tree.** `media_store/local_content/<id[0:2]>/<id[2:4]>/<id[4:]>`:
  `…/ki/eK/cyYWlTAiOoGbwCGSGUnO`, and the avatar `FVgrKYOVRXxSmTkJrQbKHmsT` sits at
  `FV/gr/KYOVRXxSmTkJrQbKHmsT`. So a media id is the path relative to `local_content` with its
  separators taken out - which is how the reader derives names rather than guessing a scheme per version.
* **The table mixes two kinds of content.** Of 3 371 rows, 3 345 are this server’s own uploads and
  26 have `url_cache` set: previews Synapse fetched for somebody else’s link, stored dated by the day
  they were fetched (`url_cache/2026-12-06/WKqfHPVeVQkeKDWb`) and belonging to the site the link names.
  Reporting those as lost content tells an operator that pictures are missing when nothing of theirs is,
  so they get their own reason line.
* **Rows do not imply bytes.** 1 057 files exist where the table lists 3 345 uploads; the recorded
  `media_length` totals 1 179 MB and the disk holds 383 MB. So the walk goes **file-first**, joins the
  row for type and name, and reports a row without a file instead of writing empty content - a media row
  whose `Size` and `Blob` are both zero is read by the download path as an upload that has not arrived
  yet, which is a wrong answer about content that was deleted years ago.
* **Thumbnails are not carried**: 152 MB of them, all derived, and Lattice generates its own.
  `remote_content` (2.4 GB) and `remote_thumbnail` (1.6 GB) are other servers’ content, which this
  server may cache on demand but was never entitled to serve as its own.
* **A stopped Synapse is copied with `cp -a`, not `podman exec`** - the latter answers
  `can only create exec sessions on running containers`. Copy `homeserver.db`, `-wal` and `-shm`
  together (`pragma integrity_check` = ok after a clean stop, where the WAL is empty). A *running*
  Synapse still needs the online-backup API over a `mode=ro` connection; `cp` of a live WAL database is
  not a snapshot.
* **The cost of Lattice’s choice is now visible**: content lives in the database, so imported bytes
  land in `lattice.db` and every backup follows them. `-media-max` exists for that reason, and a dry run
  prints the byte total before anything moves.

**Measured on the real source with the built sections**: `avatars` picks **43 files / 1.6 MB** (the
earlier count of "8 objects" asked one account’s state; the build scans the state *and* the account data
of all five, and 40 of the 43 are PNGs), `recent 90d` picks 608 / 248 MB, `all` picks 1 057 / 380 MB -
with 2 288 rows saying "its file is gone from the store" and 26 saying "a url_cache preview". One avatar
the imported state points at has no bytes at all (`YGAVhVETPkNcAkColOkEbpZF`), which the report names
individually: a grey circle an operator can be told about is better than one discovered in a room.

**The same lesson in timeline form.** A 90-day window on the source is 19 277 events / 26.5 MB across
the 16 rooms those accounts are in; a year is 62 393 / 61.7 MB, and the entire server history is 83 MB.
So the reason rooms open empty was never size. The write carried 19 146 events, found 131 already here
(the state events of the window) and applied 37 redactions. Three rules came out of it:

* History is stored as **ordinary events**, not outliers - `hiddenFromTimeline` filters
  `not_in_timeline` out of every read, so an event stored the way state is stored can never be shown.
* After a window is written, `RepairRoomGraphLeaves` runs per room: a leaf is retired only by the write
  that cites it, so a fill that ends beside the join event leaves a phantom leaf and the next message
  sent there forks the room.
* A redaction whose target predates the window destroys nothing here, and the message stays readable.
  That is counted ("redaction(s) whose event stayed behind") rather than left for somebody to notice in
  a room.

## A nameless account is an untraceable one, and presence is not a stored fact (measured 2026-12-06)

Reported from the field after the takeover: `@operator:matrix.example.org` shows **offline** in
`#iaa:peer.example.org` while reading it, and a bot in that room addressing them gets **an empty
string** where their identity should be. Both are true, and neither is federation.

**The name was imported and never found.** Synapse keys `profiles` by the **localpart** and keeps the
MXID in `full_user_id` (schema 95, measured):

```
user_id='operator'  full_user_id='@operator:matrix.example.org'  displayname='<the operator>'
```

`select … from profiles where user_id = <mxid>` matches no row **and raises no error**. So accounts
arrived without a display name and without an avatar, `GET /profile` answered `{}`, and the count the
import run printed agreed with the bug because it asked with the same key. A bot resolving a mention
uses `/_matrix/federation/v1/query/profile`, which reads exactly that store: an account with no name
there is a person a bot cannot identify - not an error, an empty string. The rule: **a query that
finds nothing on a schema you assumed is not a clean answer** - and a fixture holding the MXID in
`user_id` lets this pass forever, so the fixture now writes the shape that was measured.

`Source.profileOf` tries the fullest spelling first, then the localpart, and accepts a
localpart-matched row only when it does not name a *different* account (a localpart identifies a
person within one domain; one Synapse can serve several). Live after the fix: five accounts with
`displayname` and `avatar_url`, and `GET /profile/@operator:matrix.example.org` → `<the operator>`.

**Presence was stored and derived from nothing.** `GET /presence/{user}/status` returned whatever a
`PUT /presence/{user}/status` had last said - and a client sends one when a human picks an
availability from a menu, otherwise never. Every account in every room therefore read as offline,
including the person looking at the room list. Synapse derives presence from request activity, so
Lattice does the same now: the authentication wrapper records activity (a `/sync` long poll included)
and the answer follows Synapse's clocks - **60 s** online (`sync_online_timeout`), **5 min** idle
(`idle_timeout`), **30 s** between writes (`last_active_granularity`). Two rules worth keeping:

* a state the account chose is honoured but **can only lower** the derived answer, never raise it -
  choosing "unavailable" and then typing stays unavailable, and a stated "online" does not outlive
  the laptop;
* an account never seen has **no age to report**, so `last_active_ago` is left out rather than
  invented as 0 (an invented 0 says "they just left").

Live after the fix: `@operator` and `@bot-a` → `{"currently_active":true,"presence":"online"}`,
three accounts that had not asked for anything in five minutes → `offline`. Presence is still **not
federated**, so a user on another homeserver reads offline; Synapse does not push `m.presence` across
by default either.

One consequence left open (TODO **ME-4**): the imported `avatar_url`s point at media that stayed on
Synapse. The pointer is the truth and was kept, so a client shows its generated letter-avatar rather
than being told the person has no picture.

## Where a peer dials: a delegation that names no port (measured 2026-12-06)

Two hours after matrix.example.org moved to Lattice, messages between it and lab.example.org
arrived "at random", and two log lines explained it:

```
refusing PUT /_matrix/federation/v1/send/… from matrix.example.org: matrix.example.org signed with
  ed25519:3F8d50EQ, which it does not publish
Put "https://matrix.example.org:8448/_matrix/federation/v1/send/…": dial tcp 45.137.205.246:8448: connection refused
```

The second causes the first. The new instance published `{"m.server":"matrix.example.org"}` — no port,
because nothing was configured and the code fell back to the server name — so peers dialled **8448**,
where nothing listens. Because the signing-key endpoint is reached over that same wrong port, a
correctly signed request was rejected as an unknown key. **A port mistake reports itself as a key
mistake**, and both look like a broken takeover.

Two rules that had been merged into one:

* **a delegation naming no port means 443** — the default port of the scheme the delegation was fetched
  over, and what Synapse does;
* **no delegation at all and a port-less name means 8448** — that default is right and stays.

On the publishing side, a value readers disagree about is not a shorthand: Synapse's old static file said
`matrix.example.org:443`, and the moment Lattice answered, peers were sent somewhere else. Lattice now
always names a port (`federation.AdvertiseAuthority`), and the dialling rule is
`federation.AuthorityFor(name, delegated)`, where a name that carries its own port outranks any document.

Field proof: `LATTICE_FEDERATION_ADVERTISE=matrix.example.org:443`, restart **both** instances — a restart
also clears the peer-cache, which holds a resolution for an hour, so waiting for the TTL looks like nothing
happening — and within a minute: `matrix.example.org delivered 1 event(s) in 1 room(s)`, then
`delivered 10 event(s) in 2 rooms`, with zero `8448` and zero key-refusal lines after. Pinned by
`TestAuthorityForPortDefaults` (six cases), `TestAdvertiseAuthorityAlwaysNamesAPort`, and
`TestWellKnownFederationEndpoint` amended to expect `test.server:443` with the measurement above it.

## Kicking a seat another service signed (measured 2026-12-06)

Video ran for a minute and then went black on both sides, with the app on "waiting for media", and
`lattice`'s log held the cause: `livekit: removed VtsiXJJy... from 0Qot...: no live m.rtc.member or
org.matrix.msc3401.call.member event names that participant`, twice in 75 minutes, with the SFU's
`SERVICE_REQUEST_REMOVE_PARTICIPANT` beside it. That identity derives from **no** call-membership
event in the room (`live_kit_rooms` maps `0Qot...` to `!OaAibg6z4NYuZ8bt...`; the claims there hash
to `t2aCWn8-...`, `vs_hTXYPbP...`, `KPU_6VI1W3...`, `VWEMjcFEpT...`, `KNBGCF_Xl2...`, one per device
session) - the room holds tokens from two issuers, Lattice's key `APIredacted00001 and the standalone
LiveKit JWT service's `APIother00000001`. An identity another service minted is not derivable here, so
the reconcile pass read a foreign seat as an entitlement that had ended and removed its subscriber.

**Rule: a seat is removed when the room's state ends it *and* this server signed the token carrying
that identity.** `live_kit_seats` records the second fact wherever a join token is signed - locally
and for a relayed peer, because a seat this server signs is one this server must be able to take
out. An identity no token of ours carries is left alone and named in the log: the server that signed
it is the one that can end it. Two consequences said out loud: **a deployment wants one issuer per
SFU** (an MSC4143 client that resolves another server's focus sits outside this server's
enforcement), and the pass reads the room's claims **newest first**, because the claim that stands is
the last one written while `EventRepo.Sticky` answers oldest first.

**An ended MSC4354 claim is not retired when its replacement arrives** - found while proving the
above, left unbuilt and written as a skipped test. A sticky claim is a message event whose row
carries `sticky_expires_ts`; the events table keeps every event, and nothing clears the older row
when the member writes the claim that ends their call. `GET /rooms/{roomID}/state` shows no
`m.rtc.member` at all (correct for the MSC) while the sticky read the SFU gate asks still answers
with the join - so a departed caller keeps a seat for the rest of the lifetime a client asked (the
clients in this field ask 600 000 ms). See `TestReconcileClearsASeatWhoseClaimHasEnded` and TODO RT-8.



---

## Superseded state notes (2026-11-02 to 2026-11-04)

Kept because they record bugs found and fixed, not because the tallies still read this way —
the current numbers are in [TODO.md](TODO.md).

## Current state (verified 2026-11-04)

- A working homeserver with its **federation transport in production shape**:
  `make build vet lint` clean (`make lint` = golangci-lint, 0 issues),
  `go test ./...` green — **139** compatibility tests (~62 s here, ~5½ min
  with `-race` on this machine), **70** offline unit tests in `tests/unit`
  (milliseconds), and **84** two-server tests in `tests/federation` (~40 s,
  ~56 s with `-race`). Coverage: **168 of the 234** indexed endpoints, 33 extra
  routes (`make endpoints`). Steps 1–10 are closed: rate limiting, the
  client-API correctness tails, batched reads, offline unit tests, the
  federation signing/transport ground, the **event DAG** (events hashed,
  signed, identified by reference hash, stored with `prev_events`,
  `auth_events` and their exact signed JSON), **transactions** — inbound
  `PUT /send` with a replay-safe transaction log, EDU sinks for typing,
  receipts, to-device, device lists and cross-signing, an outbound per
  destination queue with retries, and `m.room.server_acl` enforced in both
  directions — and the **cross-server membership handshake**: `make_join`/`send_join`
  and `make_leave`/`send_leave` served and sent, the state a peer hands over persisted
  and usable, remote aliases resolved through `/query/directory`, and a room's decision
  about a user (ban, unban, invite, kick, leave) reaching the server that user lives on.
  Steps 9 to 13 are done and **step 14** wrapped the release: the two-server scenario
  table runs through the join handshake rather than through rows a test wrote, and both
  Complement packages have a recorded tally.
- Against [Complement](https://github.com/matrix-org/complement), the upstream
  Matrix suite, **40 of 107** client-API tests fail (`make complement`) and **51 of
  91** server-server tests fail — 40 green, up from 4 green before step 10 and 22 green
  before step 11. Green now: the membership handshakes and their guards, the graph and
  state reads a peer needs to judge what it is sent, gap filling both ways, profiles and
  the room directory, spaces and `/hierarchy`, OpenID exchange, device lists, key
  queries and claims, and `TestContentMediaV1`.
  See _Complement_ below for how they run, what a run can hide, and what each remaining
  failure is waiting for. A room's rules are read once, by one list, for what this server
  writes and what a peer sends (step 20). The transport itself is not among the reasons:
  knocking, restricted rooms and the space summary that authorises them are green (steps 17-19);
  what is left is room versions past v11, application services, presence, the federation
  `PUT /invite` endpoint, and redaction of an event the peer has never seen. The federation
  media cases are green; see step 16.
- The three bugs the federation suite found were not federation bugs: access tokens died
  at every restart (the signing secret was per process, the sessions are in the
  database), the event stream counter was re-seeded from the events table alone (so a
  restarted server re-issued positions and clients holding a later token saw nothing),
  and a device list change made by one of a user's other devices never reached that
  user's own sync.
- Federation is live behind `-federation` (default off): a persisted ed25519
  signing key, `/_matrix/key/v2/*`, `/_matrix/federation/v1/version`,
  `/_matrix/federation/v1/user/devices/{userId}`,
  `PUT /_matrix/federation/v1/send/{txnId}`, `GET /_matrix/federation/v1/event/{eventID}`,
  `GET /_matrix/federation/v1|v2/make_join/{roomId}/{userId}`,
  `PUT /_matrix/federation/v1|v2/send_join/{roomId}/{eventId}`,
  `GET /_matrix/federation/v1/query/directory`,
  `GET /_matrix/federation/v1|v2/make_leave/{roomId}/{userId}`,
  `PUT /_matrix/federation/v1|v2/send_leave/{roomId}/{eventId}`,
  `PUT /_matrix/federation/v1/invite/{roomId}/{eventId}` and its v2 counterpart, which
  carry `invite_room_state` so a server that has never been in the room can still tell its
  user they have been invited,
  an outbound client that signs, fetches an auth chain it is missing, and retries a
  queue, and inbound middleware that refuses anything it cannot attribute to a peer.
  Still deferred on purpose: SRV lookups, acting as a
  *client* of someone else's notary, key rotation, and per-peer budgets for the
  volume routes that arrive with the read-side queries of step 11.
- What federation does **not** do yet, so a two-server test is not mistaken for a
  working join: no room can be joined across servers (step 10), so the rooms of every
  two-server test are shared by hand. What an arriving event does is no longer faked:
  it is judged — shape, signature, content hash, then the room's rules against its own
  auth chain and against this server's state — and the outcome decides what happens:
  accepted moves the state, the graph and the timeline; soft-failed is stored, relayed
  and hidden; refused is kept only as a receipt with its reason. Two Lattice servers
  already exchange messages, typing, receipts, room keys and device list updates for
  rooms that both are in.
- The E2EE trust layer is done end-to-end: device keys, cross-signing
  (verified server-side over canonical JSON), key signatures, room key
  backup. The Element "unable to set up keys" thread is **closed** — pinned
  by `TestElementKeySetupChain`, `TestKeySignaturesRequestShapes`,
  `TestCrossSigningPartialUpload`, `TestKeyUploadIdentityFieldNames`,
  `TestCrossSigningAuthShapes`. Do not re-open it; the only thing left there
  is clicking through a real Element (see _Open_ below).
- Second Element thread, closed 2026-11-01 (with its follow-up the same day): an
  Element Web account spammed
  `POST /keys/upload` (48 `signed_curve25519` keys each time, every sync) while
  messages from another user would not decrypt. Two server bugs, both fixed and
  pinned: `/keys/upload` **replaced** the one-time key pool instead of adding to
  it (so the client's count never reached its target of 100 and it topped up
  forever, destroying keys other devices were about to claim), and the stored key
  object was **normalised**, which dropped `signatures` — a claimed key could not
  be verified, so no Olm session opened and the room key never arrived. See the
  gotcha under _Device one-time keys_. Long-polling was checked and is fine: an
  idle sync waits out its timeout (`TestSyncIdleWaitsForTheTimeout`). The follow-up
  was the next request in that same chain: `PUT /sendToDevice/m.room.encrypted`
  refused as a room event, so the Megolm key never reached the other device — see
  the _PUT /sendToDevice_ entry under _Behaviour already handled_.
- Federation decision (2026-11-01): **in scope for the first release**,
  gated behind a `-federation` boolean flag (default off → server-server routes
  unmounted, `M_UNRECOGNIZED` on those paths). The work is the steps 6–14 of this
  plan. Target: spec v1.19 server-server API. One part of it is deliberately **not**
  behind the flag since step 7: events are hashed, signed and given derived ids
  whether or not federation is on, because those are properties of the stored event
  and a room created unsigned can never be federated afterwards.


---

## Deferred past the first release (decisions recorded 2026-11-01)

- **3PID / identity** (`account/3pid/*` changes, `requestToken`): stays
  routed-but-refuses-with-a-reason; no identity server integration.
- **SSO, `m.login.token`, OAuth**: password + registration-token auth is
  enough for a first release.
- **Application services**, **bridges**: out; `/thirdparty/protocols`
  stays empty.
- **Presence** (client push model stays as-is; no `m.presence` EDUs).
- **Policy Servers** (`/_matrix/policy/v1/sign`, spec v1.18): rare in the
  wild; revisit after federation proves out.
- **Deprecated** `initialSync` / `GET /events` / `PUT
/state/{type}/{key}/{txnId}` (Go's mux path-cleaning makes the empty
  state key form unroutable — decided, not laziness).
- **Moderation actions** on reports (dismiss/delete, per-report GET),
  **event retention** (`max_events`/`max_age` in maintenance), **search
  word-index/ranking**, **push-rule seed migration** (fresh installs make
  it moot), **per-device to-device watermark** (`ToDeviceRepo.Prune` still
  unused), **signing-key rotation** (`old_verify_keys`), **SRV delegation**
  and being a notary of record, **`/logout/all`-style extras**.
- **Video calls**: were "out"; they are planned now, in the section below.


---

## Open (need a human or network, not a code step)

- A real **Element click-through** against a running Lattice (the whole key
  setup chain is chain-tested, but "does the browser stop complaining" is
  unconfirmed; watch the interactive-auth log lines README describes).
- `internal/coverage/SPECS.md` references a spec corpus that is **not** in this workspace;
  anything needing exact spec wording should quote the matrix-spec tag it
  was read from (e.g. `cross_signing.yaml` @ v1.19) or fetch the corpus.

## Verified facts and gotchas (condensed — do not re-derive)

### Layout and symbols

- Module `github.com/enimatek-nl/lattice`, Go 1.26. `matrix.Event` field is
  **`ID`**; `persist.Room` field is **`ID`**; `persist.Event.Matrix()`
  returns a **value**. `persist.Event` has `Depth` but no
  `prev_events`/`auth_events`/raw-JSON columns (step 7 adds them); it does
  denormalise `RelatesTo`/`RelType` from `m.relates_to` via
  `service.relationOf` (with `m.in_reply_to` fallback → `m.in_reply_to`).
- Repos are `db.XRepo` fields; key ones: `EventRepo` (`Relations`,
  `ThreadStats`, `ThreadsFor`, `ByPositions`, `GetByIDs`, `LatestActivity`,
  `Search`, `HistoryByTimestamp`), `DeviceKeyRepo`,
  `OneTimeKeyRepo` (conditional `Claim` → a prekey is handed out once),
  `DeviceListRepo`, `ToDeviceRepo` (`Pending(userID, deviceID, since, 100)`,
  unused `Prune`), `TxnRepo` (see `replayTxn` in `service/events.go`),
  `TypingRepo.ActiveUserIDs(roomID, except, nowMS)`.
- `internal/matrix/canonical.go` has the full JSON-signing layer:
  `CanonicalJSON`, `DecodeCanonical`, `SignEd25519`,
  `VerifyEd25519Signature`, `Ed25519KeyID`, `SignatureKeyID`, unpadded-base64
  helpers. Go's `json.Marshal` is **not** canonical (escapes `<>&`, floats
  numbers).
- `internal/realtime` hub wakes long-polling syncs; `service.Sync` keeps a
  500 ms fallback tick. `api.New(svc, authStore, api.Config{…})`,
  `app.Registered()` feeds the coverage tool; a catch-all answers
  404 `M_UNRECOGNIZED` and restores 405+`Allow` by matching
  `app.Registered()`.
- Pure rule packages cut out of the service layer so `tests/unit` can drive
  them (and federation can reuse them): `internal/power` (level arithmetic —
  `service.powerLevels` only reads the event and calls `power.ApplyDefaults`, and
  `power.EventRequired` expects levels that already have the defaults restored),
  `internal/authcheck` (the room version's authorization rules, and the auth-event
  selection: `Check` is the whole list, `Rules` is the list without the rule that
  reads the sender's own `auth_events`, which is what `stateres` needs),
  `internal/stateres` (state resolution v2, over an `authcheck.Graph` and state
  snapshots), `internal/push` (rule precedence and matching — `service.PushRuleKinds`
  is `push.Kinds`, `notifyParticipants` only gathers inputs), `internal/coverage`
  (the SPECS.md matcher and report — `cmd/endpoints` is a thin `main`).
  `.gitignore` used to carry `coverage.*`, which silently matched
  `internal/coverage/coverage.go` and would have kept the package out of the
  repository: the rule is now `coverage.out` / `coverage.html`, do not widen it
  back. There is no file named `coverage.go` in that package for the same
  reason.
- Auth: JWT HS256 with per-device `jti`; `auth.Require`/`Optional`/
  `RequireAdmin`, `auth.GetUserID/GetDeviceID/GetToken/IsAdmin`,
  `api.requireSelf(w, r)` gates personal-data writes.

### Behaviour already handled — do not "fix" again

- `GET /members` defaults `membership=join` (`*` = all); default invite PL
  is 0; PL changes need sender ≥ max(old,new) per user; `m.room.create` and
  `m.room.member` writes are guarded (`stateguards.go`); `m.room.create`
  and `m.room.encryption` are fixed once written; txn replay runs **before**
  these guards.
- Tombstoned rooms reject sends (even the creator), cannot upgrade twice,
  and the upgrade raises `events_default`/`invite` to `max(50,
users_default+1)`; tombstone carries `replacement_room`, successor's
  create carries `predecessor`; upgrade requires `new_version`.
- Sync: `device_one_time_keys_count` on every authenticated sync;
  `device_lists` only incremental, filtered to shared rooms, `left` always
  empty; **an invitation that already exists must not wake a long poll**
  (only an event written after the token may); a device list change is
  never echoed to the device that caused it; an abandoned long poll writes
  **no body and no log line**; **an idle sync waits out the timeout and answers
  with the token it was given** (`TestSyncIdleWaitsForTheTimeout` — answering at
  once turns every client into a busy loop, which is what an upload storm looks
  like in an access log); `Event.IsState` carries empty-state-key state
  explicitly (backfilled on migrate) and every state event serialises
  `state_key` even when it is `""`.
- Cross-signing: `usage` accepted as `self-signing` AND `self_signing`
  (rust crypto), objects stored byte-for-byte; replacement only after the
  `m.login.password` UIA stage; first upload and repeat-of-stored need no
  exchange; replacing deletes the old ids **and** their device signatures;
  `/keys/query` answers cross-signing keys in `master_keys`/
  `self_signing_keys`/`user_signing_keys`, never as devices; `POST
/keys/upload` reads `device_keys` then `device_key`; `/keys/signatures/
upload` accepts the bare-map, `signed_users` and `signed_keys` shapes;
  key backup versions are **strings**, PUT creates (POST 405), wrong version
  400 `M_WRONG_KEY_VERSION`, deletes are hard deletes.
- `PUT /sendToDevice/{eventType}/{txnId}`: the per-device value **is the event
  content** — there is no `type`/`content` wrapper, the type comes from the path.
  `m.room.encrypted` is therefore **accepted**: it is the Olm envelope, and that
  request is how every client hands a Megolm key to another device after claiming
  its one-time key (`refusesOnTheToDevicePath` still bans the other `m.room.*`
  types). The content is stored and delivered byte-for-byte, `ciphertext` and the
  client's `org.matrix.msgid` included — Lattice never reads it. Third Element
  thread, 2026-11-01: refusing it spent the claimed key and left the recipient with
  "the sender's device has not sent us the keys for this message" forever.
  `TestSendToDeviceOlmEncrypted`, `TestSendToDevice`.
  **Known divergence, not fixed:** a wildcard send to one's own user is echoed back
  to the sending device (`Pending` matches `target_device IN (device, "*")` with no
  sender exclusion), while Synapse drops the sender's own device. Delivery to the
  *other* devices of the same user — what multi-device key sharing needs — works.
- Device one-time keys are opaque and claimed once; fallback keys are
  repeat-claimed, never counted, filed under their arriving key id's
  algorithm (`fallback_curve25519`). **An upload adds to the pool**: a client
  counts the keys on offer (upload response + every sync's
  `device_one_time_keys_count`) and tops up to 100, so replacing the pool makes
  Element Web POST `/keys/upload` after every sync and throw away keys another
  device was about to claim (`OneTimeKeyRepo.Add`; `MaxOneTimeKeys` = 100 bounds
  it; re-uploading a claimed key id never revives it — `claimed_ts` is not in the
  conflict update). Synapse is the reference here: the count in its upload response
  covers the keys "previously persisted", a repeated upload is a no-op
  (matrix-org/synapse#2053), and the key object is stored and returned as uploaded
  with `fallback` and `signatures` intact. **Store the key object byte-for-byte**: the claimer verifies
  the signature the uploading device made over that object, so normalising
  `{"key":…, "signatures":…}` into `{"signed_curve25519":…}` hands out an
  unverifiable key — no Olm session, "Unable to decrypt" on the other side. Those
  two bugs together were the Element Web upload storm plus undecryptable messages
  (2026-11-01). Pinned by `TestOneTimeKeyTopUpKeepsThePool`,
  `TestOneTimeKeysComeBackAsUploaded`, `TestClaimedOneTimeKeysSurviveTopUp`, and
  the open-time repair of databases written before the fix by
  `TestUpgradeDropsUnverifiableOneTimeKeys`.
- Media: **two flows, both complete** (`create`→`PUT upload`→`commit`, with
  `-media-reservation-window`; reservations are unserved placeholder rows,
  404 not empty 200); inline in SQLite; PNG thumbnails via stdlib.
- Routed-but-refuse policy: unrouted paths are worse than honest refusals —
  3pid reads answer real empty lists, mutations answer `M_FORBIDDEN` with a
  reason; `POST /invite` refuses `third_party_signed`; `GET /login`
  advertises `m.login.password` only; `GET /v1/auth_metadata` 404 on
  purpose; `GET /room_keys/version` 404 until a backup exists;
  `POST /logout/all` keeps the calling token valid.
- `POST /register` (and GET) with no auth → 401 with `flows`/`session`
  (`m.login.dummy`, or `m.login.registration_token` with
  `-registration-secret`); guests skip; the challenge payload rides in
  `matrix.Error.Extra`. `/.well-known/matrix/client` nests
  `{"m.homeserver":{"base_url":…}}`.
- `/v1/capabilities` advertises room versions 1–11 as `stable`/`unstable`
  words, default 11; one set of state/redaction rules for all versions
  (until federation forces per-version rules — see step 7).
- Stripped state = inviter + invitee memberships only, plus create, join
  rules, aesthetics, encryption; **must include `m.room.create`**.
- `m.room_versions` default room version and `m.federate: false` currently
  in `writeInitialState` — flips with `-federation` in step 10.
- Shapes the upstream suite pinned (2026-11-01), all of them spec answers
  rather than Complement inventions: the `GET /rooms/{roomID}/members` chunk
  is the **member events** in client format (each carries `type`, `state_key`,
  `content`, `room_id`), not a wrapper of `user_id`/`membership` keys; `GET
/rooms/{roomID}/state` answers with a **bare JSON array** (both compatibility
  harnesses now keep an array body in `Response.Array`); `m.room.canonical_alias`
  stores the **full alias**, so `createRoom`'s `room_alias_name` is normalised
  before the event is written; an `m.room.member` event keeps the client's own
  content keys (`MemberContent.Extra`), which is how a join with custom content
  survives; the first `/_matrix/client/versions` answer names its
  `default_room_version`; the first `/sync` carries `pushrules`.
- Session end: `POST /logout` ends the device behind the token (its sessions and
  its device keys go with it), and `POST /logout/all` ends **everything**, the
  calling token included — a device list full of signed-out devices is what the
  other reading produces. A password change deletes the pushers **of the other
  devices**, so a pusher records the device that registered it (the body's
  `device_id`, else the device of the access token that made the request).

### Federation ground facts (verified against spec v1.19, 2026-11-01)

- PDUs/EDUs ride Transactions over `PUT /_matrix/federation/v1/send/{txnId}`
  — max 50 PDUs / 100 EDUs; no new txn to a destination until the previous
  got 200. Requests carry `Authorization: X-Matrix
origin=,destination=,key=,sig=` signing `{method, uri, origin,
destination, content}`; `uri` = full path + query, never the host; server
  names in the signature ignore delegation.
- Keys: self-signed `GET /_matrix/key/v2/server` (`valid_until_ts` capped
  at 7 days), notary `POST /_matrix/key/v2/query` /
  `GET /_matrix/key/v2/query/{serverName}`. Discovery:
  `/.well-known/matrix/server` (`m.server`) → port 8448. Unknown federation
  endpoints answer 404 `M_UNRECOGNIZED` (already Lattice's contract).
- Sinks for EDUs and primitives for signing all exist locally (see facts
  above); what is missing is the DAG storage, server signing key, and
  reference-hash event ids (steps 6–7).

### Testing harness (tests keep getting these wrong)

- Paths: room account data is
  `/user/{userId}/rooms/{roomId}/account_data/{type}` (no
  `/rooms/…/account_data` shortcut); room summary is **v1**
  (`GET /_matrix/client/v1/rooms/{roomId}/summary`); media: unauth
  `/_matrix/media/v3/…`, auth `/_matrix/client/v1/media/…` (only that one
  takes a trailing `/{fileName}`); aliases in test paths must be escaped
  (`%23wonderland:test.server`).
- Helpers: `sendTyped`, `eventsOf`, `chunkBodies`, `oldestEvent`,
  `eventOfType`, `testPNG`, `pngBounds`, `mustMediaID`,
  `actionsOf(...).notifies()/.hasTweak()`, `lenList`, `lenPushers`,
  `toDeviceOf`, `typingEvents`, `decodeReports`, `server.DoRaw`,
  `server.MustSync`, `Response.Int/String/ErrCode`. Keys: `fakeDeviceKey`,
  `oneTimeKeys` (algorithm-named shape), `elementOneTimeKeys` (`key` +
  `signatures` shape), `keyCounts`, `claimKeys`, `keyIDOf`, `keyObjectOf`,
  `keyIDs`. `server.Sync`/
  `SyncSince` do **not** update `session.NextBatch` — assign it by hand;
  `Response` has no `Sync()` helper (`json.Unmarshal(resp.Raw,
&matrix.SyncResponse{})`); time travel via `newClockServer(t, clock)` +
  the mutex clock in `maintenance_test.go` (give the token service a long
  TTL there); logs silenced unless `LATTICE_TEST_LOGS=1`.
- SQLite `:memory:` gives per-connection DBs — `NewDatabase` rewrites to
  `file::memory:?cache=shared` + pins one connection; the harness uses a
  file in `t.TempDir()` instead.
- **There is no schema version.** `NewDatabase` (in `internal/persist/persist.go`,
  not `db.go`) runs `AutoMigrate` plus the open-time repairs —
  `backfillStateFlags`, `sweepUnsignedOneTimeKeys` — on **every** open, so a
  repair has to be idempotent and cheap. That also makes an upgrade testable
  without a fake old binary: open a file, write the old-shaped rows through a
  repo, `Close()`, `NewDatabase` the same path, assert (`TestUpgradeDropsUnverifiableOneTimeKeys`).
  `db.GORM()` is the escape hatch for rows a repo will not show.

### GORM / mux / SQLite gotchas

- Every `Count` chain needs `db.Model(&X{})`. `clause.OnConflict` names
  **snake_cased columns** (`push_key`, `app_name`, `sent_ts`,
  `fully_read_event_id`); the `Where().Assign().FirstOrCreate()` form is
  banned (struct leaks into WHERE). `PushRuleRepo.Get`/`PusherRepo.Get`
  return a **non-nil zero row** + `ErrRecordNotFound` — branch on
  `persist.IsNotFound(err)`, never `x == nil`. `ReadMarkerRepo.Get` hands
  back a zero row; `service.SetReadMarker` sets the ids itself and also
  writes `m.fully_read` room account data.
- Deletes that free a unique index must be `Unscoped()` hard deletes: push
  rules, pushers, memberships (forget), aliases, profile fields, devices,
  sessions, key backups + sessions, cross-signing keys.
- mux: empty state keys arrive as a trailing `/` (both patterns
  registered); push rules served by one subtree handler per method skipping
  the deprecated `global` scope; wildcard names must match at the same
  position.
- Receipts never move backwards (`PostReceipt` keeps the newer position).
  Read markers accept the spec spellings `m.fully_read`/`m.read` plus the
  legacy ones.
- Push rules: new accounts seeded with `.m.rule.message` +
  `.m.rule.encrypted_room_one_to_one`; every message notifies, only
  mentions highlight; `.m.rule.room_one_to_one` fires first in 2-member
  rooms. Rule placement uses `PushRulePlacement{Before, After}`, moves
  renumber from 0.
- To-device: unique `(sender_id, txn_id, target_id, target_device)`; the
  on-conflict update **excludes `stream_pos` and `ts`** (a retry must not
  jump a device's timeline); delivery is positional after the sync token;
  `m.room.*` types → 400; unknown recipients skipped silently.
- Sync room summary: `matrix.JoinedRoom` carries `Heroes`/`
joined_member_count`/`invited_member_count` (`*int64`), built by
  `service.syncRoomSummary` (cap 5).
- Search = escaped `LIKE` over serialised content, newest first, joined +
  invited rooms only; `event_fields` projection returns `matrix.Object`
  (a struct would emit `null`s); `filter.rooms` checks room by room (403,
  not a silent gap).
- Hierarchy walk: breadth-first `m.space.child`, default depth 1,
  `next_batch` = offset, unreadable/unknown child sets `incomplete_chain`;
  `children_state` holds the space's own child events.
- Reports persist (`persist.Report`, copies the event's content at report
  time — redaction cannot hide it), newest first; admin listing clamps
  limit to 100 (max 1000); all three report endpoints exist.
- Housekeeping (`RunMaintenance`): prunes to-device (24h), txn ids (24h),
  stale typing (30s grace); `StartMaintenance` returns one stop fn that
  cancels **and** waits; admin trigger: `POST /_synapse/admin/v1/
maintenance`. First registered account = administrator.
- Typing rows carry `ExpiresTS`; `ActiveUserIDs` filters expired rows,
  `Recent` deliberately does not (expired state still emits a "nobody is
  typing" `m.typing`); `handleTyping` uses the token user but 403s when the
  path `{userId}` differs.

### Packaging, the image, and the release tag (added 2026-11-03)

- **Every flag is an environment variable already**: `LATTICE_` + flag name,
  upper-cased, dashes to underscores (`internal/config/env.go`). Nothing registers a
  name per setting, so a new flag in `cmd/server/main.go` is configurable in a
  container the moment it exists. Precedence is **command line > environment >
  default**; a variable set to blank counts as unset (compose writes `KEY=` for a key
  left blank), and `-version` is excluded — it is a question, not a setting, and an
  orchestrator carrying `LATTICE_VERSION` for its own bookkeeping would otherwise turn
  every start into a printout. What arrived from the environment is named at startup.
  `tests/unit/configenv_test.go` pins all of it; note that the flag package leaves a
  numeric or duration value at **zero** after a failed `Set`, which is why a bad
  variable stops the start rather than being logged and carried on.
- **Two images, deliberately.** `Dockerfile` (root) is what a release publishes:
  built inside the image, no entrypoint script, configuration through the
  environment. `deploy/complement/Dockerfile` is the test image: binary built outside
  (that image is rebuilt for every suite run) and a shell entrypoint that mints the CA
  certificate. `.dockerignore` keeps `bin/` and `deploy/` in the context so
  `make complement-image` keeps working.
- **The image runs as uid 10001** and owns `/data`. A *bind* mount keeps the host's
  ownership, so an unprivileged container answers `permission denied` opening the
  database unless the host directory is `chown 10001:10001`'d; named volumes need
  nothing. Verified end to end: register + whoami against a named volume, WAL files
  and media included, health route answering.
- **Cross-architecture**: the build stage is `--platform=$BUILDPLATFORM` and reads
  `TARGETOS`/`TARGETARCH`, so the Go compile stays native even for an arm64 image
  (checked: static aarch64 binary built on amd64). Only the Alpine runtime stage needs
  emulation, for `apk` and `adduser`; `docker/setup-qemu-action` registers it in CI.
  Rootless podman without binfmt cannot build that stage for a foreign platform —
  local `make image` builds for the host's architecture, which is the point.
- **A tag is the version**: the release job compares `GITHUB_REF_NAME` with
  `LatticeVersion` in `internal/service/capabilities.go` (a `-rc` suffix is allowed),
  because an image tagged `0.2.0` that answers `0.1.0` on `/_matrix/client/versions`
  costs a week of debugging aimed at the proxy. `v0.1.0` publishes `0.1.0`, `0.1` and
  `latest`, for `linux/amd64` and `linux/arm64`. Do **not** add an explicit
  `type=raw,value=latest` to the metadata step: `latest` comes from that action's auto
  flavour, which is what keeps it off a prerelease — `v0.2.0-rc1` publishes only
  `0.2.0-rc1` and moves nothing (verified against the action's own test table).

### Account management from the terminal (added 2026-11-03)

- **One binary, two halves.** `cmd/server/main.go` looks at `os.Args[1]`: a flag starts
  the homeserver (every existing start form — README, Makefile, container entrypoint —
  begins with a flag), a known word runs an operator command from `internal/cli`. A word
  that is *not* a known command is refused with the list, **not** treated as a plain
  `lattice`: `lattice adduser` typoed would otherwise open a listening port and write a
  fresh `lattice.db` into whatever directory the operator was standing in. `cli.IsCommand`
  is the single classifier; `tests/unit/cli_test.go` pins which words are commands.
- **The service layer has one account path each way**, and both halves use it:
  `service.CreateAccount(ctx, AccountParams)` (`internal/service/account.go`) is what the
  HTTP `Register` calls *and* what `add-user` calls, so a CLI account gets the same bcrypt
  cost, the same default push rules, the same guest and first-account-admin rules. On the
  way out, `service.DeactivateLocalAccount` (`internal/service/devices.go`) is the
  unauthenticated operator path; `DeactivateAccount` is the user-interactive-auth endpoint
  wrapper around it. Do not add a second place that creates or tears down an account.
- **Go's `flag` stops parsing at the first positional**, so `add-user alice -db path` read
  `-db`, the path and everything after them as more account names. `inOrder` in
  `internal/cli/cli.go` moves a command's flags ahead of its names, using the flag set's
  own knowledge (`IsBoolFlag`) to know whether a word after a flag belongs to it, and puts
  a typed `--` back in front of the names so a name that looks like a flag stays a name.
  It is unexported on purpose: pin the behaviour through `cli.RunWithEnv` with the name
  first, which is what every test does.
- **A password is asked for, never read from the environment.** `-password`, `-admin`,
  `-display-name`, `-yes`, `-limit`, `-all` are excluded from the `LATTICE_*` mapping in
  `internal/config/env.go`: a `LATTICE_PASSWORD` in a container's environment would become
  the password of whichever account somebody adds next, and `LATTICE_ADMIN` would make it
  an administrator. The exclusion is a table case in `configenv_test.go`. On a terminal the
  password is read twice with the echo off (`golang.org/x/term`); in a pipe it is one line,
  and an empty line is refused with the three ways to supply it. A blank `-password ""`
  means "not given" (same blank-is-unset rule as everywhere else).
- **Validate before asking for a secret**: `add-user` checks the name is one this server
  can hold *before* prompting, so nobody types a password twice for a name that was never
  going to work. It also warns when a capitalised name will be stored lower case, and
  trims spaces (a keyboard allows both; a client's JSON body does not).
- **Deactivation, not deletion.** `remove-user` clears sessions, device keys,
  cross-signing keys, key backups and room-key backups, forgets the memberships, and marks
  the row: the ID stays taken on purpose, because it is written into every event that
  account ever sent and a freed name would inherit them. `add-user` refuses to reuse it,
  and says so. Deactivated accounts drop out of `UserRepo.List`, so `users` counts them
  with a separate query (`deactivatedCount`, through `db.GORM()`); a list that showed only
  sign-in-able accounts would leave an operator hunting for one that is merely gone.
- **Confirmation is for a terminal, not for a pipe.** `remove-user` asks for the user ID
  back; with no terminal on stdin nothing is asked and the command proceeds, because
  `echo x | lattice remove-user` and `docker exec` without `-t` have no way to answer. `-yes`
  is the explicit script form. Getting this backwards either blocks every pipeline or skips
  the only check in front of a destructive command.
- **Both commands work against a running server, on the same file**, and that is the point
  (`tests/compat/operator_test.go` runs a live server and a second `persist.Database`
  handle side by side). Users and sessions are rows the middleware reads per request, so an
  account created by another process signs in immediately and `remove-user` kills a token a
  live server had already accepted — no restart, no shared state. SQLite WAL plus the busy
  timeout in `persist.NewDatabase` is what makes the second writer safe.
- **In a container the commands need no flags**: the image sets `LATTICE_DB` and
  `LATTICE_SERVER_NAME`, so `docker exec -it lattice lattice add-user alice` finds the
  right file and the right name. Verified by hand: closed registration, account added with
  `docker exec`, login from the host as `@sanne:matrix.example.org`, removal, refusal to
  reuse the name.
- **Output plumbing**: `say`, `sayLine`, `sayText` in `internal/cli` are the only writers
  and they drop fmt's error deliberately (a pipe closed by `| head` changes nothing about
  what reached the database); that keeps errcheck quiet without `_ =` noise at each site.
  Error paths print one sentence, not the whole usage block — the sentence is the
  interface, and `-h` prints the block.
- **`omitempty` cannot omit a struct** (found 2026-11-20 via Complement). MSC3771's
  `unread_thread_notifications` is optional in `GET /sync` — a client asks for it with a
  filter — so `JoinedRoom` carried it as a value with `omitempty`, and encoding/json never
  omits a struct: every joined room of every sync this server ever served announced the
  section as `{}`, which is both a claim this server cannot honour and enough to fail
  `TestThreadedReceipts`, whose check asserts the absence (`!t.Exists()`). Optional wire
  fields are pointers, maps or slices here — and the section is a **map from thread id to
  counts**, so getting the type right was also getting the shape right
  (`tests/compat/sync_test.go: TestSyncWithoutThreadCounts`).
- **404 and 400 are protocol, not style** (2026-11-20). An unknown push rule **kind** was a
  `400 M_INVALID_PARAM` while an unknown rule is `404 M_NOT_FOUND`, and Complement's
  MSC4306 setup reads the difference literally: `client.GetPushRule(t, "global",
  "postcontent", rule)` continues on 404 ("no rule to disable") and everything else is a
  server error, so two thread-receipt tests died before sending a single event. The spec
  says `404 "The push rule was not found."` for every read and every mutation of an
  existing rule; only PUT — *creating* inside a kind this server does not have — is
  honestly `400 M_INVALID_PARAM`, and that split is what
  `tests/compat/push_test.go: TestPushRuleNotFoundSaysSo` pins.
- **A repository update that matches no row says so by silence** (2026-11-20). gorm's
  `Updates` with a `WHERE` that hits nothing returns no error, so `PUT …/enabled`,
  `PUT …/actions` and `DELETE` on an absent push rule all answered `200 {}`. Measured before
  touching anything, because "the endpoint validates" is not a fact anyone should infer:
  the service now asks `pushRuleThere` first, which is also where the unknown-kind answer
  for those three lives.
- **`.agent-work/` is untracked and has served two unrelated histories — it is not this tree's
  record** (2026-11-20). Branch `retry` (tip `100668f`, 2026-11-09, on `origin/retry`, 189 commits,
  root `ef634b5 chore: empty branch (fresh start)`) shares **no ancestor** with `main`:
  `git merge-base main retry` exits 1, and the trees differ by 537 files. Its working notes sat in
  the gitignored `.agent-work/` beside this line's own and read as current: they claim a CI gate in
  `.github/workflows`, a `make verify` target, and `make lint` falling back to `go vet`. This tree
  has one tag-triggered image workflow, no `verify` target (`git log -S'verify' -- Makefile` empty),
  and a `make lint` that exits 1 without golangci-lint. The notes are archived under
  `.agent-work/retired-retry-line-20261109/` with a README of how that was established and an audit
  of all 53 tasks they left open; two survived as real gaps here and are in the queue, the rest were
  finished independently or are that branch's own tooling.
  The sharper lesson is about method, and the audit tripped over it immediately: `grep m.typing
  internal/federation` finds nothing, which reads as "typing never crosses servers", while
  `internal/service/fedsend.go:365` sends it, `fedrecv.go:407` receives it, and `TestRemoteTyping`
  passes. Code here lives in `internal/service`; a grep over the package a foreign note happens to
  name is not a measurement. Read a claim, then run the thing.

## Commands

```sh
make build vet lint                       # compiles, vet, golangci-lint
make test                                 # unit + compat suites (~45 s here)
make race                                 # same with -race
make endpoints                            # coverage report -> ENDPOINTS.md (generated, untracked)
make run                                  # dev server, 127.0.0.1:8008, /tmp/lattice.db
make image                                # the release image (Dockerfile) -> lattice:latest
make complement-image                     # bin/lattice with CGO off, then the Complement image
make swagger                              # docs/swagger/{swagger.json,swagger.yaml}
```

golangci-lint is not in the base image — `go install
 github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest` puts 2.15.0 in `~/go/bin`, and
 `make lint` only works with that on `PATH`. `.golangci.yml` repeats the tool's own default
 check list with the QF* quick-fix family switched off: writing `all` instead would silently
 widen the gate to the ST* naming conventions too, which is how a config change looks like a
 new class of bugs.
go test ./tests/compat/ -race
go test ./tests/compat/ -run 'TestAnOperator|TestOperator'   # the account commands alone
bin/lattice --addr 127.0.0.1:8008 --server-name localhost:8008 \
    --db /tmp/lattice.db --jwt-secret dev      # what `make run` executes
bin/lattice add-user alice -db /tmp/lattice.db -server-name localhost    # operator command
bin/lattice users -db /tmp/lattice.db -server-name localhost
bin/lattice remove-user alice -db /tmp/lattice.db -yes
```

Note: the compat (and future federation) suites bind loopback ports, so they
need to run outside any network sandbox.

## House rules for this repo

- Handlers stay thin: decode → `service` call → `writeJSON`; errors go
  through `a.writeError` (which uses `matrix.ErrAs`).
- New endpoint: add the route in `internal/api/routes.go`, add a case in
  `tests/compat` (or `tests/federation` once steps 6+ land), then re-run
  `make endpoints`.
- Tests live in `tests/` only — the user asked for functional tests outside
  the implementation tree. `tests/compat` is black-box HTTP against a running
  server; `tests/unit` (`package unit`) drives pure functions with tables and no
  database. When a rule deserves a unit table but lives unexported in a service
  file, cut it into a small pure package (`internal/power`, `internal/push`,
  `internal/coverage`) instead of exporting it from `service`; the service keeps
  the storage plumbing.
- Federation code mounts only under `-federation`; with the flag off the
  binary must behave exactly as a single-server Lattice.
- New repo convention (unchanged): model + interface + Impl + `NewXxxRepo`
  in `internal/persist/`, wire into `Database`, add to `AutoMigrate`,
  remember the hard-delete rule for unique indexes.


---

## The gaps, ranked as they read on 2026-11-04

Superseded by the queue in [TODO.md](TODO.md); kept because the reasoning behind each ranking is not written down twice.

## The gaps, ranked (measured 2026-11-05)

Two coverage documents sit in this directory: [coverage.md](coverage.md) is ours, area by area,
with an endpoint tally from `cmd/endpoints` (**180 of 234** indexed routes);
[spec-coverage.md](spec-coverage.md) is the same shape of document for a Rust homeserver, and
[coverage-comparison.md](coverage-comparison.md) reads them against each other. Nine things come
out of that reading - things that server does, and this one does not. In order of what each
unlocks:

1. **Room version 12** — room ids as hashes, room creators with infinite power, state resolution
   v2.1, stripped state as full events. **Nineteen** Complement tests carry those names, and v12
   is what the specification now recommends as the default. → **step 21**.
2. **Application services** — no `/_matrix/app/v1/*` at all, no registration files or
   namespaces, no `m.login.application_service`. No bridge of any kind can attach, and a bot
   cannot hold an identity on this server.
3. **Simplified Sliding Sync (MSC4186)** — `POST /_matrix/client/v4/sync` with lists, ranges,
   filters and subscriptions. **Done 2026-11-04** (step 22): both paths are served, and the holes
   left are listed there.
4. **Push delivery** — rules, pushers and unread counts are here; nothing is POSTed to a push
   gateway (`POST /_matrix/push/v1/notify` as a *client* of one, `event_id_only`, rejected
   pushkeys). Mobile push does not work, and the missing half is one outbound request loop.
5. **The federation paths peers actually ask for** — `PUT /v1|v2/invite/{roomId}/{eventId}` (so:
   no invite rejection or rescinding over federation), the specified
   `GET /v1|v2/state/{roomId}?event_id=` (this server registers the event id as a **path**
   segment, so a peer asking the specified way is answered with nothing), federation
   `POST /v1/publicRooms` (both public-room routes were registered at `/v3`), and the
   rejected-event bookkeeping that four Complement tests measure.
6. **Authentication that is not a password** — `/login/sso/redirect`, `m.login.token` issued by
   an identity provider, MSC2965 discovery, `POST /v1/login/get_token`. `/auth_metadata` answers
   a reasoned 404 today.
7. **Sync and timeline details a client feels** — `lazy_load` accepted and state served in full,
   `m.ignored_user_list` not applied to a timeline, no `state_after`, top-level `presence` and
   `org.matrix.msc3814.e2ee` sections declared and never filled, no `DELETE` on account data, no
   `m.fully_marked`, `/relations` without `recurse`, and the `timestamp_to_event` walk returning
   an event *after* the asked moment (`TestJumpToDateEndpoint`).
8. **An admin surface** — the reference has a Synapse-compatible subset (users list/get/create/
   deactivate/reset, rooms list/details/delete/force-join, purge, server notices). This server
   has four admin routes, `/_synapse/admin/v2/users/{id}`, and the CLI.
9. **The MSC surface and the quality of life around it** — delayed events (MSC4140), thread
   subscriptions (MSC4306), invite filtering (MSC4155), poll push rules (MSC3930), relation
   filters in `/messages` (MSC3874), account-data deletion (MSC3391); a full-text search index
   instead of substring matching; `m.room.retention`; fuzz targets; a load harness.


---

## Findings of 2026-11-18 — three of them cost a Complement run each

- **An `/messages` response has to be able to say it is finished.** `end` was in every answer,
  including the empty page at the start of a room, where it repeated `from`. The specification's
  only way of telling a client the walk is over is the *absence* of the property ("If no further
  events are available ... this property is omitted from the response"), so a client that obeys
  the specification — Complement's `TestMessagesOverFederation` does, in a loop with no other exit
  condition — asks for the same page forever, and each ask re-walks the room. Symptom on the
  server: one core at 100% for the rest of the suite's timeout, no log lines. The walk now fetches
  `limit+1` and never shows the extra row; that row is what it knows "beyond" from, and a page
  bounded by `to` ends at its bound.
- **A token an endpoint never looks for is still a token that works.** `POST /v3/refresh` answered
  `M_UNKNOWN_TOKEN` to every client that obeyed the specification, because it read the credential
  from the query string while the specification puts it in the JSON body — `{"refresh_token": "..."}`,
  or the older `{"access_token": "..."}` holding the same value. The case that proved it was filed
  against the wrong feature: `TestTxnIdWithRefreshToken` reads as a transaction-id failure and never
  got as far as the transaction id. The query parameter is still read when the body named nothing, and
  nothing that read the document sends one — a token in a URL is copied into every log between the
  client and the server.
- **A suite that cannot finish produces numbers nobody can disbelieve.** `docs/TODO.md` claimed 95
  green of 106 while `docs/COMPLEMENT.md` recorded that the same package "did not finish in its 40
  minute budget" — the figure cannot have come from one run, and the honest one (78 of 106, the
  package finishing in six minutes) only appeared once the hang was gone. When a suite has a test
  that never returns, every number in the file next to it is suspect; fix the hang before trusting
  the tally.
- **The Complement deployment runs without invented rate limits.** The suite says nothing about
  rate limiting and sends in bursts — `TestMessagesOverFederation` alone puts 300 events through
  one room — so answering any of them with `M_LIMIT_EXCEEDED` fails a test for a reason the
  harness never asked about. `deploy/complement/entrypoint.sh` passes `-no-rate-limit`;
  `LATTICE_RATE_LIMITING_ENABLED=true` puts them back for whoever wants to measure them. Same
  agreement Complement keeps with Synapse through its configuration.
- **`unsigned.transaction_id` belongs to a device, not to a user.** It is the reader's own note
  about a send it made — how a client that lost the answer to `PUT /send` recognises the event —
  so it is stored with the device that wrote it (`persist.Txn.DeviceID`, indexed with the event id)
  and looked up per reader by user *and* device, one batched query per page
  (`Service.transactionsFor`). It is served on `GET /rooms/{id}/event/{id}`, the `/sync` timeline
  and a page of `/messages`, and to nobody else: another device of the same user gets silence,
  which is also why the device is part of the query rather than a filter applied after it.
- **`TestMessagesOverFederation` is now a real failure, and it names a real gap.** It used to hang;
  now it walks the room, and the room's early history is not there: a member who joined after the
  events were written is not given them, because nothing backfills a late joiner's `/messages` from
  a peer. That is the backfill gap, not a pagination bug, and it is the same shape as the queue's
  "gap filling both ways" line.

- **MSC4115's `unsigned.membership` is about the reader, not the sender.** The message alice wrote
  before bob joined reads `leave` to bob and `join` to alice, and a client cannot reconstruct it
  afterwards: a room that opens its history at the join never shows the membership events that would
  have said so. No state-at-event storage was needed — the room's own `m.room.member` events in the
  order it applied them are one person's membership history, and the history gate already read them
  to decide whether an event may be shown at all. That reading became a shared `membershipTrack`, and
  an event is answered by the last change at or before its own stream position, `leave` before the
  first. Served by the `/sync` timeline, its leave sections, `GET /messages`, `GET /event` and
  `GET /context`.
- **The user directory was public-rooms-only, and answered `null`.** `results` is a required
  property, so an empty answer is `[]`; and because the candidates were the members of public rooms,
  the people of a private room were findable by nobody — including each other. A public room now
  opens its members to anybody and a room the searcher stands in opens them to the searcher, with up
  to three rooms named per entry. What an entry *displays* stays the account-level display name: a
  name chosen for one room is that room's business, so it is neither returned nor matched on. Doing
  the room-specific names properly means indexing them per room and matching a searcher only against
  the rooms they share, which costs a state read per shared room and is not yet built — Synapse does
  it, and `TestRoomSpecificUsername*` does not ask for it.

What is next at the front of the queue, in the order it reads cheapest-first: `GET /rooms/{roomID}/members?at=<sync token>`
— membership at a sync position, which the `membershipTrack` above is half of, and which
`TestGetRoomMembersAtPoint` waits on — then backfill for a late joiner, the gap
`TestMessagesOverFederation` now names, which needs a federation read this server has never made.
The six names that fail inside `MustSyncUntil` are still untriaged and belong before either.

## Findings of 2026-11-18, evening — a room that cannot be verified, and what waiting for it costs

Joining `#iaa:peer.example.org` from a real deployment produced a log full of lines like these and a
client that sat on "Joining…" for minutes:

```
federation: the state of !hezP…:peer.example.org carries $abW…, which this server cannot verify:
  the signing key ed25519:a_SkHH of rixo.nl could not be used:
  requesting /_matrix/key/v2/server?origin=lab.example.org from rixo.nl:
  dial tcp: lookup rixo.nl on 169.254.1.1:53: no such host
```

- **A room keeps the signatures of servers that stop existing, and one of them was enough to shut
  the room.** `rixo.nl` and `tessera.oele.net` no longer resolve; `home.operator.nl` times out; the
  state of one room carried events signed by each. Lattice asked only the server that signed an
  event, which is the specification's *first* step, and stopped there. What that costs is worse than
  a refused join: an unverifiable state event is left out of an applied join (`fedjoin.go`, "what
  this server cannot verify, it leaves out of the state it keeps"), so the room is joined with
  holes — and every later gap-fill then reports a disagreement with the peer about exactly those
  state keys (`peer.example.org and this server disagree about m.room.member/@…: this server keeps $…
  and will not take $… from a snapshot`), while the peer refuses what this server forwards for them.
  A room in that state does not heal: it has to be left, forgotten, and joined again once its events
  can be verified, because `ForgetRoom` refuses while joined and stored state is not re-verified.
- **Keys of a peer that cannot publish them now come from a key server, and the peer is still asked
  first.** `-key-perspectives` (default `matrix.org`) names the servers asked `POST
  /_matrix/key/v2/query` after the peer's own answer failed or could not be believed. The answer is
  held to the same discipline as the peer's: the document must name the server asked about and be
  signed by the keys it publishes, or it is refused. A key server is a source the operator named — it
  can relay keys and cannot invent a signature, since an event is only ever believed when the key it
  names verifies it. What is *not* done yet: verifying the key server's own signature over the query
  response, which is what would stop a tampering middlebox between this server and the key server it
  trusts over TLS.
- **An expired document is believed for the moments it covered, and for nothing newer.** The naive
  rule — refuse any document past `valid_until_ts` — is what makes a dead server unverifiable, and
  believing it without a bound would let a key retired in 2021 sign today's traffic. So the clock is
  compared against the event: `VerifyKeyOfAsOf(server, keyID, origin_server_ts)` accepts a stale
  document up to its own expiry, and a live request (a signature over *now*) still refuses it. An
  event that names no timestamp is judged as of now, because an expired key is not a generous reading
  of a missing field.
- **The waiting was the other half of the bug, and the uglier one.** Every one of those fetches used
  the transport's transaction timeout — thirty seconds each — no memory of a failure existed, and
  verifying a room means verifying a hundred events at once, each fetching on its own. Five
  unreachable names turned one join into minutes of timeouts, per event. A key document is now
  fetched under its own ten-second budget, one fetch per server is in flight at a time, and a failed
  attempt is remembered with a doubling hold-back (thirty seconds to five minutes) so the next caller
  is answered from memory. That turns "one dead server" from a per-event tax into one short wait.
- **`dial tcp 45.137.205.246:443: connect: connection refused` for a peer whose name is this box is
  a deployment fact, not a peer's fault.** Container networks often cannot reach the host's own
  public address, and a server that cannot reach `matrix.example.org` from inside a podman network
  falls back to port 8448, gets nothing, and writes a log line that reads like the peer is broken —
  or, when it lands on its own listener, like the peer's certificate is wrong. `--network=host`, or
  `--add-host=<name>:host-gateway` per name, is the fix; the log now says which address it settled on
  being unable to delegate, which is where an operator looks.

## Finding of 2026-11-18, late — the number that was wrong was the waiting

The same room produced a second bug, and this one was hiding in a log line an operator would read as
"the internet is bad today":

```
federation: rixo.nl is not answering, transaction l-…-nv4L6HNGMXO2 (0 PDU(s), 3 EDU(s))
  retried in -15278539382ms: … dial tcp: lookup rixo.nl …: no such host
```

- **A negative wait is the tell, and the unit was the crime.** The backoff drew its random shave in
  nanoseconds and subtracted it as milliseconds:
  `delay -= time.Duration(n.Int64()) * time.Millisecond` with `n` already a nanosecond count. At the
  ten-minute ceiling that is a subtraction of up to four and a half *years*, so `next_try` landed far
  in the past and the promise "asked again in a while" meant "asked again on the next flush" — every
  second, forever, for a server whose DNS record no longer exists.
- **No backoff does not merely waste time; it starves the peers that answer.** One pass takes a
  bounded number of destinations, ordered by the oldest queued work, and dead servers hold the oldest
  work: their ephemeral backlog predates everything a live peer is waiting for. So five gone-away
  servers occupied every slot of every pass and a room's message to a server that was *alive* was
  never picked up. The symptom an operator sees is a message that never arrives with no error about
  the destination it was addressed to — because nothing was ever attempted to it.
- **The pass bound has to bound the pass.** `DueDestinations` reads two sources — destinations with
  queued items, and destinations whose outstanding transaction has reached its retry time — and the
  limit applied to the first alone, so a pass could be longer than the caller agreed to. It now
  applies to the combined list, and queued events are preferred over ephemeral messages: a device
  list update owed to a server that stopped existing is not a reason for a message to wait.
- **`OutboxRepo.Prune` is written and not wired.** Backlog that a peer will never receive is kept
  forever today, which is harmless in one room and permanent in the one that holds members of servers
  that have disappeared: those device list updates are re-queued and retried indefinitely. Leaving,
  forgetting and rejoining such a room removes the reason to queue them; the alternative is the prune
  the repo already offers, run on maintenance.



## Findings of 2026-11-20 — the ten names nobody had read yet

`docs/TODO.md` carried ten Complement names labelled "not triaged". Each was run **alone**, with its own
170 s timeout, against Complement `7b38a63` and the image built from `main` @ `8c98333`. All ten are red
alone, so not one of them was a parallel-run artefact. What each is waiting for is now a sentence, not a
question mark; the durable part:

- **Three names, one cause, and the cause is a decision.** `TestSync`, `TestMembersLocal` and
  `TestPresenceSyncDifferentRooms` all die inside `MustSyncUntil` on `presence.events` — empty or absent.
  Presence is stored and answered per user and never streamed, so a checker that waits to *see* someone
  come online can never fire. And the 2026-11-04 note that kept this looking like flakiness ("`TestSync`
  times out in a parallel run while passing alone") is simply no longer true: it fails alone, in 22 s, on
  presence. The long-poll wake-up is not what keeps it red.
- **An unknown push rule kind is a rule that is not there, not a bad request.** Measured on a live server
  in the same session: `GET /pushrules/global/postcontent/<rule>` answers
  `400 M_INVALID_PARAM: unknown push rule kind "postcontent"`, while `GET /pushrules/global/content/<nosuchrule>`
  answers `404 M_NOT_FOUND: no such rule`. Complement's thread cases ask exactly that question to
  *discover* whether MSC4306's rules exist — they tolerate the 404 and move on — and so they die in their
  own setup on the 400, before a single threaded receipt is sent. A kind is a namespace; asking for a rule
  in a namespace this server does not have is the same question as asking for a rule that is absent.
  `postcontent` itself is still unimplemented, and that remains the real work behind
  `TestThreadedReceipts` and `TestThreadReceiptsInSyncMSC4102`.
- **`POST /keys/upload` validates nothing and says 200 while doing it.** Measured on a live server: a
  `device_keys` object carrying only `user_id` and `device_id` — the required `algorithms`, `keys` and
  `signatures` absent — is accepted with `200 {"one_time_key_counts":{}}`, and so is one whose `user_id`
  names a **different user** than the caller. The suite wants `400 M_BAD_JSON` and `400`. That is not
  test-sensitivity: an unverifiable key document now sits in the database and will be handed to every peer
  that queries it.
- **`/keys/query` is the one place where the suite is stricter than the specification.** Asked about a
  user with no devices this server answers `{"device_keys":{}}`; the sub-case "query for user with no keys
  returns empty key dict" asserts `device_keys.<user>` exists and is an object. v1.19's wording (under
  `failures`) says that a user reached but unknown records no failure and is instead *"missing from the
  `device_keys` result"* — which reads as a defence of the answer we give. The case carries a `// sytest:`
  comment, so it is an inherited expectation, not a protocol requirement: match it in one line, or record
  the refusal. Calling it a protocol gap would be the wrong kind of honest.
- **`/sync` carries neither a room `summary` nor a global `account_data`, and each costs a name.**
  `TestRoomSummary` reads `rooms.join.<room>.summary` for `m.joined_member_count` / `m.invited_member_count`
  and gets nothing; `TestPushRuleRoomUpgrade` waits for top-level `account_data.events` and never sees it,
  so the push-rule carry-over across a room upgrade — what that case is actually about — is never reached.
  Both are response-shape work in the sync builder, and each one *un-masks* its case rather than fixing it.
- **`/threads` answers in the right order without the bundle.** `TestThreadsEndpoint` compares
  `event_id` against `unsigned."m.relations"."m.thread".latest_event.event_id`; the root arrives at the
  right index with no `unsigned` relation at all. The ordering is done; MSC3856's bundling of the latest
  reply (and with it the per-thread `count`) is what is missing.
- **`TestSyncTimelineGap` is green where it argues and red where it asks.** Its `incremental` and `full`
  subtests pass — the `limited` flag this name used to stand for is closed. The parent fails because the
  mock federation server runs with `UnexpectedRequestsAreErrors=true`, and Lattice probes
  `GET /federation/v2/state/{roomId}/{eventId}`, then `v1/state/…`, then the `v3/state/{roomId}?event_id=`
  query form (`internal/service/fedgap.go:415`), none of which the manifest lists. It should not have to
  ask: `MustJoinRoom` delivered the state in the join response. Real peers pay those three round trips per
  join today, so this is an efficiency finding that happens to show up as a red name.
- **Running Complement from inside the pi-courier bridge needs a transient scope.** Rootless podman refuses
  under the bridge's unit (`cannot re-exec process to join the existing user namespace`) — `NoNewPrivileges=true`
  blocks the setuid id-map helpers — and the identical command works from a plain shell. `systemd-run --user`
  starts the run outside that cgroup and everything behaves:
  `systemd-run --user --collect --unit=lattice-csapi --setenv=DOCKER_HOST=unix:///run/user/1000/podman/podman.sock --property=TimeoutStartSec=45min /bin/sh <script>`.
  Keep the default `Type=simple`: with `Type=oneshot` the `systemd-run` call itself blocks until the suite
  finishes, which is not what a run you mean to watch wants.

## Findings of 2026-11-22 — the re-marshal class, found in the store path

- The pass-through is centralised here, so retry's per-endpoint version of the bug cannot recur
  endpoint by endpoint. `persist.Event.Matrix()` (`internal/persist/event.go:118`) copies `origin`,
  `hashes`, `signatures` and `unsigned` out of the event's `JSON` column and sets `Stored` to those
  bytes; `matrix.Event.MarshalJSON` (`internal/matrix/event.go:119`) then serves `Stored` verbatim,
  adding only `event_id`, `room_id` and this server's `unsigned`. `Stored` is deliberately unset for a
  redacted event: the stored copy still contains the content the redaction destroyed.
- What it does not centralise is **which bytes land in that column**, and there the bug class is live.
  An event this server creates stores `matrix.CanonicalJSON(signed)` (`internal/service/dag.go:198`). An
  event **received over federation** stores `matrix.Encode(pdu)`
  (`internal/service/fedapply.go:328` and `:546`) — and `matrix.Encode` is plain `json.Marshal`
  (`internal/matrix/event.go:384`), which escapes `&`, `<` and `>` as `\u0026`, `\u003c`, `\u003e`.
- Measured with the two encoders on one PDU whose body was `Tom & Jerry <3> a<b`: the canonical encoder
  reproduced the bytes it was given, `Encode` did not — same keys, same numbers, three escapes per
  special character. So an inbound event carrying any of those characters is stored, and later served,
  as bytes its origin server never signed: `sha256` in `hashes` will not match for anyone who checks,
  and the signature covers those same bytes.
- Why it stayed invisible. Verification at accept time works on the parsed PDU rather than on the stored
  column, so nothing fails on the way in. The client-API suite is single-server. No test we run has ever
  handed a `&` to a second server and asked it to verify what came back.
- The fix is one encoder at two call sites. What makes it a step rather than a grep is the test: accept a
  PDU whose content carries `&`, `<` and `>`, then check that the bytes this server serves hash to the
  `sha256` the peer sent. Rows already stored keep the escaped copy; the bytes are gone and cannot be
  recovered, so this is a fix for what arrives from here on.
- Fixed the same day. `signedForm()` (`internal/service/fedapply.go`) is now the one place that decides what
  bytes a received PDU is kept as, and both call sites use it. `TestAnArrivingEventIsKeptInTheFormItWasSignedIn`
  delivers an event reading `Tom & Jerry <3> a<b` across the two-server cluster and asserts three things: the
  copy holds the characters it was sent, the copy re-encodes to itself, and it matches what the origin server
  kept. Reverting the encoder fails it on the first two, which is what makes it a test. `go test ./...` is
  green, and the server-server suite re-measured against the built image is **78 green, 13 red** in 319 s —
  the same thirteen names as the recorded baseline, so the intake path changed nothing a peer could see.
- A related comparison, learned from the test failing for the wrong reason. The copy the **origin** server
  keeps carries `event_id`; the copy a **receiving** server keeps does not. That is allowed: a room version 3
  and later event does not carry its own id, so a server writes one into its own copy for its own clients, and
  anyone comparing two servers' copies has to drop the id before comparing.
- Method, the cheap kind. A commit id read out of another clone of this project named a commit `main`
  does not have, and it took a re-check to notice. `git cat-file -e <id>^{commit}` costs nothing; run it
  against **this** repository before citing a commit. Nothing wrong reached these docs.

## Findings of 2026-11-22, afternoon — a client speaking the dialect from before the MSC closed

- Reported by the author of smaltino, and it arrived as a symptom rather than as a bug report: the
  room list's preview stops updating against lattice, while the same build against their own two
  test servers is fine. The client is matrix-rust-sdk 0.19.1 on ruma-client-api 0.25.2, so the
  question was which of the two is holding a superseded wire shape.
- Read from ruma's own `sync_events/v5.rs`, which is what shipped in 0.25.2: the endpoint metadata
  points at `/_matrix/client/unstable/org.matrix.simplified_msc3575/sync` and is documented as
  MSC4186, but `pos`, `timeout` and `set_presence` carry `#[ruma_api(query)]`, `required_state` is
  `Vec<(StateEventType, String)>`, the window is `ranges: Vec<(UInt, UInt)>`, the filter is
  `is_invite`, and the room answer is read as `invite_state` plus flat `notification_count` and
  `highlight_count`. Every one of those is the shape from before the MSC closed: MSC4186's
  appendix lists them as its changes from Synapse v1.151.0 — point 8 moves the URL parameters into
  the body, 7 changes `required_state`, 9 turns `ranges` into one `range`, 11 renames `is_invite`,
  2 renames `invite_state` to `stripped_state`, 15 deletes the two counters.
- The symptom is point 8. The body carried no `pos`, lattice looked in the body, found nothing, and
  opened a fresh connection on every poll. Measured with the query token ignored: a room already
  sent on the connection comes back `initial: true` with 2 timeline events where only 1 is new —
  that is the failure text `TestSlidingSyncReadsItsParametersFromTheURL` now carries, so the claim
  stays checked. A client whose every response is initial has to redraw the whole list each round,
  which is what "the preview stops keeping up" looks like from the outside.
- What was changed is the placement of three parameters and nothing else: `readSlidingQuery`
  (`internal/api/sliding.go`) fills `pos`, `timeout` and `set_presence` from the query **only where
  the body left them out**, so a request that names a parameter in both places is read as the spec
  describes it. A bad value in the query is a bad value like any other, `M_INVALID_PARAM`, because
  `set_presence` was already checked that way in `checkSlidingRequest`.
- Why this one and not the other five. The MSC is not consistent about `set_presence` itself —
  changelog point 1 adds it as a URL parameter and point 8 moves the parameters to the body — so a
  server that reads it from either place is not inventing a dialect. And the endpoint already reads
  the sliding-sync proxy's `$ME` and `$LAZY` state-key tokens on the same grounds: reading an extra
  placement costs nothing, requires nothing of a client that sends the spec form.
- What was deliberately not done: accepting `required_state` as pairs, or `ranges`, or `is_invite`,
  and above all answering `invite_state` beside `stripped_state`. Those are not placements but
  shapes, and answering in two shapes at once puts a superseded field on the wire for every client
  of the endpoint. The clean fix is upstream in ruma, whose v5 module claims MSC4186 and sends the
  prototype; the client's author was offered that route and the maintainers of the client decide
  whether to carry a patched ruma. If lattice grows the shim later, it belongs on the unstable path
  only, behind a name, with the dialect a connection arrived in logged once.
- The same afternoon measured the rest of the dialect, and it was worse than a stale preview: a request
  carrying `required_state` as pairs was refused outright, `400 M_BAD_JSON`, in a list and in a subscription
  alike. So a client that sends the proxy shapes is not silently mis-syncing, it cannot sync at all — which
  is the good case, because it complains. Two others do not: `ranges` and `is_invite` were answered `200` and
  then ignored, `ranges` read as "no window" so the whole filtered list came along, `is_invite` as "no filter"
  so a list that wanted only invitations got everything. A field accepted and dropped is the failure mode to
  design against; a `400` at least says so.
- What was built, all of it on the request side: `required_state` in either of its shapes, `ranges` read as the
  window its pairs cover, `is_invite` answered as `is_invited`. `SlidingRequiredState.UnmarshalJSON`
  (`internal/matrix/sliding.go`) is the whole of the shape work, `SlidingSyncList.Window` and
  `SlidingRoomFilter.WantsInvite` the whole of the other two. What is still not done is on the answer side —
  `invite_state` beside `stripped_state`, and the two counters MSC4186 deleted — because that writes a
  superseded field into every response of the endpoint rather than tolerating one more request.

## Findings of 2026-11-23 — which release is running is not answerable from the server

Confirming v0.2.5 live meant reading image ids. `GET /_matrix/client/versions` returns `versions`,
`unstable_features` and `default_room_version`; `service.ServerVersion()` ("Lattice/0.2.5") has no
caller; the startup banner names settings and a listen line but no version. The release rule in
"Packaging, the image, and the release tag" — an image tagged `0.2.0` that answers `0.1.0` costs a
week — presumes an answer that is not there. Synapse and Construct include a non-spec
`server_version`, and clients and proxies paste it into bug reports, so one more field would make
the tag guard mean something over the wire. Queue item F.

**Closed 2026-11-24.** `/versions` answers `server_version: "Lattice/<version>"` — the shape Synapse
has always answered with, and the same string the release job compares against `LatticeVersion`, so
that guard can now be contradicted over the wire instead of being a check nobody can complete. The
Go runtime moved to the startup line, which names version and runtime, because the wire value is
the one that ends up pasted in a bug report. The compat test asserts the field against the constant,
which ties the three places the number lives — constant, tag, wire — into a single claim.

## Findings of 2026-11-24 — two answers that described the wrong thing

Two small ones from the same lab, both about a server that answered a question it was not asked.

**Presence of a user who does not exist read as somebody who was just active.** The route checked
that the user id belongs to *this domain* and then reported the no-record answer: `offline`,
`currently_active: false`, `last_active_ago: 0`. A name with no account behind it is not an idle
person, and `last_active_ago: 0` is the worst possible filler for a person who never existed - it
reads as "a moment ago". Synapse and asaroton answer `404 M_NOT_FOUND`, and a client that gets an
answer here shows the stranger as somebody present; with the 404 it says "nothing known". The check
is now `UserExists`, which is also what a remote user still trips, so the one behaviour nobody
disagrees about stayed: presence of another server's user is not this server's to claim.

**A room with no backed up keys was reported as missing.** `GET /room_keys/keys/{roomId}` answered
`404 M_NOT_FOUND` when the room had no sessions, and the spec reserves that status for a backup
*version* that does not exist. The consequence is larger than the field: a client restoring keys asks
for every room it is invited to, before it knows whether that room has anything, so one empty room
ended the restore. Synapse answers `200 {"sessions": {}}`, so that is the answer now, and the 404
moved to where absence actually lives - the version - which the service already distinguished on its
own.

The shared shape is worth naming: both handlers treated "no rows" as "no such thing". For a client
those are opposite statements, and only one of them is an error.

## Findings of 2026-11-24 — a private read receipt reached the whole room

A receipt of type `m.read.private` is, per the receipts section of the spec, "only sent to the user
who sent it". Lattice accepted the type, stored it correctly, and then delivered it to every other
member of the room - measured in the classic `/v3/sync` ephemeral events, in the `/v4/sync` receipts
extension, and on the `org.matrix.simplified_msc3575` path. A user who turned "do not share read
receipts" on was shown as having read everything, everywhere: a privacy fault whose storage half was
never wrong.

What makes it worth writing down is where the rule already lived. `GET /v1/rooms/{roomId}/receipts`
filtered private receipts of other users correctly - so the server had the rule, written once, in a
handler, and the sync paths had never heard of it. A visibility rule that belongs to *who is asking*
is not a property of the stored row, and every reader of that row is a place the rule has to be
stated again. The fix threads the viewer into the one function that builds `m.receipt` ephemeral
events for both sync shapes, so there is a single place left to be wrong in.

Federation was already clean, and that was checked rather than assumed: the receipt EDU a peer is
sent is built only for `m.read` (`queueReceiptForPeers` returns early for any other type), so no
private receipt ever left this server. Worth recording because the next reader of this section will
wonder, and because the fault was never "the room was told", only "other members' syncs were told".

## Findings of 2026-11-24 — the field was stored and still never arrived, twice

The pusher fix was half done, and the reporter caught it: `device_display_name` came back as the
device id. Reading the write path again found two bugs, neither of which the first test could see.

**An update list is a field list.** `Set` writes with `ON CONFLICT … DO UPDATE SET` over an
explicit column list, and that list was written when the row had fewer fields: it named `app_name`,
`device_id`, `lang`, `data`, `active` and the timestamps, and no name column. A first registration
inserted the name; every registration afterwards - which is what a client doing its normal startup
does, and what a probe reusing a pushkey does - updated everything except the name. So the row kept
the name of whoever first claimed that pushkey and app id, and a row predating the column stayed
nameless forever, which the read-side fallback then dressed up as a device id. A storage layer that
takes a column list per call is a second place where the spec's field table has to be walked, and
"the field is in the struct" proves nothing about it.

**A pusher was not owned.** The unique scope was `(push_key, kind, app_id)` with no user, and the
same update list named `user_id`. Registering an endpoint another account already claimed therefore
updated that account's row and moved it - Alice's list went empty while Bob saw a pusher named after
her phone. Anyone who could guess a pushkey could take over a stranger's notifications. Synapse keys
a pusher by user, app id and pushkey; the scope now does too.

The repair for an existing database is not free: `AutoMigrate` adds a missing index and never
rewrites an existing one, so the model asking for a fourth column changes nothing on disk. A
`RepairPusherScope` step drops the old index and recreates it, following the `backfillStateFlags`
precedent. It is load-bearing rather than tidy - with the old index in place, the new
`ON CONFLICT` target matches no constraint and every `Set` fails - so the unit test writes a
database of the old shape and opens it as the field would.

The repair runs one way, and that is worth knowing before a release is rolled back. The previous
binary's `ON CONFLICT` target names the endpoint without an owner, which matches no constraint once
the wide index is in place, so after this version has opened a database nobody can register a pusher
on an old binary until the narrow index is put back by hand:

```sql
DROP INDEX IF EXISTS "uq_pusher_scope";
CREATE UNIQUE INDEX "uq_pusher_scope" ON "pushers" ("push_key", "kind", "app_id");
```

That statement fails when two accounts have meanwhile registered the same endpoint - which is the
point of the fix - so a rollback after that also means choosing which of the two rows survives.

And the habit the report should have taught the first time: the test inserted two pushers and read
them back, which exercises the insert path and nothing else. A write path with both an insert and an
update branch needs a case that arrives twice - and a resource with an owner needs a case where
somebody else asks for the same one.

## Findings of 2026-11-24 — a Required field the server never had

`GET /v3/pushers` answered every pusher without `device_display_name`, and the Matrix Rust SDK
refuses to read the list at all: "missing field `device_display_name`". Seven of the Pusher object's
fields are Required by the spec, and a strict reader does not degrade a missing one to unset — it
rejects the object, which here meant the client's whole push settings screen.

This is not the `omitempty` bug class and no amount of tag-reading would have caught it: the server
never accepted the field into storage. `POST /pushers/set` picked eight keys out of the body and left
that one on the floor, so the row had nothing to answer with. Two habits follow. Where a route
accepts a documented object, the storage shape should be walked against the spec's field table once,
and where a field is Required, its absence should be a test rather than a reading — the new
compatibility test asserts the presence of all seven fields on every pusher the list returns.

Because `POST /v3/pushers/set` and `GET /v3/pushers` are the same object on the way in and the way
out, the field is stored verbatim rather than derived from the device: a device that is renamed after
the fact should not rewrite a notification endpoint registered under the old name. The device is the
fallback, not the source — used when a client omitted the name, and equally when a row predates the
column, since `AutoMigrate` adds columns without filling them. The two genuinely optional fields
(`profile_tag`, `device_id`) stay absent rather than empty, so a client matching `device_id` against
its own session is not told that `""` is a device.

## Findings of 2026-11-24 — `limited` measured the room, and widened state was filtered out again

Two sliding sync faults from the same reporter, both in the delta machinery, both invisible in the
tests written before them because each needed a room with history in it.

**`limited` said true for every room deeper than its window.** The field was
`total > len(window) || (!initial && total > known.TimelineCount+countAfter(...))`, so the room's
size entered the judgement on every later response: one new message in a room with six events came
back `limited: true`, and a client that believes the field drops its timeline and goes paging - on
every message, forever. MSC4186 words it as "more events **since the previous sync** than were
included in the `timeline` field, or that the client should paginate to fetch more events", so: on
an update only the events that arrived and did not fit count (`slidingWindow` reports that beside
the window now), and on a first sight of a room the history behind the window is exactly what the
client is being told to go and fetch, so `total > len(window)` stays there. Measured: initial
`limited: true` in a room deeper than the window (unchanged, and right), `limited` absent after one
new message (it was `true`), `limited: true` again for five messages into a window of three.

**A subscription asking for state the connection had never seen got none.** The state delta skipped
every row older than the connection's position, which is correct for state the client holds and
wrong for state it only asked for this round: a room's `m.room.name`, `m.room.create` and
`m.room.topic` are older than almost any connection, so widening `required_state` - the normal way
a client opens a room it has been showing in a list - answered with nothing. MSC4186 lets the server
skip state the client "has previously seen", and this client had seen none of it.

The fix exposed a second bug on the way. The connection's record of shown state was **replaced** by
each response's sent set, so `slidingWasSent` really meant "shown in the last response". Sending old
state on that record would then repeat it every round, since the next round forgets the round before.
The record is cumulative now: what was sent, plus what was sent earlier and the room still stands
behind; keys whose state disappeared are dropped, which is what the stub half reads.

Worth keeping beside each other, because the two halves of `limited` pull opposite ways and only the
MSC settles them: it is deliberately `true` on a first sight of a deep room (the client must page),
while on an update it is deliberately `false` unless something was left out (the client must not). A
server that gets either half wrong is wrong in a way that costs a client a round trip per message.

## Findings of 2026-11-24 — an extension scoped to the rooms already reported reports nothing

Typing, receipts and room account data were unreachable in sliding sync, and the long poll waited
out its timeout while agreeing that nothing had happened. The scope of those three sections was
derived from the response: `slidingExtensionRooms` walked `response.Rooms`, and a room that has
nothing else to say has no entry in a response. So the sections were asked about an empty set,
answered empty, reported "no movement", and the poll slept. Measured: 5.003 s of waiting for a
typing notification that had been posted 5 ms earlier, and the same empty
`{"typing":{},"receipts":{}}` on a request that did not wait at all.

MSC4508 says the scope in so many words, and it is worth the sentence because it is the whole
difference between a feature and a dead branch: "a room being in scope does _not_ require the room
to have an entry in the `rooms` section of the _response_: a room within a list's range is in scope
even if the room has no other updates to send". The scope is the connection's window and its
subscriptions - which the server had already computed a dozen lines earlier as `plans`, and then
threw away for this question.

The fix was checked against the whole client-API suite, not only the new test: 83 green of 106, 2
skipped, the same 21 red names as the 2026-11-20 list — and one name that used to be on it.
`TestPushSync` passes since the push rule set began travelling as `m.push_rules` account data (the
v0.2.7 work); its first assertion reads exactly that, so the gain was a side effect of closing a
different gap and only showed up because the full package was run for once.

Two consequences the sections disagree about, both from the MSCs:

* typing and receipts stay with the rooms the user is **joined** to, as ephemeral events have
  always been, while MSC4186 deliberately keeps rooms the user left or was kicked from in the
  lists - reporting them would leak read activity from a room the client can no longer read;
* room account data answers whatever the membership is, because MSC4548 says a user can set it for
  an invite or a knock.

The `lists` and `rooms` keys are now read per extension as well. They used to be read once: the
first extension that carried a restriction quietly narrowed the other two.

**The shapes the report asked for are the old ones.** It cites MSC3961, MSC3960 and MSC3959, which
the accepted extension MSCs superseded, and lists the Synapse shapes (`m.typing` wrapped, an
`m.receipt` event per room). On `/v4/sync` the accepted text wants the bare values, which is what
this server answers and what that same reporter asked for two days earlier; the unstable path still
answers the wrapped form. One extra key survives on purpose: the typing value carries
`typing: true` beside `user_ids`, because that is the content of the `m.typing` event the section
is derived from, and the MSC's table lists `user_ids` without forbidding a neighbour.

## Findings of 2026-11-24 — push rules were never account data

The `/sync` answer had a `pushrules` field of its own, filled on the first sync only, and its own
comment promised that "changes arrive as `m.push_rules` account data". Nothing wrote such a row:
the rules live in their own table, and the account data section carried only what a client had put
there. A second device therefore never learned that the first had changed a rule, and a client
that reads its rules where MSC4548 says they are read nothing at all. MSC4010 (merged 2024-03-03)
is the authority for both halves: a change made through `/pushrules` "is sent to all clients via a
`m.push_rules` event in the `account_data` section in the next `/sync`", and that type — like
`m.fully_read` — is the server's to write.

The write half is not a nicety. Before MSC4010 a client could `PUT` its own `m.push_rules`, and
Synapse accepted it: the stored blob shadowed the real rule set in every sync, while the server
went on evaluating the rules the client was no longer being told about. Lattice accepted it too,
on the global and the room route alike. Both now answer the 405 the spec documents, with the
`M_BAD_JSON` errcode the spec pairs with that status — an odd pairing, and it is the spec's, not an
invention. Reading stays allowed, and the read marker keeps writing its own `m.fully_read` through
the service, which is why the guard belongs at the HTTP edge and not in the service.

The rule set is a projection, rewritten whole by every mutator: the table stays the thing that
decides whether an event notifies, and clients replace the content they hold for a type, so a
partial entry would leave each of them merging rule lists.

**What it moved, measured.** `TestPushRuleRoomUpgrade` in Complement used to fail because the
section it reads did not exist. It now reads the `m.push_rules` entry and gets past that, and fails
one step further on: after an upgrade it waits for a `room` rule naming the new room id, and
Lattice keeps only the old id. The red is now the missing push-rule transfer of MSC2313, not a
missing sync section — a smaller claim, and a different queue item.

**A number worth not trusting.** The account data extension is MSC4548. An earlier note in
`docs/TODO.md` guessed MSC4537, which turned out to be a profile-API MSC. Every extension in this
family has an MSC of its own now (4508 common and typing, 4538 to device, 4543 keys, 4548 account
data, 4551 receipts), so read the number rather than remembering the family.

## Findings of 2026-11-23 — a null where the spec asks for a list

The same Go pattern that erased `state_key` erased a whole encryption section. MSC4543's table
marks `device_unused_fallback_key_types` Required, type `[string]`, and writes that "an empty list
means the device has no unused fallback key" — so the answer is `[]` when there is none. Lattice
built it from a nil `[]string`, which `encoding/json` renders as `null`, and left `omitempty` on
the classic `/sync` field, which erases the empty list instead. Measured on v0.2.5: both sliding
sync paths answered `"device_unused_fallback_key_types":null`.

The blast radius is the reason a null is not a detail. matrix-rust-sdk decodes the `e2ee` section
as one structure, so refusing it also discards `device_one_time_keys_count` and the device lists —
and on the same connection, `to_device` stops being processed by the crypto layer, which is how a
client ends up never uploading keys. The reporter's own mending ("smaltino fixes it after the
fact") is a workaround, not a fix.

**The rule this leaves behind:** a `Required` field that is a list or a map needs an empty one,
never a nil. `omitempty` on a slice or map is only ever right for an *optional* field, and a nil
map marshals as `null` with or without it. Where a field is genuinely optional the repo already
uses `*string`/`*int` (`matrix/event.go`, `matrix/sliding.go`), so absent and empty stay
distinguishable; the same applies to `*[]string` if an optional list ever has to be answered.

### What MSC4538 adds, and what it does not

The to-device extension was reported alongside it (fault F2) and both halves check out against the
accepted text. Its table requires `next_batch` and `messages`; changelog point 3 counts returning
them under `events` as the Synapse v1.151 shape; its unstable-prefix section leaves that shape to
the unstable URL and asks for `messages` on the stable one. Lattice answered `events` on both.
Changelog point 1 is the one that loses data quietly: a `limit` that is not a positive integer must
be refused with `M_BAD_JSON`, while Synapse answered a zero with an empty section whose
`next_batch` acknowledged everything queued — so the client deletes messages it never received.
A `ToDeviceMessage` names `type`, `sender` and `content` in that table and nothing else, so the
sliding answer names exactly those three; it used to carry `origin_server_ts` beside them.

### What the report got wrong, in Lattice's favour

`device_one_time_keys_count` listing `curve25519: 0` and `fallback_curve25519: 0` for algorithms
the device never uploaded is not a fault. MSC4543: "A server MAY omit an algorithm whose count is
`0`… An explicit `0` and an unlisted algorithm are equivalent." Sending the zero is the safer of
the two, because that MSC's own changelog point 3 records matrix-rust-sdk treating an *unlisted*
algorithm as "unchanged" rather than zero — a client-side bug that an explicit zero survives.

### Earning the extension flags

MSC4508 asks a server to advertise each extension it answers as specified, under the `.stable`
flag, without waiting for the spec revision that carries it. `org.matrix.msc4543.stable` and
`org.matrix.msc4538.stable` are advertised from this commit, and the second is only true because
of it: before, the stable path answered the Synapse shape and the flag would have been a claim
the server could not honour.

### The two shapes that answer to it

The reporter was asked, and answered the same evening: smaltino reads `messages` on `/v4/sync`,
and only falls back to `events` when the strict read fails — logging it as a fault of the server.
That is the measurement the switch needed, so `typing` and `receipts` moved with it. MSC4508 wants
a room as the bare `{"user_ids": […]}` and MSC4551 as the bare `content` of an `m.receipt`, both
MSCs arguing that the wrapper adds nothing when the section can carry only that one thing, and both
leaving the wrapped event to the unstable URL. `org.matrix.msc4508.stable` and
`org.matrix.msc4551.stable` are advertised with it. A helper now makes that one decision once, for
both sections, from the URL the request arrived on.

What MSC4551 still asks for and Lattice does not do is its own item: its "Which receipts" rules
want a room's *initial* receipts — the receipts on the events of this response's timeline, plus the
requesting user's own receipts of every type, always — and receipts again whenever a room's entry
carries `expanded_timeline`. Lattice sends what changed since the request's `pos`, which misses the
own-receipts half a client needs for unread markers. Queue item A.

## Findings of 2026-11-23 — an invited room that arrives without a name

Reported against the live `v0.2.4` by a client author, and both halves are true.

- `StrippedStateEvent.StateKey` carried `omitempty`, and for `m.room.create`, `m.room.name` and
  `m.room.join_rules` the state key **is** the empty string — so the one field the spec marks
  **Required** disappeared for exactly the three events that name a room. Measured on all three
  surfaces before the fix: `/sync`'s `invite_state`, and sliding sync's `stripped_state` on both
  `/v4/sync` and the `org.matrix.simplified_msc3575` path. A lenient reader treats the event as
  unnamed state; ruma's deserialiser rejects it and drops it, which is how "never sees an
  invitation, and no room name even on `/v4/sync`" looked from the outside.
- Absent is not empty, and this is a class rather than a line: `omitempty` on a `string` field
  whose legal value is `""` is a wire bug. Where the field really is optional, the type is a
  `*string` (`internal/matrix/event.go:85`, and the `required_state` element in
  `internal/matrix/sliding.go:194`) — that shape says "not given" and "empty" differently, and
  keeps the empty value. Grep for `json:"state_key,omitempty"` before trusting another struct.
- The `/versions` half was also real, though not as the report guessed: MSC4186 names one flag,
  `org.matrix.simplified_msc3575`, and says nothing about a stable one. But matrix-rust-sdk
  (`crates/matrix-sdk/src/sliding_sync/client.rs`) reads two — `FeatureFlag::Msc4186` selects
  its `Version::Unstable` (the unstable URL), `FeatureFlag::Msc4186Stable` selects
  `Version::Stable` (`POST /v4/sync`), and its `Discover` builder prefers stable when both are
  advertised. Lattice serves the merged MSC on both paths, so it now advertises both flags and a
  discovering client lands on `/v4/sync`.
- Stock matrix-rust-sdk 0.19 still ignores `/versions` for this and posts the unstable URL with
  the pre-MSC field names — that is what its author described on 2026-11-22, and it is what
  Element X does today. It is no longer true of smaltino: as of 2026-11-23 it ships its own
  copy of the SDK with MSC4186-v4 support on top, so it does read `/versions`, and with
  `org.matrix.simplified_msc3575.stable` present it picks `POST /_matrix/client/v4/sync` and
  converts `stripped_state` to `invite_state` itself. Corrected by that author the same day,
  against my claim that no flag would move it: with the `state_key` fix, that flag is enough
  for smaltino. What remains for stock 0.19 clients is the open TODO item — `invite_state` on
  the unstable path, behind a config name — and it now has a clear trigger: a real user on
  Element X against Lattice.

## De zoekendialoog: dezelfde endpoint, twee protocollen

`POST /search` was gebouwd op een ontwerp dat nergens buiten deze repository bestaat:
de termen werden onder `search_key.term` gelezen en het antwoord droeg `hits`,
`limits` en `groupings`. Gemeten met twee bodies op een verse server: de
gepubliceerde vorm `{"search_categories":{"room_events":{"search_term":"kiln"}}}`
werd `400 M_INVALID_PARAM "at least one search term is required"`, terwijl dezelfde
vraag met `search_key` `200` gaf. Geen enkele cliënt die de specificatie volgt kon
dus zoeken, en de tests van dit ontwerp verborgen dat. De ontwerpvorm is
verwijderd; wat overblijft is de specificatie.

Het body-lezen is nu: `search_term` (teken of lijst), `escape_regex`, `filter`
(`rooms`, `not_rooms`, `types`, `not_types`, `senders`, `not_senders`), `keys`,
`order_by` (`rank` of `recent`), `limit` en `next_batch`. Het antwoord is
`search_categories.room_events` met `count`, `highlights`, `results` (`event_id`
en `rank`) en `next_batch`. Wat er buiten valt: `include_event` en `groupings` worden aangenomen en doen
niets, en `groups` is geen categorie die deze server dient.

- **`keys` is een veldaanvraag, geen hint.** Een `content.<veld>`-sleutel wordt in
  SQLite met `json_extract` gelezen, achter `json_valid` — een rij waarvan de
  inhoud geen JSON is, kan niet matching. Een sleutel die nergens op slaat (of een
  ongevalige pad) beperkt niets; iets dat niets oplevert is erger dan iets breeds.
- **Zonder tekstindex is `rank` een tel.** Er wordt geteld hoe vaak de termen in
  een event voorkomen, bij gelijke stand wint de nieuwste; de `rank` daalt verder
  netjes over de pagina. Dat is geen bm25 en het doet ook niet alsof.
- **`count` telt hooguit het scanvenster.** De zichtbaarheid van een event valt
  pas ná de query weg (hieronder), dus een teller in SQL zou matches beloven die
  de lezer nooit krijgt. Er worden maximaal `searchScanLimit` nieuwste matches
  gelezen; Synapse hanteert dezelfde soort plafond.
- **Zoeken is een lees van dezelfde geschiedenis als `/messages`.** MSC2675 geldt
  ook hier: een kamer die zijn historie op de join opent, houdt events van vóór
  die join voor een zoeker verborgen. De oude platte weg filterde daarmee, de
  nieuwe categorie-weg liet ze doorlekken — de zichtbaarheidstest die dat
  controleerde, las het verkeerde veld en zag dus niets. Nu valt de poort vóór
  telling en pagina.
- **Ruimtenamen en -onderwerpen worden meegezocht.** Een `m.room.name` is een
  event; Synapse indexeert namen en onderwerpen, dus deze server doet hetzelfde.
- **`escape_regex` verandert niets.** Deze server matcht altijd letterlijk, dus
  `escape_regex: true` is precies wat er al gebeurt en `false` belooft een regex
  die er niet is.
- **Een term is een reeks woorden, geen zin.** `Message 4` zoekt het woord
  `Message` én het woord `4`, dus „Message number 4" vindt het; als één tekenreeks
  gematcht zou worden, niet. Complement (`TestSearch`) stuurt precies die vraag, en
  de server die woorden apart nam, werd `next_batch` kwijt omdat er niets vond.
- **`limit` thuishoort in `filter`.** Een platte `limit` wordt ook gelezen, want
  daar keek een oudere lezer, maar de specificatie zet hem in de filter.
- **`next_batch` wordt uit beide handen gegeven.** De body is de specificatie, de
  querystring is wat Synapse accepteert en wat clients sturen; de body wint. Een
  volle pagina belooft een volgende, ook als die leeg terugkomt — dat is wat een
  cliënt die tot het einde blaadt verwacht.
- **Een resultaat is het event zelf.** `results[i].result` draagt `type`, `content`,
  `sender`, `event_id`, `origin_server_ts` en `room_id`. Een id alleen dwingt elke
  cliënt om op te halen wat hij net verteld werd.
- **`event_context` levert de buren.** `before_limit` en `after_limit` (niet
  `before`/`after`) geven `context.events_before` en `context.events_after`, elk
  beginnend naast het resultaat en weggroeiend. Wat een kamer voor deze lezer
  verbhoudt, blijft verborgen — de vensters gaan door dezelfde poort.

Complement's `TestSearch` is daarmee groen, gemeten 2026-11-25: zes subtests, van
 Zoeken bij body tot terugbladeren en context. Wat rest is kwaliteit, geen vorm:
stammen en echte rangschikking (zie `docs/TODO.md`).

## Een sleutel-backup-veld op de verkeerde diepte

`first_known_index` stond in het antwoord van `GET /room_keys/keys/{roomId}` én in
elke kamervermelding van `GET /room_keys/keys`. Het veld hoort bij één sessie,
naast `forwarded_count`, `is_verified` en `session_data`; ruma's `RoomKeyBackup`
is niets dan `sessions`. Beide kamervormen geven het veld niet meer, per sessie
blijven beide spellingen (`first_known_index` en `first_message_index`) staan.

## De teller loopt voor op de kast

Een sync-beantwoordde tot v0.2.13 vanaf `StreamPos()` — de teller die posities
uitdeelt. Die teller wordt verhoogd **voordat** de rij die de positie draagt is
opgeslagen (`s.nextStreamPos()` staat als argument bij de write), dus er is een
venster waarin een positie bestaat die niets beschrijft. Een lezer die in dat
venster de teller leest en daarna de tabellen doorloopt, ziet de verandering niet
en antwoordt toch vanaf die positie. Het volgende token begint erachter en de
verandering is **definitief** kwijt.

Gemeten met een schrijver en een lezer in dezelfde proces: `bound 8 las 0
veranderingen, een ronde later leest dezelfde bound 1`. Niet zeldzaam, niet een
race die toeval vraagt — het venster zit in elke write.

Waarom een long poll het als eerste vangt: hij leest op het moment dat hij wakker
wordt, dus direct na de write die hem wekte. Waarom account data het hardst
aankomt: daar staat één rij per (gebruiker, kamer, type) met één `stream_pos` die
elke schrijver overschrijft, dus wat gemist is, is weg; events stapelen, en een
verlopen event duwt alleen de volgende voorbehoeglijk op.

De regel die het sluit: **een antwoord komt uit de kast, nooit uit de teller.**
`committedStreamPos()` leest de hoogste positie waar de database een rij voor heeft
(`LatestStreamPos`, over al tien tabellen met een `stream_pos`-index) en maakt die
antwoordpositie monotoon, zodat het vergeten van een kamer — dat rijen wist en met
die rijen de hoogste positie — een client nooit een token achter de zijne geeft.
De uitdelende teller blijft wat hij was: de verdeling van posities onder
schrijvers onderling.

- Fout op `LatestStreamPos` (schema in wording) geeft het laatst bekende antwoord
  terug, niet de teller: een dubbel gelezen verandering is onschuldig, een
  overslagen verandering is dat niet.
- Kosten: tien index-queries per antwoord. De compat-suite ging van 90,0 s naar
  91,6 s — 1,8% voor het behoud van elke verandering.
- De proef die het vasthoudt (`TestSyncAnswersFromAStoredPosition`) laat een write
  mislukken *na* de positie-anneming: de teller loopt, er is niets opgeslagen, en
  geen enkel antwoord — klassieke `/sync`, `/v4/sync` en het unstable-pad — mag de
  nieuwe positie noemen. Zonder de fix wijzen alle drie af.

## Het moment nul (2026-11-25, v0.2.15)

Gemeld door de schrijver van smaltino: `GET
/_matrix/client/v1/rooms/{roomId}/timestamp_to_event?ts=0&dir=f` antwoordde `400
M_INVALID_PARAM`, terwijl `ts=1` een normaal antwoord gaf. In het menu bij een
dagregel staat "Het begin", en dat vraagt om `ts=0&dir=f` — de client vroeg dus
om het eerste event van de kamer en kreeg een foutmelding.

De specificatie noemt `ts` een verplicht whole number, "the timestamp to search
from, as given in milliseconds since the Unix epoch", en zet er geen ondergrens
bij. 0 is de epoch zelf: een geldig moment dat vóór alles in een kamer ligt. De
melder mat Synapse en asaroton: die antwoorden `200` met het oudste event op
`dir=f` en `404 M_NOT_FOUND` op `dir=b`.

Het stond op drie plekken, allemaal als `ts <= 0`: in de zoekfunctie
(`EventByTimestamp`), in de federatie-antwoordfunctie (`ServeTimestampToEvent`)
en nergens in de HTTP-laag, want daar wordt alleen geparseerd. De grens had
`< 0` kunnen zijn, maar dan was het onderscheid tussen "geen getal" en "nul" er
nog niet geweest, en dat onderscheid is de hele fout.

De regel die het sluit: **een veld dat ontbreekt is niet hetzelfde als een veld
dat nul is.** Daarom leest `numberFieldOK` het getál, en zegt het óf er één was;
`numberField` blijft zoals het was (0 bij afwezigheid), want voor de andere
oproepers is afwezig inderdaad nul.

- De federatiekant van MSC3030 had dezelfde grens; die is op dezelfde manier
  verruild voor "ontbreekt het veld, dan is het een slecht verzoek".
- Aangenomen, niet gemeten: `ts < 0` mag ook, want de specificatie noemt geen
  grens en Synapse parseert een kaal getal. ruma kan geen negatief moment
  versturen (`MilliSecondsSinceUnixEpoch` is een unsigned type), dus geen enkele
  cliënt raakt dat spoor. De compat-test documenteert het gedrag van deze server
  zonder het als een eis van de specificatie te verkopen.
- Twee proeven zijn ladend: met `ts <= 0` terug in het bestand vallen
  `TestTimestampToEvent` en `TestAPeerCanNameAnEventByTimestamp` elk op precies één zaak — de epoch.

## Het eerste antwoord van een uitwisseling is een vraag (2026-11-25, v0.2.16)

Gemeld door de schrijver van smaltino: `POST /_matrix/client/v3/account/password`
zonder `auth` gaf `403 M_FORBIDDEN "the old password was incorrect"`. De client stuurt
dat kale verzoek eerst — het is stap één van de User-Interactive Auth — en vraagt ná
een `401` pas aan de persoon om het oude wachtwoord. Op een `403` stopt hij, met de
melding dat zijn eigen wachtwoord onjuist zou zijn terwijl er nog niets was ingevuld.

De specificatie is hier duidelijk: "This API endpoint uses the User-Interactive
Authentication API". Het antwoord op een verzoek zonder bewijs is daarom de
uitdaging: `401` met `flows`, `params` en een `session`.

Het oude lichaam van `ChangePassword` kende drie takken. Met `old_password` werd dat
wachtwoord vergeleken, mét `auth` ging het naar de uitwisseling (die wél `401`
antwoordde), en zonder allebei kwam er `403` — precies de tak waar de cliënt begint.

De regel die het sluit: **op een UIA-endpoint is een ontbrekend bewijs geen oordeel,
maar een vraag.** Alle afwijzingen van dit endpoint zijn nu uitdagingen. Daarvoor is
`authorizePasswordStage` in `internal/service/uia.go`, losgesneden uit de
uitwisseling van de cross-signing-upload, zodat beide dezelfde body geven: `401`,
`flows` met `m.login.password`, een leeg `params`-object, een `session` en `completed`.

- Gemeten voor de fix: `403` zonder `auth`, `200` met `auth`. Na de fix: `401` met
  een volledige uitdaging, enook een `401` als het ingevulde wachtwoord fout is.
- Twee builders van een uitdaging in dit huis: `adminAuthChallenge` (apparaat
  verwijderen, account deactiveren) zet `M_FORBIDDEN` in de `401`, `authChallenge`
  (registratie, cross-signing, sinds nu wachtwoord) zet `M_UNAUTHORIZED`. Synapse
  vult ook een errcode in; ruma leest alleen `flows`, `params` en `session`, dus geen
  cliënt struikelt erover. Het verschil is bekend en blijft staan tot er een pas
  komt die het voor allebei oplost.
- `old_password` is deprecated maar wordt nog steeds gestuurd en telt dus mee. Een
  verkeerde `old_password` is nu ook een uitdaging in plaats van een `403`.
- De `session` is een kaart die de cliënt teruggeeft; de bewijzing wordt uit het
  lichaam gecontroleerd en niet uit de zitting, net als op de andere eindpunten.
- `TestChangePasswordInteractiveAuth` speelt de hele wisseling: de uitdaging veld voor
  veld, een fout wachtwoord, het goede wachtwoord door de `session`, inloggen met het
  nieuwe, afwijzen van het oude, en de eigen device die binnen `logout_devices: false`
  blijft werken. Zonder de fix valt hij op het kale verzoek.

## An answer carries what its schema names (2026-11-25, v0.2.18)

Reported by the author of smaltino: `POST /_matrix/client/v3/account/deactivate` did
the work — the account was gone — and answered
`{"3pids_disconnected_json": "[]", "id_server": null, "unbind_credentials": {…}}`.
The matrix-rust-sdk deserialises that into a response type it cannot fill, so the
client reported a failed deletion for a deletion that had succeeded.

`account_deactivation.yaml` names one required field, `id_server_unbind_result`, and
settles its value in the same breath: `no-support` means "one or more identifiers
failed to unbind", and it "must be `success` if the homeserver has no identifiers to
unbind for the user". Lattice stores no identifiers bound to an identity server, so
there is never one that failed: the honest answer and the required answer are the same
word, `success`. Measured by the reporter on an account without 3PIDs: Synapse answers
`success`, asaroton `no-support` — asaroton deviates here as well, and ruma parses both.

The rule that closes this: **an answer carries what its schema names, no more and no
less.** Extra fields cost nothing to a strict client and nothing to a lenient one,
which is exactly why they survive; a missing required field ends the exchange. So the
three keys that came from copying a Synapse answer — whose identity-server plumbing this
server does not have — are gone.

- Found at the same time: `/account/password`, `/logout` and `/logout/all` answered
  `id_server_unbind_result: "no-support"`, while all three schemas name no fields and
  the worked example is `{}`. Those answers are empty objects now. `/logout` is where
  that key legitimately comes from: an older Synapse answer for logout carried it.
- `TestAccountAnswersCarryWhatTheSchemaNames` checks the three bodies, four assertions
  in all; on the old answers all four fail. No test had looked at any of these bodies
  before, which is how an answer can be wrong for this long.

## A default rule is a row, so somebody has to hand it to the accounts that already exist (2026-11-26, v0.2.19)

Reported by the author of smaltino: `GET /pushrules` listed eight override rules, the
specification this server advertises (`/versions` ends at v1.11) defines twelve, and
`PUT /pushrules/global/override/.m.rule.is_room_mention/enabled` answered
`404 M_NOT_FOUND` — the switch for "notify me when the room is mentioned" failed with an
error message on every account, and their core suite failed on the mention that arrived
without its highlight.

The rule that generalises is not about push rules: **a default that is stored once is a
promise about the future only.** Synapse computes its default rules at read time and
therefore cannot be behind; Lattice seeds rows at registration, so a rule added in 2026
is missing on every account made before 2026 and present on every account made after —
which is exactly the half a suite that registers cannot see. Fixed by
`RepairDefaultPushRules`, run from `service.New` beside the signing key, and gated on
`User.PushRulesVersion` rather than run every start: an absent row for a default rule
cannot be told apart from a default rule a person deleted, and `DELETE` of a default rule
is allowed in v1.11 (its responses are 200 and 404, and the old 400 for removing a default
rule is gone). One promise per account per rule set is the honest shape; the repair also
republishes the `m.push_rules` account data, because that copy is what MSC4010 tells
clients to read.

Four things worth not re-deriving about the rules themselves:

- **A property path escapes its dots.** The keys are `content.m\.mentions.room` and
  `content.m\.relates_to.rel_type`: a backslash escapes the dot (or backslash) after it,
  other escape sequences stay as they came, and a plain `content.m.mentions.room` walks
  into an object called `m`. That is the appendices, "Dot-separated property paths", and
  `push.PropertyValue` is the one place that reads it — `event_match`,
  `event_property_is` and `event_property_contains` share it.
- **`event_property_is` compares JSON values, not strings.** `"true"`, `1` and `true` are
  three answers, and only string / integer / boolean / null compare at all; a property
  that is absent, or is an object or an array, never matches. `event_property_contains`
  needs an array and matches its entries the same exact way, so `":example.com"` is not in
  `["@bob:example.com"]`.
- **`sender_notification_permission` is a power-level read.** The key names an entry of the
  `notifications` object of the power levels event, and `notifications.room` — the level an
  `@room` mention asks for — defaults to **50**, so an ordinary member (0) cannot wake a
  room. `power.ActionRequired` does not know that key, so the fallback lives in
  `push.DefaultNotificationLevel` and the service hands the pair
  (`senderPower`) to the matcher once per event rather than once per recipient.
- **Two of the four rules can never fire on this server, and that is fine.**
  `.m.rule.room.server_acl` is a state event and `notifyParticipants` reads
  `m.room.message`, `m.room.encrypted` and `m.sticker`; the rule is seeded so the client's
  list is the specification's list. `.m.rule.suppress_edits` does fire, and it is the one
  whose absence is heard: an edit used to notify like the message it replaced.

Measured over two binaries with one script (`.agent-work/v111/probe.py`, output in
`before.txt` and `after.txt`): 8 rules → 12, `404` → `200`, a mention of a Matrix ID that
only notified → highlighted, an `@room` mention from a room administrator → highlighted,
an edit → not heard at all.

- Left deliberately, recorded in the queue: `.m.rule.member_event`, `.m.rule.reaction` and
  `.m.rule.notice` are still recognised by identifier in `Matches()` rather than by stored
  conditions, so they publish empty condition lists; `.m.rule.master` is still read as
  "never matches", where the specification has it match everything with an empty action
  list — which is what makes it an off switch; `.m.rule.roomnotif` keeps its `dont_notify`
  actions. All three are v1.17 work, and seeding a rule whose condition the matcher cannot
  read would trade a 404 for a silent no-op — the worse of the two.

## A field your own client ignores is a field a stricter one refuses the whole document over (2026-11-26, v0.2.20)

Reported from the smaltino lab run of v0.2.19: a second device of an account did not show
the push-rule changes the first one made. The data was right everywhere the server could
see — `m.push_rules` in the account data, and in both kinds of sync. The answer for the
content kind was the cause:

```json
"content": [{"rule_id": ".m.rule.contains_user_name", "default": true, "enabled": true,
             "actions": ["notify", {"set_tweak": "highlight", "value": true}]}]
```

`.m.rule.contains_user_name` was seeded with no conditions, and `pushRuleWire` reads a
content rule's `pattern` out of a stored `content.body` condition, so nothing was published.
Ruma — the Rust SDK under smaltino and Element X — answers that with `missing field
'pattern'` for the **whole** ruleset and falls back to its own defaults, so every device on
the app reads the server's rules as though the person had never touched them.

- **The rule: a published shape is judged by its strictest reader, not by yours.** A field
  the kind always has is a field to publish even when there is nothing in it. The content
  rules now always carry `pattern` — an account's own local part where the specification
  substitutes one, and an empty string for a rule a person wrote without one — because an
  empty string is a value and an absent field is a parse error.
- **The same field then turned up where it does not belong.** Any `content.body` condition
  was enough for `pushRuleWire` to publish a `pattern`, so the *override* rule
  `.m.rule.roomnotif` carried one beside its conditions. A field derived from a shape has to
  be derived with the kind in hand: `pattern` for content rules, `conditions` for the rest.
- **`PUT /pushrules/{kind}/{ruleId}` is a replace, and the body names three fields: actions,
  conditions, pattern.** Everything else the row held was being read as empty, so a settings
  screen changing one default rule's actions cleared its conditions — turning
  `.m.rule.suppress_notices` into a rule matching every event — and cleared its `default`
  flag, making a rule of the server a rule of the person. A replace has to carry over every
  field the body cannot name: position in the rule order, `default`, and the conditions of a
  default rule.
- That last fact is also what makes the repair pass safe. For a default rule, the person owns
  `enabled` and `actions`; the server owns `conditions`, `default` and the order. Only
  server-owned fields may be rewritten by a repair, and here that list is exactly the set of
  fields no endpoint writes, so the pass cannot undo a choice anybody made.
- Two smaller ones, both already in the matcher rather than in the report: the condition kind
  `contains_display_name` was implemented before it was ever seeded, so a person copying the
  published condition into a rule of their own gets one that fires; and `WordContains`
  lowercases its haystack and not its needle, which every caller has to remember.

Measured by running one test file against both releases (a `v0.2.19` worktree beside the
fix): twelve assertions fail there — no `pattern`, no sound tweak, a `pattern` on an
override rule, a default rule stripped of conditions and flag by a `PUT` of actions, an
account written before the change still answering without a `pattern`, and its
`m.push_rules` account data missing it too.

- Left in the queue beside it: the rules whose conditions this server still hides in
  `Matches()` instead of storing, and the `dont_notify` actions `.m.rule.roomnotif` was
  seeded with where v1.11 gives it a notify and a highlight.

## Rules the server does not evaluate still have to be right, because a client evaluates them (2026-11-26, v0.2.21)

The release before this one made the push rule set readable. That was right, and it turned a
latent wrongness into an outage: the smaltino lab run came back with 52 of 85 instead of 62, and
no notification reaching any Rust client. Ruma had been ignoring Lattice's rules and using its
own defaults; now it read them, and three override rules were published **with no conditions** —
`.m.rule.member_event`, `.m.rule.reaction`, and `.m.rule.invite_for_me` with a `member_count`
condition that is not in the specification. The specification says a rule without conditions
always matches, so the third rule of twelve, carrying an empty action list, matched every event.

Evaluating the published answer with the specification's own algorithm, on the two binaries
(`.agent-work/v111/rules-eval.py`), said it in five lines: every one of a message, an encrypted
message, an invite for the recipient, an invite for somebody else and a reaction ended on
`.m.rule.member_event` with `dont_notify` on v0.2.20, and on `.m.rule.message`,
`.m.rule.encrypted`, `.m.rule.invite_for_me`, `.m.rule.member_event` and `.m.rule.reaction` —
with the actions the specification defines — on v0.2.21.

- **A published rule set is an interface, not a debug view.** Half of these rules are never
  evaluated by this server at all, because `notifyParticipants` reads `m.room.message`,
  `m.room.encrypted` and `m.sticker`. That is no excuse: the client that walks the rules is the
  other half of the feature, and it judges the published JSON.
- **Divergences between a lenient producer and a strict consumer hide until the consumer
  catches up.** This server reads "no conditions" as matching only for underride rules; the
  specification has it match everything. So the silence was invisible here and total there, and
  every test of this repository passed while it shipped. The divergence stays — it is now a row in
  `TestRuleMatches`, and the invariant that would have caught the shipping is in the compatibility
  suite: **no enabled override rule is published without conditions.**
- **Making a document readable is a risky change on its own.** It hands authority over to whatever
  the document actually says. A review that only asks "can the client parse this now?" misses the
  question "what does it now obey?" — which was the whole incident.
- Two of the three rules were also matched by identifier in `Matches()` rather than by their
  conditions. That was the reason they had no conditions to publish, and it is the general shape of
  the bug: behaviour kept in code publishes a rule with an empty body, and only a client that reads
  the body can be harmed by it. Seeded now with `type` = `m.room.member` and `type` = `m.reaction`
  behind the specification's empty action list, the identifier branch is gone. `.m.rule.notice` is
  the last rule left in that shape, and it is in no ruleset of the specification at all.
- An account's own Matrix ID appears in a stored condition twice now — `m.mentions` for a user
  mention, `state_key` for an invite — which is the only way a rule that is a row can say "me".
- The repair promise got its second half. A default rule's conditions belong to the server and are
  taken back whenever the set moves; its actions belong to the person and are taken back only while
  the row still holds exactly what the server seeded for it, which is the one case in which the
  server can tell that nobody chose them.

## Compare the whole published set with the specification once, instead of one rule per report (2026-11-26, v0.2.22)

A third client report in a row about push rules — a room of two announcing name changes,
an encrypted message for somebody else waking the phone — and the third time the answer was
a rule whose conditions were not the specification's. So this time the published answer was
diffed against the specification as a whole: `.agent-work/v111/spec-audit.py` reads the JSON
definitions out of the "Predefined Rules" section and compares conditions and actions with
`GET /pushrules`. Eight deviations came back. Two had been reported. Six had not.

- `.m.rule.room_one_to_one` named no event type, so in a room of two it matched a name change,
  a topic change and somebody else's call. `.m.rule.message` matched `content.msgtype` `m.*`
  where v1.11 matches `type` = `m.room.message`. `.m.rule.encrypted` and `.m.rule.message`
  carried sound and count tweaks the specification's `notify` does not. `.m.rule.roomnotif`
  was missing its `sender_notification_permission` condition and its notify-plus-highlight
  actions. `.m.rule.tombstone` was seeded `dont_notify` where the definition highlights.
  `.m.rule.suppress_notices` carried `dont_notify` where the definition prints `[]`, and
  `.m.rule.master` published no `conditions` field where the definition prints `[]`.
- **A report is a sample, and a sample finds one defect at a time.** The unit of work was
  wrong: not "the rule a client tripped on" but "the set a client reads". Both new tools are
  general — the audit for the whole set, `.agent-work/v111/rules-eval.py` to walk a published
  answer with the specification's algorithm and print the rule each event ends on — and the
  comparison now lives in the suite as `TestPublishedDefaultRulesAreTheSpecificationsDefinitions`,
  its table emitted from the specification's own JSON rather than retyped.
- **Publishing an empty list and publishing nothing are different answers.** `omitempty` on a
  slice cannot tell them apart, and the specification needs both: `[]` for `.m.rule.master`,
  nothing at all for a content rule. `PushRuleWire` carries a pointer for `conditions` now, as
  it already did for `pattern`, for that one reason.
- **The specification is silent about which end of an underride list wins.** This server takes
  the first matching rule of a kind, Synapse keeps the last, and ruma agrees with this server —
  which is why the room's evaluation and Lattice's agree on a DM message landing on
  `.m.rule.room_one_to_one` while a Synapse-shaped reader would land it on `.m.rule.message`.
  Recorded, not changed: a rule set that two of three readers agree on is not the place to
  start an argument.
- Some of it lands on the server itself, and that is the tell that the data was wrong rather
  than cosmetic: a group room's messages lose their seeded sound, and an `@room` in a body from
  a moderator now highlights the way `m.mentions.room` does.
- And one thing I got wrong while writing this up, corrected the same day by the report: a failing
  test called `woken_for_a_ring` led me to conclude it sent an `m.call.invite`, that the rule set
  therefore could not tell whom a call was for, and that the fix belonged to the client. The test
  sends `org.matrix.msc4075.rtc.notification`, which carries an `m.mentions` property, and it failed
  for the same reason as its neighbours — `.m.rule.room_one_to_one` without its `type` condition —
  so it passes on v0.2.22 and `.m.rule.call` is the specification's own. A test's name is not its
  request: reading the event it sends costs a minute and a wrong conclusion costs a release note.

## An endpoint that stores a URL is not a server that uses it (2026-11-27, v0.2.23)

The push pipeline had every part except the one that leaves the process. The pusher endpoint
accepted an endpoint, `GET /pushers` listed it back with `active: true` and the right
`data.url`, the rules decided that a message in a room of two is worth a wake-up, and a
notification row was written for `/notifications`. Nothing ever made a request to the URL. The
lab counted 0 requests at their gateway in 30 seconds, and their summary of what that means for
a user is the whole finding: an app that is not open gets nothing, on any platform, from this
server.

- **A coverage table cannot find this.** Routes are counted as implemented the moment they answer
  correctly, and every route in this story did. The missing half is not an endpoint — it is this
  server being a *client*, and no endpoint index has a column for that. What found it was a peer
  that counts arrivals, which is the honest form of "does the feature work": something outside
  the process noticing.
- **Asynchronous is not an optimisation here.** The request is rendered while the event is still
  being sent and handed to a queue; a worker makes the call. A push gateway is somebody else's
  server, and a phone's notification endpoint must not be able to make an accepted message fail
  — the same argument the federation outbox is built on. The queue is bounded at 256 and a full
  one drops out loud, because a notification row already exists: dropping costs a wake-up, not a
  message, and the next sync stays complete either way.
- **The body is grouped per recipient, not per device.** `counts`, `unread` and `prio` describe
  the person and the room, so devices that share a gateway *and* a format ride in one request's
  `devices[]`, each with its own `tweaks`. One request per device would repeat numbers that
  cannot differ per device; one request per gateway across recipients would publish one person's
  unread count to another person's phone.
- **A gateway's answer is an instruction, and the cases differ.** A `rejected` list or a 400 says
  the pushkey is done — forget the pusher, or every later message queues a request that is refused
  again for a device that no longer exists. A 404 says the URL is wrong, which is the client's
  mistake and says nothing about the pushkey, so the pushers stay. 429, 408, 5xx and unreachable
  are retried three times with doubling backoff and jitter, and giving up writes a line to the
  log: silence is what made "we never called it" indistinguishable from "nobody wanted us to".
- **What is still missing, said plainly.** A membership event is still not judged against the
  rules, so an invite reaches no gateway; that decision is about who the recipients are, since the
  invited person is not in the room to be listed. And this loop dials a URL any account may
  register, with no address policy in front of it — so the honest answer to the lab's question
  "does Lattice refuse local addresses, and is there a knob to allow one?" is that it refuses
  nothing yet. That knob belongs to the queued outbound address policy, not to a pusher-specific
  exception.
- The specification's own words settled the shape without interpretation: the homeserver "starts
  sending HTTP requests to the Push Gateway using the supplied URL", and rules are processed "for
  each of the local users in the room (excluding the sender)" — which is why there is now a test
  in which alice's own gateway stays quiet.

## A field read as one Go type is a field whose other values are silently not read (2026-11-27, v0.2.24)

The lab's run against v0.2.23 came back with two findings about the same new code, and they are
the same mistake wearing different clothes: something was assumed where the document says
something more specific.

- **The verb of a request can live in a field that is allowed to be null.**
  `POST /pushers/set` with `{"app_id":…, "pushkey":…, "kind":null}` is the Rust SDK's delete. The
  handler asked the body for a string at `kind`; a JSON null is not a string, so the assertion
  failed, the code read that as "no kind given", defaulted it to `"http"`, and took the register
  path — which overwrites the row. A working pusher became an empty one: `active: true`, no
  `data.url`, no display names, and a 200 for it. The specification had said the thing plainly:
  "`null` deletes the pusher". The lesson is about the failure mode rather than the line — a type
  assertion that fails is not the same fact as a key that is absent, and treating them alike turns
  one client's delete into another client's data loss, invisibly, because both answer 200.
- **A destructive path deserves a refusal more than a guess.** Now a null or empty `kind` deletes,
  and a body that names more than the scope while leaving `kind` out is refused with
  `M_INVALID_PARAM`. The alternative was to keep guessing, and every guess there either ignores a
  delete or destroys a pusher.
- **The example is not the schema.** The gateway request had been written from the example body in
  the Push Gateway API section, which is short: it has no `room_name`, no `sender_display_name`,
  no `user_is_target`. The field table above it does, and says a homeserver is "expected to
  include all of the event-related fields", that "counts whose value is zero should be omitted",
  and that a device's `data` is the pusher's data "minus the `url` key". So every push on a locked
  screen could say "Message" because the server had nothing to say about which room or who, and an
  internal gateway address rode along in a payload that continues on to a push provider.
- **The table can be wrong where practice is not.** The same table types `tweaks` as a dictionary,
  and its example shows `{"sound": "bing"}`, while Synapse sends a list of `set_tweak` objects and
  Sygnal parses that list. The list stays, and the divergence is recorded here rather than in the
  request: the parser that has to accept it belongs to somebody else, and that somebody follows
  Synapse.
- **What this release deliberately does not do:** judge a membership event against the rules, so
  an invite still reaches no gateway. The body it would need is now all there — `user_is_target`
  included — and what is left is the decision about who the recipients are and what this server is
  willing to tell a push gateway about a room a person has only been invited to. That is a choice
  about behaviour, and it is not mine to make quietly.

## A delete that only hides the row breaks the insert that follows it (2026-11-27, v0.2.25)

The lab measured a sliding sync that answered fifteen times a second. Every request after a
restart re-sent every room as `initial`, no request ever waited for its timeout, and the position
never moved. Both reported symptoms — the busy loop and the `M_UNKNOWN_POS` that forces a restart
— turned out to be about how this server remembers, and one of them was not in the sliding sync
code at all.

- **The mechanism, once, so the shape is recognisable.** Both sliding tables embed `gorm.Model`,
  which carries `DeletedAt`, so `Delete` means "set a timestamp". A unique index does not read
  that timestamp: the row keeps occupying the index. The next insert of the same key hits the
  server's own `ON CONFLICT` clause and updates the hidden row, which every read then filters
  out. Nothing fails; the data is simply unreachable forever. For a sliding sync connection that
  meant it could never again learn which rooms it had shown — so it always had "news", never
  slept, and re-sent the world.
- **The bug was not where the symptom was.** Nothing in `internal/service/sliding*.go` was wrong.
  The repository underneath it answered `SaveRooms` with success and `Rooms` with nothing, and
  every caller behaved correctly on that lie. A delete that is really a hide is a fact about the
  storage layer that shows up as a protocol bug two floors up.
- **A suite that only walks forward cannot see a state machine that breaks on a repeat.** Every
  sliding sync test here started a connection and moved on. The lab's client hit both bugs by
  doing two legal and ordinary things: reloading the page, and cancelling an in-flight request to
  open a room. Both are in MSC4186 in so many words — "Clients MAY change the request body if they
  cancel a request and send a new one with the same `pos`", "the server MUST ensure that any
  per-connection state it tracks correctly handles receiving multiple requests with the latest
  `pos` token".
- **One of this repository's own tests asserted the forbidden behaviour.** It was written as
  "replaying a spent position must be refused", which sounds like a security assertion and is
  exactly what the MSC rules out for the *latest* position. Amending it was the honest move, and
  the amendment carries the sentence it was made for plus the eight live `M_UNKNOWN_POS` answers
  that found it — because a test that asserts a wrong behaviour is how a wrong behaviour survives
  the next refactor. A position two steps behind is still refused: the refusal was never the
  problem, its scope was.
- **Measured before and after, on the lab's own steps.** Eight continuations after a restart:
  `0.01 0.02 0.01 0.01 0.02 0.02 0.01 0.01` seconds, every room re-sent. After the fix:
  `1.50 1.50 1.50 1.50 1.50 1.51 1.51 1.50`, nothing sent, and a message that arrived while one
  of them waited came back promptly with a position that had moved. The script is in
  `.agent-work/v111/sliding-e2e.py`; timings, not assertions, are what convinced me.
- **The sweep, because a class is worth counting.** 37 models combine soft delete with a unique
  index. Read site by site, the sliding tables were the only ones whose deletes were not already
  `Unscoped()`; the one other hit was a Go method named `Delete` that was not a GORM call at all.
  What is still true is that every soft-deleted row of those 37 is kept forever — invisible to
  reads, occupying its index. That is recorded as a change of shape rather than a fifth fix.

## A rule whose subject is not in the room has nobody to notify (2026-11-27, v0.2.26)

The invitation was the last push report open, and it was not a payload problem. Every field the
lab's gateway checks was already sent since v0.2.24; what was missing was that no rule was ever
read for a membership event, and the reason for that was a recipient list taken from the event's
type instead of from the rule that has to match it.

- **The sentence that hides the exception.** "When receiving a new event homeservers process push
  rules for each of the local users in the room (excluding the sender)" reads like a definition,
  and `Members(roomID, join)` is exactly that list. But `.m.rule.invite_for_me` "matches any
  invites to a new room for this user", and the person it matches is not in the room — the
  invitation is what puts them in it. A server that follows the sentence literally cannot satisfy
  the rule two sections earlier. When a default rule's conditions name the recipient, the
  recipient comes from the rule, not from the room.
- **The quiet cost of adding a new sender of a thing you already send.** Four delivery tests read
  "the first knock that arrived" and asserted what a *message* looks like. With invitations
  knocking, an invitation became that first knock, and each test still passed while asserting a
  field of a different event — `type` was the only one that caught it, in one of the four. Delivery
  was already asynchronous, so "first" had never meant "the message"; it had only ever been true.
  A payload under test is now picked by the event id it carries, and the helper says so.
- **A number moved, and the move is the correct behaviour.** `counts.unread` on the first message
  of a room went from 1 to 2: the field is "the number of unacknowledged notifications", and the
  app has not acknowledged the invitation either. Same for `GET /notifications`, which lists the
  invitation without a highlight, because v1.11 gives `.m.rule.invite_for_me` a notify and a sound
  and no highlight tweak. Anything that counts these has to be re-read against the field table
  before it is called a regression.
- **The disclosure, said before it shipped.** A push body carries `room_name`, so judging an invite
  tells that person's gateway — and through it a push provider — the name of a room they have only
  been invited to, on an event that may arrive from a foreign server that is wrong about it.
  Synapse does this, the lab's test asserts it, and the alternative is an invitation that arrives
  as a silent badge. Deliberate, written down, and worth revisiting if a gateway policy ever
  distinguishes local from foreign rooms.
- **Read the spec file, not the summary of it.** The report of this bug listed `highlight: false`
  among the rule's actions; v1.11 lists two actions and no tweak, and Lattice had it right. The
  module was fetched and kept (`.agent-work/v111/spec-push-v111.md`) so the next argument about a
  rule is settled against a file rather than against a memory of one.
- **What is not covered by a green test.** On an invite that arrives over federation, `room_name`
  is whatever this server holds as the room's state at that moment; a room whose state was never
  pulled is a knock without a name. The lab's test is same-server, so this is recorded rather than
  fixed — and it is the kind of gap that only shows up between two servers.

## An answer is not a delivery (2026-11-27, v0.2.27)

A message sent while a sliding sync long poll was held vanished from that connection for good.
The event was in the room, in `/messages`, and in the answer the server had built — and the client
had closed the socket before reading it. Two months of sliding sync had been counting *building an
answer* as *the client having been told*.

- **The shape to recognise.** Any endpoint that stores "what I have already shown you" and writes
  that store while composing a response loses data the moment a client is allowed to cancel — and
  MSC4186 does not merely allow it, it says the server "cannot assume that a client has received a
  response until it receives a new request with the `pos` token set to the `pos` it returned". The
  write has to hang off the client's next request, not off this response. `/sync` v2 keeps no such
  store, which is why only the sliding endpoint leaked.
- **A position makes a cheap acknowledgement.** The tempting fix is to stage the rows an answer
  wrote and commit them on the next request; that doubles a write path and has to survive a client
  that never comes back. What works instead is to keep writing the rows and *fold them back* on
  read: every marker is a stream position, and the position the client carries in its request is
  its own statement of what it holds, so a marker in front of that statement is a promise, not a
  fact. One `min` per room, no new state, and the stored rows stay a monotone log of what the
  server last said.
- **`initial` means "not yet acknowledged", not "not yet sent".** A room whose only delivery was an
  unacknowledged answer has not been sent to that connection, and a client that gets it without the
  flag appends a timeline to a room it has never heard of. MSC4186's own wording — "the first time
  the server is sending this data on this connection" — reads that way once "sending" is taken to
  mean arriving.
- **Break the socket in the test only if the bug needs it.** The lab's client aborted the request
  at the HTTP level; the server cannot tell that from a client that read the answer and threw it
  away, and MSC4186 explicitly permits the second ("MUST NOT process any response it receives for
  it"). So the compat test reads the answer, discards it, and asks again — deterministic, no sleeps,
  and it fails the old code at all three assertions.
- **A symptom is not a second bug.** `limited` was reported missing from those answers, and it
  looked like a companion defect in the same field. It was not: the answers carried no room at all,
  so there was no window to call limited. Measured against a response that *does* send a cut
  window, the flag is there. Fixing the delivery made the complaint disappear on its own.
- **Correlation by release is often correlation by timing.** The lab saw the test pass three times
  on v0.2.25 and fail twice on v0.2.26, and named the release. Both binaries lost the event in the
  same four of six attempts; v0.2.26 had added a few milliseconds of push work per membership event,
  which moved the test's pause from before the write to after it. The numbers, not the version,
  are what settled it — so measure the old binary before believing the new one.

## Absence is not a fault: one unmapped record-not-found took a whole user's room list down (2026-11-28, v0.2.28)

A `POST /_matrix/client/v4/sync` that failed with `500 M_UNKNOWN: internal server error` in the
lab reproduced in 240 ms locally, and one row of one room was the cause.

- **The room, and the row.** `!<room-id>:peer.example.org` (`#iaa`) holds three
  `m.room.redaction` events whose targets are not in `events` — read from a copy of the live
  database, so the shape was seen and not guessed. A peer that fills in a room's past sends some
  events and not others, and a redaction of an event it did not send is a complete, honest event.
- **One line, and why the guard beside it never fired.** `slidingRedactions` looked the target up
  with `EventRepo.GetInRoom`, wrapped the storage error in `matrix.ErrInternal`, and returned —
  while the next line already skipped `target == nil`. The absence had two spellings and only the
  one that never happens was handled. Every sliding sync of that user answered 500, which is why
  the live log repeats the same line about a minute apart: that is the Rust SDK's retry loop.
- **What skipping means.** A redaction whose target is absent covers over state this server does
  not hold either, so there is no state key to name as gone. Skipping is not a shrug, it is the
  answer; a 500 says the room is broken when the room is fine and merely incomplete.
- **The class to grep for, not just this line.** Any `matrix.ErrInternal(err)` wrapped around a
  repo call that signals absence with `gorm.ErrRecordNotFound` (`Get`, `GetInRoom`, `Content`)
  turns a missing row into a 500. `matrix.ErrAs(err, persist.IsNotFound)` and
  `persist.IsNotFound` exist for exactly this; a sync endpoint that reads a whole room list fails
  as one user's server, not as one room, so the fatal answer is the expensive one.
- **A separate gap, found while seeding the row.** `PUT /_matrix/client/v3/rooms/{roomID}/
  redaction/{eventID}/{txnID}` is not routed at all (`404 M_UNRECOGNIZED`), so a client cannot
  redact anything on Lattice — see [TODO.md](TODO.md). The service refuses to append a redaction
  of an unknown event, which is right for a client, so the compat test writes the row a peer may
  leave behind straight through `EventRepo.Create`.

### Reading it live, and what the log can and cannot prove (2026-11-28, v0.2.28)

- **Timing is the tell.** The three dangling redactions arrived at 18:25 and 18:33 UTC; the first
  500 for `/_matrix/client/v4/sync` is minutes later, 61 of them in the hour before the fix was
  deployed and zero in the minutes after. Before that day the log holds none. A fault that starts
  when a room's data arrives is a data fault, whatever the client was changed to that week.
- **The request log only holds failures**, so "no lines since the restart" is not "no traffic".
  The store that proves a client is being answered is `sliding_sync_connections`: `last_pos` and
  `ack_pos` advance only on a successful build, so read those before believing an empty log.
- **The room's owner was one account.** `users` holds exactly one row on this server, so a fault in
  a room that one of them is in is a fault in everyone's room list — which is why the fatal answer
  was expensive here and would be anywhere.
- **A health probe may leave an account behind; deactivation does not.** Register, exercise,
  `POST /account/deactivate`: the user row is gone afterwards, its rooms with it, and `users` is
  back to the count it had before. Worth knowing before a check is left in the database.

## A leaf table is a cache, and a cache only ever added to stops describing the graph (2026-11-29)

A room showed its messages in a different order to every user but the one who sent them. The cause
was not in the reading of the timeline; it was in the set a new event attaches to.

- **What was measured, on a copy of the live database.** `forward_extremities` held 248 rows for
  four rooms: 156 naming an event another event in this server's own `events` table cites, and 89
  naming an outlier or a rejected event. In `#iaa` the table held 245 rows and of the 20 a new event
  cited, 19 were superseded. Every message this server sent therefore claimed 20 predecessors, 19 of
  them already in the room's past, and every receiving server had to place that message inside a
  fork. The same room logged `21 forward extremities, more than the 20 an event can cite`.
- **The shape of the bug: retire the row in the write, or never retire it.** The table is read on
  every send, so it is kept rather than derived - but a row is removed only by the write of the
  event that cites it. Every path that stores an event beside that write (the state a join handed
  over, an event named as somebody's authority, an outlier promoted into the timeline) leaves a
  phantom leaf behind, and a phantom leaf is permanent: nothing will ever cite it, because it was
  already cited.
- **Keep the outliers out of it, and keep the set rebuildable.** An event kept as somebody's history
  is not a branch to build on whatever the table says, and `depth` is the sending server's own
  number - an outlier from 2021 can name the largest depth in the room. So the leaves are read in
  this server's counted order, and the table is rebuilt from the graph on start (`RepairGraphLeaves`,
  versioned like the other repairs): measured on that copy, 248 rows to 5, none stale, none an
  outlier.
- **A cache rebuild needs the graph, and the graph is in a JSON column.** SQLite answers it with
  `json_each` over `prev_events`, guarded by `json_valid` because `json_each` *errors* on anything
  that is not an array. Give the walk a covering index (`room_id, prev_events`) or it reads every
  event's signed form, which is the largest column in the table.
- **`default:0` on a counter column is load-bearing, not decoration.** GORM omits a zero-valued
  field from the INSERT, so a new `topo_pos` column without a default arrives NULL for every row
  written between the migration and the repair that counts it - and `topo_pos = 0` does not match
  NULL. Measured: 0 of 569 events counted, then, with the default and `coalesce`, 569 of 569.
- **A probe against a copy of production is the cheapest way to know a repair works.** Open a copy
  with `persist.NewDatabase`, build a `service.Service` over it, and the repairs run for real
  against 569 real events in milliseconds. Nothing about the deployment is touched, and the numbers
  are not a test fixture's numbers.
- **`X and this server disagree about m.room.member/… from a snapshot` is a symptom of a fork, not a
  fault of its own.** It is the gap fill refusing to let a peer's snapshot overwrite a key this
  server already holds. As long as a room has two live leaves the two views can differ; the line is
  worth reading as a fork counter, and closing the fork is state resolution, still unwritten.

## Findings of 2026-12-04 — an event read that named no moment, and a claim that did not reproduce

`docs/TODO.md` said `GET /_matrix/federation/v1/event/{eventID}` was not registered and that a
peer asking for one event by id fell through to a message offering `PUT`. It is registered, in
both directions, and has been for months: the route since `03e50ea`, the outbound fetch
(`Service.fetchEventFromPeer`) since `d0a2d8d`, where three gap paths already use it. Checked
the cheap way first, which is worth keeping as a habit on any federated path:

- **An unsigned `GET` against a registered `a.federated(...)` route answers `401 M_UNAUTHORIZED
  "the authorization scheme is \"\", not X-Matrix"`.** Only a route that exists can say that —
  signature middleware runs behind the mux. That one curl settles "is it registered" without
  keys, a cluster, or a running second server.
- **`handleUnknownEndpoint` restores the 405 that a catch-all pattern takes away from net/http**,
  and words it as `no handler for PUT /…; this endpoint accepts GET`. Read from a log a month
  later, that is indistinguishable from "a stub that answers PUT". With `-federation` off the
  same handler answers every federation path with the configuration message. A stale report of
  this shape is a reason to re-run the probe, not to re-implement the endpoint.

What the endpoint did owe was one field. The specification names `origin`,
`origin_server_ts` **and** `pdus` as Required on this answer; Lattice served two of them, so the
strictest readers had an answer they could not parse — the `device_display_name` class of
2026-11-24 moved to the server-server side, where the cost is not a settings screen but an event
that stays refused and a complaint aimed at its sender. The rule for the transaction-shaped
answers, then, is one line: `/event/{eventId}`, `/get_missing_events/{roomId}` and
`/backfill/{roomId}` all carry `origin` **and** `origin_server_ts`, and only `/send/{txnId}` is
asked to carry them *beside* a body of its own. `TestAPeerReadsOneEventByID` now checks all
three fields on the answer.

**A room version 11 PDU carries no `event_id`, and an assertion that reads the field fails on the
correct answer.** Room version 11 (and 12) left the id out of the event: "The event ID is the
reference hash of the event encoded using a variation of Unpadded Base64" (`rooms/v11`, v1.11) —
the PDU structure lists no `event_id`. So a peer checking that it got what it asked for derives
the name from the bytes (`eventcrypto.EventID`) rather than reading it, and `withEventID` in
`fedapply.go` exists for the same reason. The first version of the new test asserted
`pdu["event_id"] == asked` and failed on a correct answer, which is the kind of failure worth
keeping in a commit message: it is the test learning the shape from the server instead of from
the wish.

## Findings of 2026-12-04 — a device key that was not one, and the difference between "nobody" and "nobody here"

`/keys/upload` stored any object it was given. Two consequences, only one of which a suite
reported:

- **A Required field a client can leave out is a field the server has to refuse.** A
  `device_keys` with no `algorithms`, `keys` or `signatures` came back out of `/keys/query` as a
  document strict readers reject — and they reject it *per user*, so one half-written device took
  the answer for that person's other devices with it. Same class as `device_display_name` twelve
  days earlier: the fix is not a default value, it is refusing to store the thing at all.
- **An identity a client asserts is not a fact the server stores.** A key naming another account
  was published under that account. The check is cheap (`user_id` and `device_id` against the
  access token) and belongs to the token, not to the shape, which is why it is `M_INVALID_PARAM`
  and the missing fields are `M_BAD_JSON`.

**What was *not* done, and is now a queue line:** the signature is still not verified. Checking
the shape and the identity is not checking the bytes the key covers, and a `M_BAD_JSON` about a
missing `signatures` field must not read as though this server validated a signature. The
compatibility helper in `tests/compat/keys_test.go` says it is a placeholder in its own comment
for that reason.

**`device_keys` in a query answer carries three states and they must not collapse.** v1.19: "If
the homeserver could be reached, but the user or device was unknown, no failure is recorded.
Instead, the corresponding user or device is missing from the `device_keys` result." That is
about *unknown*, not about *deviceless*, so: a local account with keys → an object of devices; a
local account with none → an empty object; a name this server cannot answer for → absent, or a
`failures` line. Synapse answers that way and the suite's "query for user with no keys returns
empty key dict" case assumes it. A client deciding whether it can encrypt to a room needs "this
member has never opened an encrypted room" to be a different answer from "I could not ask", and
collapsing the two is the kind of bug nobody can see from the wire.

**Three tests in this repository were uploading keys of the old accepted shape.** Two spelled the
signing key `signing.ed25519:<device_id>` — a name no client sends and no peer looks for — and one
sent `"signatures": {}`. A test fixture that is accepted only because the server checks nothing
will keep passing after the check lands, so the fixtures have to be corrected in the same commit;
`gofmt` cannot tell you which of your own tests were lying.

## Findings of 2026-12-04 — a summary with no block, and a test that pinned the violation

`docs/TODO.md` said `/sync` had no room summary. It had all three values — `m.heroes`,
`m.joined_member_count`, `m.invited_member_count` — computed on every joined room and sent
**loose on the room**, with a comment asserting that "the room summary of spec revision v1.3
lives directly on the joined room". The specification nests them: `JoinedRoom` carries a
`summary` of type `RoomSummary`. A client reads the field, so a server answering every part of
the question was read as one answering none of it. When a value is right and the answer still
arrives as nothing, look at the **parent** before the computation; and be suspicious of a
comment that cites a spec revision for a shape nobody else emits.

Two rules live in that same corner of the specification, and the second was broken the other
way: **"When lazy-loading room members is enabled, the membership events for the heroes MUST be
included in the `state`, unless they are redundant."** Lazy loading keeps the member events of
the window's senders plus the reader, so a summary of five heroes could ship with zero of their
memberships — a room list with five names it cannot render. Heroes now join the set a lazy state
block keeps, with the window still winning: a membership the timeline already carries is the
redundancy the rule excuses, and sending it twice buys nothing.

**`TestLazyLoadedSync` asserted the violation.** It named a member who had "no business being in
the state block" — she was a hero, and the MUST says she belongs there. Amended rather than
relaxed, with the sentence written above the change, in the manner of the 2026-11-27 MSC4186
test: a test that pins wrong behaviour does not merely stop being useful when the behaviour is
fixed, it actively resists the fix, and the next reader needs to know which of the two happened.

The measurement that makes a shape claim real here: emit the old shape again and watch the new
assertions fire. Reading a Go struct cannot show a field that went out under a different parent —
that is what makes it the wrong parent — so `TestSyncRoomSummary` decodes the response bytes and
checks both that `summary` holds the three fields and that nothing of them is left loose.

## Findings of 2026-12-04 — a receipt is keyed by four parts, and its address has one slot

A receipt was stored per (user, room, receipt type). MSC2456/MSC3771 receipts add a fourth part and
say so out loud: *"Each `user_id`, `receipt_type`, and categorisation (unthreaded, or `thread_id`)
tuple must be associated with only a single `event_id`."* Three parts meant a threaded `m.read` was
an update of the row that spoke for the room, and the suite named the symptom exactly — "Non-compliant
servers will typically send the last one only".

**Fixing the key was half the fix.** The content of an `m.receipt` addresses a receipt as
event → receipt type → user id, so there is exactly **one slot** per (event, type, user): even with
both rows stored, the second one written into the content object erases the first. A storage fix that
stops at storage delivers a `/sync` that is still wrong. The specification settles it one line later —
*"receipts SHOULD be batched into one event per room **and thread**"* — so a sync now sends one
ephemeral `m.receipt` per scope and never has to choose between two claims. MSC4102, the proposal the
blocked case is named for, exists only because the shape cannot express both inside one object; a
server that splits by thread is outside the problem rather than cleverer inside it.

The same one-slot shape reappears wherever a room gets **one field** instead of an array, and there
splitting is not available. Both places take MSC4102's stated precedence — the unthreaded claim, the
one that speaks for the room — and say so in the code: the receipt listing endpoint (which now also
carries `thread_id` inside the receipt object, so a thread-only receipt is recognisable) and the
receipts section of a sliding sync, which had been reading `list[0]` and would have quietly dropped
every thread the moment `/sync` started splitting. **Grep for the readers of a value you widen into a
list**; `list[0]` compiled before and compiles after, and only a test that counts notices.

**A column added over existing rows is NULL, and NULL is not the empty string.** SQLite treats each
NULL as distinct from every other, so a unique index that includes a newly added column silently
stops being unique for the old rows, while `WHERE thread_id = ''` finds none of them: the repair that
rebuilds the index has to normalise the values too (`RepairReceiptScope`, weighed by
`TestReceiptScopeOfAnOldDatabaseRepairs`, which writes a database of the old shape and opens it the
way the server finds one). The same trap had already been documented here for pushers — a fourth
column in a scope is always two changes, the index and the existing rows' silence about it.

Federation broke twice over, in a way only a two-server test can show. The outbox keys an entry by its
**edge**, so two receipts for one event sharing an edge overwrote each other in the queue before
either was delivered; and the peer folded the incoming EDU into the same three-part key. Receipts of
two threads now travel on two edges. Worth remembering that the EDU's odd shape (room → type → user →
`{"event_ids": […], "data": {…}}`) is not a lattice invention: it is what Synapse's
`on_receipt_edu` parses, and the spec's own sketch of the EDU omits the event id altogether — which
is issue #1727. Match the implementation you have to talk to, and keep the spec's `/sync` shape for
clients.

Finally, a receipt body that names a thread is checked rather than swallowed, because a receipt is an
"up to" marker and one filed under the wrong thread quietly closes a conversation nobody read: the
specification's three rejections (not a string or empty, a thread on a fully-read marker, an event
unrelated to the thread) are all `M_INVALID_PARAM`, and `"main"` — the main timeline, a *threaded*
receipt that leaves the room's own receipt where it was — trips people up enough to be tested both
ways.

## Findings of 2026-12-04 — what an unread count is measured against

MSC3771 asked for unread counts per thread. Building it exposed two bugs that were already in the
room's counts, and taught one distinction worth keeping.

**The counts were measured from the sync cursor.** `unreadCount` started from `since` and raised it
by the fully read marker, so an unread message left the badge the moment *any* device of that user
synced past it — a sync is not a promise to read. Receipts were not in the anchor at all, which is
the opposite of "when the user updates their read receipt, notifications prior to and including that
event MUST be marked as read". The anchor is now a read-up-to position: the furthest of the marker,
the public receipt and the private one ("the receipt which is more ahead or recent is used"), and the
sync cursor plays no part (`TestUnreadCountsSurviveASyncThatRanPastThem`).

**The "receipt never moves backwards" guard compared two clocks.** It tested the stored receipt's
*own* stream position — the position of the row, i.e. **when the receipt was posted** — against the
stream position of the incoming event. Both come from the same global counter, so for every receipt a
client posts after the fact (which is all of them) the stored row was "ahead" and the new receipt was
silently dropped: marking an old message read did nothing, in any scope. The comparison belongs
between **the two events the receipts point at**. The per-thread walk found it because MSC3771's case
sends its messages first and marks them read afterwards — a client doing the ordinary thing. Worth
adding to the reflex list: *a stream position attached to a record is when the record was written;
the position of the thing it points at is a different number, and comparing them asks a question
nobody meant*.

**Two badges, two questions.** `/sync`'s `unread_notifications` and the push gateway's
`counts.unread` are not the same number and were never going to be. The gateway's is "the number of
unacknowledged notifications" — a room somebody was just invited to should raise a badge, invitation
included, and this server has counted it that way on purpose. `/sync`'s counts are the messages
waiting *inside* a room the user is in, and they start at the membership event that put them there:
an invitation is not a message in the room, and a count that starts before somebody arrived reports a
backlog they cannot reach and cannot clear without posting a receipt for an event they were not
present for. Both are right; a single function cannot answer them, so `unacknowledgedCounts` sits
beside `unreadCounts` and the two test files say which question each answers. Measuring the new
feature against the old number is what surfaced this — `TestUserScript` went from 3 to 4 and the push
test from 2 to 1, and both were correct.

The partition itself came out cleaner than expected. With the filter on, `unread_notifications`
narrows to the main timeline and `unread_thread_notifications` carries one entry per thread; with it
off, the conversations are summed. A thread is read up to where its own receipts say **and** where the
receipt that speaks for the room says, whichever is further — so marking the room read closes its
threads, and marking a thread read says nothing about the room. `main` is a thread for receipts and
not a key in the per-thread block, because the room's own field already carries it. And the
specification again told us to stop shallow: "it is not recommended that the server tracks the full
relationship graph" — an event is in a thread when it carries the `m.thread` relation, which matches
the receipt-check rule written earlier the same day.

## Findings of 2026-12-04 — a suite that runs where a container engine exists, and three things it said on its first run

Four names on the red table had been carrying "no Complement run has confirmed it" while their code
was written and their local tests were green, because a Complement run needs a container engine and
this jail cannot make a namespace. Putting the run in CI settled that, and the first run said three
things before anyone asked.

**A block list is per suite, and one file cannot hold two suites.** `blocked-csapi.txt` is the
client-API table; the server-server package has its own thirteen red names (fourteen when it runs
beside the client-API suite, because its five-second-window tests move with the load) and the two
suites share no test names at all. The workflow ran both with only the csapi table skipped, so the
blocking job returned fourteen documented federation failures as a brand-new red. `blocked-fed.txt`
now exists, copied from the red table in `docs/TODO.md` the same way its csapi sibling is, and
`COMPLEMENT_SKIP_BLOCKED=1` reads `blocked-<suite>.txt`. The lesson generalises: a skip list keyed to
one package applied to two is a list that leaks.

**`-test.list` does not honour `-test.skip`.** Verifying the new list by listing the package with the
skip regexp applied reported all 91 and all 106 names, which reads like a broken skip. It is not
broken: the testing package filters skipped names when it *selects* tests to run and ignores the flag
while listing. Confirmed against a three-test package (`-test.skip '^TestBeta$'` leaves `TestAlpha`
and `TestGammaBeta` running and prints no SKIP line for the third). The same fact explains why a
regression run reports `82 green` rather than `82 green, 24 skipped`. Verify a skip list by wall clock
and name list, never by counting what would run.

**A script written for a human has to be asked again when a pipeline starts reading it.**
`run-suites.sh` printed an honest tally and exited 0 whatever it said, because nothing consumed its
status while it was a developer's convenience. A workflow does consume it, and a red run that returns
0 builds a green badge over a broken server — with the extra trap that an *aborted* run (a panic
inside Complement, which this file warns understates the failures) also returned 0. It exits non-zero
on red, abort, or a suite that failed to launch now.

Nothing about the server was wrong in the way the red suggested, which is the point of running the
suite where it can run: the failing names were the ones already known, and the pipeline is now the
place they stop being guesses. Red names are posted as annotations rather than left in a log, because
reading a log over the API needs a token the developing shell does not have — an annotation is on the
run page, for whoever is looking.

Two more runs the same day, and the pipeline paid for itself. **`TestUploadKey`, `TestRoomSummary` and
`TestThreadReceiptsInSyncMSC4102` pass** — the device-key refusals, the nested `summary` block and the
unthreaded-and-threaded receipts travelling apart are what the upstream suite now agrees with, and all
three names left the block list so a future commit can break them in front of everybody.
`TestThreadedReceipts` was run on purpose and came back red, which is the other half of what a run is
for: that name waits on the server, and the sentence "no run has confirmed it" is gone from both
directions.

The channel mattered as much as the result. The first red `complement` step ran for three minutes — the
suite clearly ran — and reported nothing but "Process completed with exit code 1", because a log behind
a click, behind a token this shell does not have, is not a report. So the tallies and the names are
posted as workflow annotations, which the checks API serves without credentials, together with a rule
worth keeping in mind whenever a suite is summarised: **a non-zero exit that names no failure is a
different event from a failing test** — the run stopped, and the only honest thing to print is the tail
of the log.

The same day, the suite left CI again, and the reason is arithmetic rather than enthusiasm. Measured on
a runner: our own suites 83 seconds and no containers; Complement about a minute to build the image,
three minutes for the client-API suite and five for the server-server one, standing up a homeserver per
case — roughly six minutes and a hundred and ten containers per push, forever, to re-ask questions whose
answers are already written down in docs/TODO.md. And the two failure languages differ: our tests fail
with a sentence naming the function, while an upstream failure names a case and expects the reader to
know which of our endpoints it means. So `ci.yml` runs vet, gofmt, lint and `go test ./tests/...` on
every push, and the upstream suite is reachable on `workflow_dispatch` only — pinned, block lists off,
because a run somebody asked for is the compliance run and should say what it finds.

What is worth keeping from the experiment is the part that cost nothing: the run answered three names
that had been waiting weeks for a container engine, corrected one claim in the other direction, and
turned up a federation name we had not measured in two weeks. A suite does not have to run on every
commit to have been worth running.

## Findings of 2026-12-04 — a token names an event, and the two directions read it differently

`/messages` had a rule it had never written down, and the two open items about it — `TestLeftRoomFixture`
being "one check away" and "token inclusivity is worth a pass" — turned out to be the same rule. The
sentence now pinned in code and tests: **a token names an event; a backward walk starts at that event,
a forward walk starts past it.**

The reason is the token a client actually holds. A `/sync` `next_batch` sits on the newest event the
client has been given, and `dir=b&from=that` asks what happened around here. Treating the token as
already read starts the answer one event too old, so the room replies "anything but here" — which is
exactly what Complement's departed member catches: their page of three is their own leave event plus
the two messages before it, and their own leave is the newest thing they are entitled to see. Forward
from the same token is the mirror: past it, into events that `joined` history visibility then hides
from them, so the page is empty.

Writing the rule exposed a second bug, on the minting side rather than the reading side. A forward
`end` had been issued as *position of the last event + 1* — a cut, not an event — and a cut and an
event are the same number whenever an event sits there. Two messages in one room written back to back
do sit there, and the next page walked past them: a six-message room, paged forward two at a time,
returned four of six, with every token in the walk looking continuous. `TestForwardPagesLeaveNoHole`
counts it now.

The asymmetry in what a page hands out follows from the rule and is the part worth remembering. A
backward page names **the event just beyond its oldest** — which the walk already read, since it fetches
one row more than the page can carry to know whether the room has ended — because walking on from that
token lands on it. A forward page names **its own last event**, because walking forward from a token
means past it. The two cursors are deliberately different shapes, and each is what its own direction
needs to continue without repeating or losing an event. `/context`'s `start` and `end` were doing the
same arithmetic as the forward page and are fixed the same way, with the older block now also fetching
the one row beyond so its `start` names something real.

Two tests moved with the semantics rather than being loosened. `TestMessagesWindow` had pinned
"`from` is exclusive and `to` inclusive in both directions" — the `from` half of that claim was the bug,
so the window between a page's own two tokens now carries the event at `from` as well, and nothing
older than `to`. Both reasons sit above the assertions.

Nothing about the graph walk changed: tokens still name stream positions, the cut is still taken at the
event's graph position, and `notBefore` (the far bound) stays inclusive because it names the event a
window was asked to stop at. The repository method grew one honest parameter — `includeFrom`, honoured
only where it can mean something — rather than a second query or a convention about `+1` that the next
caller would have to rediscover.

## Findings of 2026-12-04 — a power level of 0 is a level, and only the `events` map knows it was written

A room may lower one event type with `{"events": {"madeup.test.note": 0}}`. The check asked
`power.EventRequired(...)` and then repaired a zero with `if required == 0 { required = fallback }`, so
the room's lowering read as "the room said nothing" and came back as the state default of 50 — the
opposite of what was written. `EventRequired` now returns the level and whether the `events` map named
that type, and the fallback applies to the unnamed case only.

The distinction is only available in that map. Go's zero value cannot tell an absent field from a field
written as 0, which `power.ApplyDefaults` already says about `kick`, `ban`, `redact` and `state_default`:
a room that deliberately writes `state_default: 0` is still read as 50, and fixing that would mean
parsing the levels with the presence of each key kept. Recorded as a limit rather than quietly left out.

## Findings of 2026-12-04 — an ignore list applied to one endpoint is applied nowhere

MSC3023 was implemented where `/sync` builds a timeline, and the same words then arrived through every
other door that reads history: `/messages`, `/context`, `/search`, `/relations`, sliding sync, and the
thread digest, which not only listed the ignored user's reply but counted it and quoted it as the
thread's `latest_event`. Verified by running the assertions, not by reading the code: all five carried
the message, the digest counted two where the reader is allowed one.

Two things came out of writing that down. The specification's rule is about the reader rather than about
an endpoint — "the client will no longer receive events sent by that user, with the exception of state
events" — so a per-endpoint implementation is the wrong shape; the filter belongs next to the list
itself and every read applies it. And the rule as implemented was **too strict as well as incomplete**:
it kept only `m.room.member` from an ignored sender, while the specification says "Servers must still
send state events sent by ignored users to clients", state events as such, because a room that cannot
say who renamed it renders as a room where things silently happened. Fixing the coverage therefore also
loosens `/sync`.

The MSC3856 thread digest has its own sentence for the same reason: its `count` "does not include events
sent by ignored users", and a digest that counts them reports a conversation longer than the reader is
allowed to find. The expectations for all of this live in `tests/compat/ignored_reads_test.go`, skipped
with the reason and the inventory above it, so the work is a `t.Skip` away from being a failing test
rather than a discussion.

## Findings of 2026-12-04 — how a release reaches the running server, written down because it cost two attempts

The host that serves `lab.example.org` is reachable from this jail over ssh as `operator@host.example.org`,
and podman works *there* — the broken engine is this jail's, not the machine's. Two things cost a step
each:

- **`ssh` refuses its own system config here**: `Bad owner or permissions on
  /etc/ssh/ssh_config.d/20-systemd-ssh-proxy.conf`, which aborts before the connection is even tried. `-F
  /dev/null` ignores system config and the key works; the file's ownership is a host fix, not this
  repository's business.
- **`lattice.service` is a quadlet unit, so `podman restart lattice` and `systemctl --user restart
  lattice.service` are not the same act.** The unit's `Image=` is `ghcr.io/enimatek-nl/lattice:latest`, and
  neither `systemctl restart` nor `podman restart` pulls. Deploying is therefore two steps: `podman pull`
  the tag (`:latest` and the pinned `0.2.30`, so the rollback image stays on the host), then restart the
  unit. The old image id is recorded in `docs/TODO.md` for exactly that reason.

What the deployment looked like when it was right: the unit active with `NRestarts=0`, `server_version`
answering `Lattice/0.2.30` through Caddy, `/_matrix/federation/v1/version` agreeing, and the image's
`org.opencontainers.image.revision` label naming the commit the tag points at — the last of those is the
one that distinguishes "deployed" from "the image that happened to be cached".

A related dead end, closed rather than queued: `GET /_matrix/client/v1/login` answers 404 on this server
and that is **correct**. The Client-Server API versions endpoints individually, not the API as a whole —
`/login` is specified under `v3`, and only the endpoints the spec puts under `v1` (media, `/rooms/{id}/summary`,
`/rooms/{id}/threads`, the registration-token validity check, admin) belong there, which is how `routes.go`
registers them. Synapse's willingness to answer both is its own tolerance, not a requirement, so there is
no aliasing work to do.

## Findings of 2026-12-04 — copying a password hash is not the same as copying a password

`import-synapse` can carry a Synapse password over, and four things had to be true for that to mean the
person can sign in afterwards. They are recorded here because each one fails quietly.

- **Synapse hashes `NFKC(password) + pepper`, truncated to 72 bytes** (`synapse/handlers/auth.py`,
  read 2026-12-04), Lattice the bytes it was given. A `bcrypt.CompareHashAndPassword` of an imported
  hash against the typed password therefore fails for every account whose server configured a pepper,
  and for any account whose password contains a character that is not NFKC-stable even when the pepper
  is empty. The stored string does not say which form it is: `persist.User.PasswordScheme` does.
- **`$2b$12$…` carries its work factor in the string**, and Go's bcrypt writes `$2a$` while Python's
  writes `$2b$`; verification accepts both. So the prefix is not worth asserting and the cost is:
  Lattice's `bcrypt.DefaultCost` is 10, current Synapse installs store 12, and a rewrite that fell
  back to the default would halve every migrated account's work factor while looking like a migration.
- **Normalising on the way out is not optional.** Rewriting an imported hash over the raw bytes of one
  login makes the account's password spelling-sensitive from the day it was migrated — Synapse has
  always compared the normalised form, so both spellings worked there and one of them stops working
  weeks later with nothing in the log. A rewritten imported account therefore keeps a scheme marker
  (`nfkc`) and the rule travels with it. Native accounts keep the empty scheme; a test pins that the
  NFKC rule does not widen what authenticates them, because that would be a silent change to what a
  password is on this server.
- **An account with no hash is a correct refusal, not an error.** `bcrypt` answers an empty hash with
  "hashed secret too short", which reached the client as a 500; `-password lock` and a Synapse account
  without a password now both get `M_FORBIDDEN`.

The pepper is a **migration setting, not a deployment one**: each imported account rewrites its own
hash on its first successful sign-in, so once no account carries the `synapse` scheme,
`-synapse-pepper` / `LATTICE_SYNAPSE_PEPPER` can be removed. `-verify` is planned to report how many
are left.

## Findings of 2026-12-04 — keys move by themselves; trust does not

Measured on a real Synapse 1.165 (the source `import-synapse` is being written against), then
reproduced in the fixture suite. Each of these is a way an import can finish green and leave the
person worse off than before.

- **The signature that says "this device is mine" is not in the device key object.** The object in
  `e2e_device_keys_json` carries only the device's own signature. The signature made by the user's
  self-signing key sits in `e2e_cross_signing_signatures` as `(user_id, key_id, target_user_id,
  target_device_id, signature)`, where `user_id`/`key_id` is the **signer** and the `target_*`
  columns the **signed object** — a device when `target_device_id` is a device id, a cross-signing
  key when it is a bare base64 key. Copying objects without that table produces devices every
  client shows as unverified, and nothing in a diff shows it.
- **`e2e_cross_signing_keys` keeps every rotation**, as its own row with its own key id: 100 rows
  for 23 users, 48 of them superseded, unique on `(user_id, keytype, stream_id)`. "The key the
  account has" is the row with the highest position. Lattice stores cross-signing keys keyed by
  id, so an import of the whole table serves a client several master keys per user — the revoked
  ones included — which is worse than importing none.
- **The same table caches other homeservers' users**: 67 of those 100 rows were matrix.org,
  peer.example.org and four more domains. Writing them into `persist.CrossSigningKey` would make
  this server answer, from local storage, for keys its own users merely had to verify.
- **`devices.hidden` is a dehydrated session, not a device** (MSC2697/MSC3202): 33 of 60 rows on
  the real source. For a bot, the hidden rows' `device_id` values *are* its cross-signing key ids,
  so an importer that treats `devices` as "the sessions" would present a user's master key as a
  session to trust.
- **Two olm counters, one unique index.** A device's one-time pool and its fallback keys come from
  separate olm accounts, each counting from the start, so the same key id appears in both source
  tables (`AAAAAAAAAAw`, `AAAAAAAAAAA`). Lattice keeps both kinds in `one_time_keys` under
  `uq_otk_user_device_key (user_id, device_id, key_id)`, so the second write overwrites the first
  and silently converts an available key into a fallback one, or the reverse. `import-synapse`
  gives the id to the pool (that is what peers claim from) and reports the fallback it left. The
  durable fix is a key that includes `fallback`, which is a migration rather than an import
  detail, and is recorded as such.
- **Device-list positions are the one stream id that travels between servers.** A peer keeps the
  highest position it saw per user under a domain (`device_lists_remote_extremeties`), so a
  takeover that keeps the domain and starts its own positions at 1 does not look new to those
  peers — it looks older, and they never ask again. Hence: start above the source's
  `device_lists_stream` position (1211 measured) and let the server start after the import, since
  a running server's counter lives in memory.
- **A Synapse can serve several domains**, and `users` then holds several. Reading that as "not a
  single-server database" and reporting no accounts was the wrong answer: the honest one is "these
  domains, and this run writes the accounts of the one this server serves".

## Findings of 2026-12-04 — the client's data moves as bytes, and only one stream number travels

The account-data and key-backup half of `import-synapse` (M5) is mostly bytes: Lattice cannot read any of
it and does not need to. What it has to do is carry the bytes unchanged and *say* which of them it could
not. Measured on the same live Synapse 1.165 snapshot as M4, then reproduced in the fixture suite.

- **A key backup is only as good as the key that signed it.** `e2e_room_keys_versions.auth_data` is
  `{"algorithm":"m.megolm_backup.v1.curve25519-aes-sha2","public_key":…,"signatures":{"<user>":{"ed25519:<master id>":…}}}`:
  a signature made by the account's **master key**, checked by the client before it restores a single
  session. A backup imported without that key — `-only backup`, or a backup made before a rotation and
  never re-signed — is a complete, correct, unusable pile of ciphertext, and the failure appears as
  "restoring failed" on somebody's phone with a green migration report behind it. So the run reads the
  signer key ids out of `auth_data` and reports the ones this server does not hold.
- **Deleted backup versions stay in the table, and so do their sessions.** `deleted=1` is not a row
  removal: on the real source `@operator` holds version 1 (`deleted=1`) beside the current version 2 with
  its 1899 sessions. An importer that reads `e2e_room_keys` without joining the version's `deleted` flag
  resurrects a backup the person threw away — which a client then offers to restore, and cannot.
- **`/room_keys/keys` without a version is the *current* backup, not the sum of all of them.** The import
  carries every version the person kept; the endpoint answers one. Asserting "the number of imported rows
  equals the number the endpoint returns" is a test of the endpoint's arithmetic, not of the import.
- **Only the device-list position has to be beaten.** M4 seeds this server's stream positions above the
  source's `device_lists_stream` value because peers compare that number *across servers* and cache a
  lower one as stale, never asking again. The account-data position (41452 measured) is nothing like that:
  a sync token belongs to one homeserver, and no client arrives here holding a number minted there. Every
  imported row still gets its own fresh position — a distinct one per type, so that a client syncing from
  the beginning receives each as a change instead of one type arriving with five behind it — but copying
  the source's generator position would only turn this server's counter into a museum of the old one's.
- **Per-room account data survives its room being absent.** 24 of `@operator`'s 26 `room_account_data`
  rows name rooms a brand-new server has never seen. Dropping them because the room is unknown would
  discard the person's own tags and settings for rooms that arrive later over federation; keeping them is
  free, and the run counts them so the number is not mistaken for an error.
- **The schema you remember is not the schema you get.** Accounts live under `users.name`, not
  `users.user_id`; the generator positions live in `stream_positions (stream_name, instance_name,
  stream_id)`, where the column holding the *position* is `stream_id`; and `servers` is gone from 1.165.
  `internal/synapseimport/source.go` asks the file which tables and columns it has, which is the only
  reason M5 ran against the real thing on its first attempt.
- **A fixture builder that returns early is a suite that passes while testing nothing.**
  `tests/fixtures/synapse.go` returned as soon as it had written an account's key ring, so any account
  with keys silently held no account data, no backup, no pushers, no tokens — and the M4 tests, which
  needed none of those, stayed green. The M5 tests found it because they asserted on rows that could not
  exist. Worth remembering as a shape: the bug was not a wrong assertion, it was a builder whose tail was
  unreachable for the interesting input.

## Findings of 2026-12-04 — a push rule is a path, its switch is elsewhere, and `[]` is not a definition

The push half of `import-synapse` (M6) looked like the easy section: two tables, a list of rules, a
list of endpoints. It held the sharpest finding of the whole migration so far, and the real source
produced it before any test did.

- **An empty JSON list is the source saying nothing, not the person saying "never".** Synapse leaves
  `actions='[]'` and `conditions='[]'` on a rule whose switch somebody touched and whose definition
  nobody changed: measured on `@operator`, the rows `global/underride/.m.rule.message` and
  `global/underride/.m.rule.encrypted`. Import those two columns as a definition and this server's
  rule "notify on messages" becomes a rule with no conditions — which in every push engine matches
  **every** event — and no actions, which notifies on nothing. Everything behind it in its kind goes
  quiet too. The first rehearsal did this and reported it as a success ("carry the person's definition
  from the source now"). The question an importer has to ask of a rule column is not *is it filled*
  but *does it have entries*, and a row that answers nothing should change nothing.
- **A Synapse keeps only what a person changed, so the defaults are not in the database.** The rules
  of the specification come from Synapse's code. An import that copies `push_rules` gives the migrated
  account its two room mutes and no mention rules, and the person experiences that as a phone that
  stopped buzzing for their own name — with a settings screen that shows nothing wrong, because it
  shows what is stored. Hence: seed this server's default set first (`service.DefaultPushRules`), then
  apply the source on top, then mark the account with `User.PushRulesVersion`.
- **`push_rules` has no `enabled` column.** The switch lives in `push_rules_enable`, keyed by the same
  rule path, and a row is written only when somebody touched the rule: **absence means enabled**. Read
  only the rules table, and everything the person muted arrives switched back on; read the enable table
  naively — with a map lookup and no "was it stated" — and everything they never touched arrives
  muted. Both halves of that sentence were bugs in this order.
- **A rule's identity is a path**: `global/room/!abc:example.org` is scope, kind and id in one column,
  and the id is a room id or arbitrary text. Split on the first two separators only.
- **Pushers keep their device in 1.165** (`pushers.device_id`), with `access_token` alongside as the
  historical way to say the same thing; the column is `enabled`, not `deleted` (the tombstones live in
  `deleted_pushers`, eight of them on this source, and a tombstone is not a wish). A pusher whose
  device is gone is still imported: silencing somebody's phone because a session record disappeared is
  the migration doing harm. It is reported as well, because an endpoint no client can list is an
  endpoint nobody can revoke.
- **`/pushers` answered `"device_id":""`** for an endpoint without a device, in a function whose own
  comment promised the field is optional. The comment was right and the struct literal was wrong: an
  empty string is not a session id, and a strict client is being asked to match one. Found by looking
  at the response for an imported pusher rather than at a test — the case no existing test had.
- **The harness could not register a second member of a server that was not `test.server`**: the
  assertion in `Register` hardcoded that domain, which is fine until a test runs over a database whose
  accounts are `@user:matrix.test` — as every import test does. The harness now carries its own server
  name, and a hand-built test server passes the config it was built with.

## Findings of 2026-12-04 — a session is a row, not a signature, and a filter id is a client's memory

The last data section of `import-synapse` (M7) moved two kinds of thing that look trivial and are
not: saved sync filters, and the access tokens that keep people signed in.

- **A token this server did not sign can still be a session it holds.** Lattice access tokens are
  JWTs signed with the server secret; Synapse hands out opaque strings (`syt_…`, 43 characters) that
  no secret here can reproduce. The fix is not a compatibility shim around the signature but the
  model both Synapse and Element already run on: **the session row is the authority**. A string that
  does not parse is looked up; a row that holds it is a session, whose identity, expiry and revocation
  all come from the row. `/logout` deletes the row and the token dies — nothing in the string keeps
  it alive. Verified live: a token minted by the old server answered `/account/whoami` and `/sync`
  against a Lattice started on the migrated database, while an invented string got 401.
- **Which is exactly why the section is opt-in.** Importing a token puts a key that works, with no
  password, in whoever holds the string. `-sessions` is not decoration: the default section set is
  "every ready section that is not opt-in", and a run that did not name it leaves zero live
  credentials — pinned by a test that checks the empty result, not the wording of a warning.
- **A filter's id is part of the filter.** A client stores the id, not the body it sent, and sends the
  id on every `/sync` from then on. So the ids travel unchanged, `"0"` included: Synapse counts from
  zero. An importer that let the target issue fresh ids would produce a client quietly syncing with
  somebody else's filter.
- **`NextFilterID` was bounded by the wrong column.** It returned `max(id)+1` — the row id — while the
  number that must never repeat is the `filter_id` a client holds. Those coincide only as long as
  every filter was created here. Bounding the counter by the ids in use is a two-line change that is
  invisible until the day an account arrives with ids of its own.
- **`user_filters` does not agree with the rest of a Synapse about where an account lives**: measured,
  `user_id` holds the *localpart* and `full_user_id` the MXID, and rows upgraded from older versions
  carry only one of the two. Read one column and you find no filters for the person who has four.
- **Filter bodies are blobs.** Scanned into a Go string they arrive fine, but a verification script
  that compares them against the imported text sees `bytes != str` and reports a difference that does
  not exist. All four bodies were byte-identical.
- **`access_tokens.puppets_user_id` is not a session.** It is an administrator acting as somebody
  else, stored as a token row beside the real ones. Importing it imports the permission. It is left
  behind and counted.
- **A refresh token carries two expiries and the person means the hard one**: `expiry_ts` slides with
  each refresh, `ultimate_session_expiry_ts` does not. Honoured together, the session ends when its
  owner decided it would; honoured as the sliding one, it quietly outlives the decision. Measured
  against nothing on this source — `refresh_tokens` was empty for all 27 tokens — which is precisely
  why the fixture carries the shape.
- **None of the source's 27 tokens had an expiry**, which is the same reading Lattice uses for
  `ValidUntilTS = 0`. Carrying "no expiry" as 0 is a match, not a coincidence; inventing a lifetime
  would have logged people out at a date they were never told about.

## Findings of 2026-12-04 — verifying a migration means agreeing with the import about what is missing

M8 built `lattice import-synapse -verify` and `docs/MIGRATE.md`. The plan expected a diff tool to be the
easy last step. It was where three things about the earlier seven came back, and one number about the
live server was wrong until the second of them was fixed.

- **A verifier that re-decides becomes an accusation.** The first draft asked each side independently
  "how many push rules are there" and found differences wherever the import had *chosen* to leave
  something behind: a Synapse rule whose `actions` and `conditions` are both `[]`, a token that
  `puppets_user_id` marks as an administrator acting as somebody else, a device marked hidden, a
  cross-signing row a rotation superseded, a backup version the person deleted. Every one of those is a
  judgement `internal/synapseimport` already makes and reports with its reason. A tool whose exit code
  gates a cutover cannot disagree with the code it is checking, so the decisions moved into shared
  predicates — `classifyPushRule(row, known)` and `tokenImportable(row, now)` — that the writer and the
  verifier call. The writer's behaviour is unchanged and its tests did not move; what changed is that
  the two sides can no longer mean different things by "importable". Giving the classifier the
  `known` argument (does this server define this rule?) also caught a case neither side had: a
  specification rule the person only switched is `ruleSwitchOnly`, and its switch is now compared too.
- **`OneTimeKeyRepo.Count` counts fallback keys.** Its name and its doc comment are about the pool
  ("how many keys a device still has available"), and Lattice keeps a device's one-time keys and its
  fallback keys in one table under one index, so the answer includes both. Adding it to a fallback
  count measured from `Available(…, fallback=true)` made a fresh import read *bigger* than its source:
  the real run reported "628 pool keys against the source's 621: keys appeared from nowhere" for an
  account whose import was correct. The repo is not wrong — the caller wanted a pool and asked a
  question about a table. `verifyKeyPools` now takes the pool as `total − fallback`, and the runbook
  keeps the direction as the rule worth remembering: a target holding more than the source is always a
  difference, because keys cannot appear from nowhere.
- **The counts that meant "what matched".** Reporting `here` as `len(rows)` while listing a difference
  made a check read `source 11, here 0` when one key of eleven was missing — true of nothing. `target`
  is now incremented per object that is present, byte-equal and self-verifying, so `here 10` means ten
  keys a peer can use.
- **A `-json` run owes one document.** `-verify -json` printed the `-sessions` warning, then the
  inventory, then the verdict: three documents on one stream, unparseable. A script asked for JSON gets
  JSON; the prose warnings and the inventory report are for the text form, where the eye wants the
  source picture above the verdict. The safety warning was not deleted, it moved: the per-account note
  about tokens becoming live sessions is in the JSON report itself.
- **A schema version lives in a table, not in the pragma.** `PRAGMA user_version` is 0 on the live
  Synapse (schema 95) because Synapse keeps its version in `schema_version`, whose only row is
  `('X', 95, 1)` — a `Lock` column first, `version` second, `upgraded` third, the `Lock` constrained to
  `'X'` so a second row cannot appear. `Source.probe` reads that table by name, so it got 95 while a
  probe of the pragma got 0 and made me file a bug that was not there. Worth writing down because the
  easy way to read a SQLite file's version is the wrong one here.
- **The source moved while the feature was being built.** The Synapse to export from is now container
  `synapse`, database `/data/db/homeserver.db`, `server_name: "matrix.example.org"` — it was
  `synapse-server` and `/data/homeserver.db` when M1 measured it eight hours earlier. Nothing in the
  importer names either, which is the point of probing a source instead of remembering it; and
  `docs/MIGRATE.md` writes the container name as `<synapse>` for the same reason. Two container-engine
  habits changed with it: `podman cp` into that container began failing with a stale pause-process
  error, and `podman exec` no longer forwards a heredoc unless asked with `-i`.
- **Measured, what the six accounts of `matrix.example.org` have to lose**: 26 real devices plus 33
  dehydrated sessions, 21 device keys, 18 current cross-signing keys with 15 superseded rows behind
  them, **1054** one-time keys and 20 fallback keys of which 13 fit (the rest share a key id with a
  pool key still on offer), 100 account-data rows of which 19 live in rooms this server has never
  seen, 3 backup versions holding **3075** sessions, 11 room mutes and 7 pushers, 9 saved filters, and
  24 tokens of which 22 are sessions someone holds. `-verify` reads all of it and says every account
  matches; with one device key deleted it names the device and exits 1.
- **Notes are the part of a report a person reads twice.** The two differences a migration always has —
  a pool the person's own devices have been consuming since the import, and rows this server has
  because somebody is using it — would make `-verify` correct for the hour after a cutover and useless
  after a week if they failed it. They are said as notes, and the note names the reason
  ("consumed by the person's own devices since the import, which is what a pool is for") rather than
  the number alone.

## Findings of 2026-12-04 — "still in their channels" is two serverside facts, and neither one errors

The acceptance criterion for the import arrived in the operator's words: an account moves, Lattice is a
drop-in replacement in its most basic form, the user does not log in again and **is still in their
channels**. The first half was built. The second half turned out to be a section that was never in the
plan (`rooms`), and the walk to it produced four things worth not rediscovering.

- **The client's first request after a takeover was a hard error.** `Service.ParseToken` answered an
  unreadable `since` with `M_INVALID_PARAM`. Nobody notices in a test suite, because every test's token
  was issued by the server it posts to. In a migration the token a carried client holds was issued by
  *another server* — Synapse writes `s1054_110_0_…`, which is not a Lattice stream position — so the
  first thing a migrated client does is fail. The specification's answer for a `since` the server cannot
  use is `M_UNKNOWN_POS`, and a client acts on that by dropping the token and syncing from the start:
  one invisible full sync. A request error is a message it shows and retries. One line, and it is the
  difference between "no re-login" and an account that looks broken the moment it wakes up.
- **Membership is not history, and importing it is not a slippery slope.** "No history" is a rule about
  events nobody needs; `local_current_membership` is the old server's per-(user, room) answer to a
  question this server has to answer for itself, and a room's *current state* is what a member server is
  entitled to hold. Synapse has had the first since forever and the second in `current_state_events` +
  `event_json`: 32 rooms and **243 state events totalling 178 KB** for the six accounts measured, against
  a 267 MB database. A room list is cheap. Pretending otherwise leaves a person staring at an empty
  start page while twelve rooms still count them as a member.
- **A room list is the visible half of three facts, and the other two fail silently.** *Speakable*: this
  server authorises a new event against its own state, so a membership without `m.room.power_levels` is
  a channel you can read and cannot type in. *Reachable*: destinations for an outbound event come from
  the room's members, so writing only the imported user's row produces a server that sends a message to
  nobody and reports success — which is why the section writes every member the state names (67 rows for
  one account). *Attachable*: a room with no forward extremity has no `prev_events` for the next event,
  and an event with no predecessors is one no peer will examine; imported state is stored as outliers,
  and an outlier is normally not a leaf, so the leaves of what was imported get seeded deliberately.
- **Room version 11 and 12 store no event id inside the event.** The id is the reference hash, which
  Synapse has already computed into `current_state_events.event_id`. Reading `event_id` from the parsed
  JSON works on every fixture written before 2026 and fails on the majority of a real server's rooms —
  the live source held 18 v12 rooms out of 32. The column is the answer; computing the hash would be
  correct too and slower.
- **An imported event is copied, not re-encoded** — same rule as every signature elsewhere in the
  importer, now with a second reason: the bytes *are* the id.
- **`forgotten` is not a column any more.** Newer Synapses moved it to `accounts_to_rooms`; the live
  source has neither. So the importer probes, treats absence as "not forgotten", and a fixture cannot
  exercise the branch at all — recorded rather than tested around, because inventing a column to make a
  test pass is how a report starts lying.
- **Measured end to end** on `matrix.example.org` into a throwaway database: 50 memberships (28 joins,
  1 invite, the rest left) and 377 state events across six accounts; `/sync` answers with the rooms,
  their names as `m.room.name` state, their heroes and member counts, an invite as an invite, and a left
  room not joined; **a message sent into an imported room was authorised and came back on the next
  sync**; `-verify` clean at exit 0 on membership and byte-equal state; one deleted membership naming
  `!<room-id>:matrix.org as join` at exit 1. What the rehearsal could not show is the thing the
  runbook now says out loud: scrolling up in a migrated room meets an empty room until this server can
  ask a peer for a room's past.

## Findings of 2026-12-05 — calling is a signature, and the SFU is a peer with opinions

MatrixRTC over LiveKit, built from MSC4143, MSC4195, MSC4196 and MSC4354. The media never touches
this server; every interesting failure does, because all of it is decisions.

- **A `*matrix.Error` handed back as an `error` is not nil when it is nil.** This one cost the whole
  federation suite a connection close per message send:

  ```go
  stickyDuration, err := stickyDurationParam(r)   // err is now *matrix.Error, boxed into `error`
  ...
  if err != nil { a.writeError(w, r, err) }        // true, every time, with nothing behind it
  ```

  `readRawBody` had already given `err` the interface type, so the assignment stored a typed nil and
  the next check believed it. It does not panic at the check — it panics inside `writeError`, unwrapping
  nothing, and Go's HTTP server turns that into a closed connection with no status line. The rule: a
  helper returning `*matrix.Error` gets its **own** variable name. Worth knowing because the symptom
  (EOF, no log, no status) points at the network and not at eleven lines of handler.
- **MSC4354's order of operations is the bug, not the fields.** The timeline filter is applied
  *before* the dedupe against `timeline.events`; inverted, an event the filter removed disappears from
  the response entirely — not in the timeline (filtered), not in `sticky.events` (it "was" there). The
  other two easy ones: a non-positive `sticky_duration_remaining_ms` is forbidden, so an event expiring
  while a response is built must be dropped rather than sent with 0; and history visibility is *not*
  applied to sticky events, which reads like an oversight until you remember the guarantee is about
  reliable delivery rather than about reading a room's past.
- **Stickiness is a column or it is a lie.** The live set has to survive a restart, a restore, and a
  sync resuming from an old token, and it has to answer three callers that must agree: a sync, a
  webhook deciding whether a caller stays on an SFU, and a reconcile pass. Timers do none of that.
- **`sticky` is not protected from redaction**, so a redacted event is an ordinary event — and the
  expiry has to be cleared in the same update, because a redacted event that still answered the sticky
  query would go on being delivered eagerly, to everyone, forever.
- **LiveKit's Twirp gateway refuses unknown fields.** It is JSON, so the temptation is to add the
  field that "obviously" expresses intent (`revoke_token_ts` was the one wanted here) and read the
  400 later. Only fields the message defines, and errors compared by their `code` member: `CreateRoom`
  is idempotent in practice, and `room_already_exists`/`participant_not_found` are successes wearing a
  4xx coat.
- **The official server SDK is not worth it for three calls.** `livekit/server-sdk-go/v2` pulls
  pion/webrtc, a cgo `opus` binding, grpc, psrpc, protobuf and cel-go — a few hundred modules and a C
  toolchain in the graph, while the release image builds `CGO_ENABLED=0`. Two RoomService writes and
  one listing are forty lines over an `http.Client` and the JWT signing already in the tree.
- **A webhook is authenticated by a JWT the SFU mints**, `Authorization: Bearer`, signed with the
  operator's API key and carrying that key id as `iss`. Verifying means exactly that — algorithm
  pinned, issuer compared against `-livekit-key`, signature checked — not a comparison of a shared
  secret string, and not the Matrix auth middleware: the SFU has no Matrix token and never will.
- **Removing a participant does not revoke their token** on a self-hosted LiveKit (the upstream PR
  has landed nowhere yet), so the enforcement point is the participant-joined webhook plus a reconcile
  pass, and the token's `exp` is the backstop. Two of the three must be able to fail without the
  homeserver noticing: a lost webhook costs a minute, and a missing participant removal must never
  make leaving a room fail — hence off the request path, on the maintenance cadence.
- **`nbf` is now, not a minute ago.** The access-token helper elsewhere in this repository signs
  tokens with an hour of clock leeway on purpose; copying that habit here would break the only
  revocation mechanism LiveKit Cloud has, because revocation keys off `nbf`.
- **`iss` is the key id, and the pair is one entry of the SFU's `keys:` map.** Three flags, not the
  two the question implied: URL, key id, secret. Half a pair is the failure worth refusing at
  start-up — it shows up as media that never arrives, an hour into a call, and no log line on either
  side that says "signature".
- **A room that can hold a call is born able to.** MSC4196: put the open `m.rtc.slot` in
  `initial_state`, because MSC4143 gates the slot behind `state_default` and `private_chat` gives that
  to the creator alone. A room where only the creator can start a call is a room where calls do not
  happen. `public_chat` is excluded, and the `encryption` block appears exactly when the room also
  declares `m.room.encryption` — mandatory in an encrypted room, forbidden in an unencrypted one.
- **Measured against the running stack** (`livekit`, `livekit-redis`, `livekit-eturnal`,
  `synapse-livekit` on the same host): the SFU has `turn.enabled: false` and two key ids, so Lattice
  takes one pair and the SFU's config otherwise stands; `jwt.example.org` is the sidecar,
  CORS-open, which is what a browser-calls-the-service legacy flow needs and a homeserver endpoint
  does not. `LIVEKIT_FULL_ACCESS_HOMESERVERS` exists only because that service has to ask a
  homeserver whether a user is in a room — in Lattice that is a row.
- **What the tests do not prove**: no test here puts audio on the wire. The stand-in SFU records that
  the room was created *before* the token was handed out and that a removed identity is the derived
  one, which is the decision layer; two browsers in a real call is M1, and M1 is a person's afternoon.

### Measured against the running SFU, because three of these were guesses

`sfu.example.org`, with the operator's own API key pair, one room created and read back. The
question was whether the hand-rolled Twirp client speaks LiveKit's language; the answer changed code.

- **The homeserver's own token needs `roomCreate`, and `roomAdmin` is not it.** A token with
  `roomAdmin: true` was refused `CreateRoom` (`401 {"code":"unauthenticated","msg":"permissions denied"}`)
  while being accepted for `ListParticipants` and `RemoveParticipant`; a token with `roomCreate: true`
  was the reverse — it created the room and was refused both of the others. Neither grant alone does
  the two things Lattice does with one key pair, so `apiToken` carries both plus the room, and a test
  pins that set from the header the stand-in SFU saw. This is the single most valuable thing the probe
  bought: the code as first written would have created no rooms, on every request, in production.
  MSC4195's prohibition on `roomCreate` is about the *client's* token; the sentence does not carry
  over to the one that never leaves the process, and reading it as if it did is exactly how this bug
  would have been written.
- **`CreateRoom` is idempotent at the wire level**: asking twice returns the same `sid` with HTTP 200,
  no `room_already_exists`, so the special-casing stays as tolerance for a different gateway rather
  than as the expected path.
- **The "already gone" answer is `not_found`, not `participant_not_found`.** Removing a participant
  who is not there is `404 {"code":"not_found","msg":"participant does not exist"}`. Matching the
  string a guess would produce leaves a reconcile pass logging a failure every minute about rooms that
  are already clean, which is the difference between a safety net and noise an operator mutes.
- **A room the SFU no longer has is refused, not reported empty**: listing a room that does not exist
  answers the same 401 as a permissions problem, so an SFU restart reads as one line per room on the
  reconcile pass before the rows age out. Recorded here because the log line will otherwise be read as
  a bug in the pass.
- **Wrong secrets are refused loudly** — `invalid authorization token: token signature is invalid` —
  so a mismatched key pair is a visible failure rather than a silent one.
- **What was not probed**: the participant-joined webhook (the operator's SFU has `webhook.urls`
  unset, and setting it points their LiveKit at Lattice, which is a deployment decision and not a
  test), and whether `empty_timeout` and friends are accepted as unknown fields — a field the
  implementation does *not* send, which is the safe side of that question.

## Findings of 2026-12-05 — what a live call asked for that no test had thought of

v0.2.32 was deployed against the operator's SFU and exercised with two accounts on the running
server. Everything the stand-in SFU had been checking still held — the LiveKit room exists before the
token is answered, the derived room name and identity match an independent Python derivation of
`base64raw(SHA256(CanonicalJSON([room_id, slot_id])))`, `sticky.events` arrives with a positive
remaining duration when the timeline window excludes the event, a non-member is refused with
`M_FORBIDDEN`, a webhook signed with another secret is refused — and two defects surfaced that every
local test passed over.

- **A code that must be branched on is a value, not a substring.** The first version of
  `isLiveKitAbsent` matched `"code":"not_found"` against `err.Error()`. But the error the caller
  holds is produced by the function that *renders* that body into a sentence —
  `the LiveKit SFU refused RemoveParticipant with HTTP 404 not_found: participant does not exist` —
  so the quotes were gone before the comparison and the match never fired. The live SFU therefore
  reported a failure for a participant who was simply already gone, while the compat suite stayed
  green: the fake's answer went through the same rendering, and the reconcile pass logs a removal
  failure and continues, so the test that only asserted "no error" passed for the wrong reason. The
  fix is a `liveKitAPIError` type carrying `Code` plus `liveKitCodeOf`/`errors.As`, and a test that
  asserts the *count* of what was removed. The general rule costs nothing to state and is easy to
  skip: never compare a value against the prose that wraps it.
- **MSC4354 is not in a spec release, so its clients speak the unstable name.** The proposal's own
  *Unstable Prefix* section says the query parameter is `org.matrix.msc4354.sticky_duration_ms`.
  Honouring only the stable `sticky_duration_ms` did not lose an optimisation — it made a member
  event ordinary, and MSC4195 tells the homeserver to remove any SFU participant that no **live
  sticky** member event names. A call would have been thrown out at the moment it started, on every
  client written today. Both spellings are now read, and it is the cheapest kind of interop: one
  extra name for the same integer.
- **What was deliberately not duplicated: the unstable *response* names** (`msc4354_sticky` for the
  sync section, `unsigned.msc4354_sticky_duration_ttl_ms`). A client that reads only those sees
  sticky events while they are inside the timeline window — which is where a live call's member
  events are — and misses them only in a gappy sync after a reconnect. Emitting the section twice
  would double the payload of every room with sticky events, on a bet about which name a client
  reads. Recorded as the first thing to settle if M1 shows a client that cannot see a running
  session: it is a few lines, not a redesign.
- **`/send` is PUT here, as the specification says**, and the error says so (`this endpoint accepts
  PUT`). Worth writing only because a test script that reaches for POST gets a 404-shaped surprise
  and reads it as a missing feature.
- **The MSC4143 member content is `{"slot_id": …, "member": {"id": …, "membership": …}}`**, not the
  flat `member_id`/`membership` of the legacy `org.matrix.msc3401.call.member` event. A probe that
  sends the legacy shape is not rejected — it simply names nothing, so the webhook decides the
  participant is unclaimed and removes them. That is the correct outcome for the wrong input, and it
  is exactly the kind of failure that reads as "the server is broken" when the client is.

## Findings of 2026-12-05 — what a peer is handed has to be valid for the room's version

Inviting a real user on a real Synapse out of a room hosted here found three things, and none of
them was visible from either suite this repository runs. The symptom was small and the cause was
wire-level: no invite popup ever appeared for `@operator:matrix.example.org`, and opening the room
by its link answered `MatrixError: [500]`.

- **An event of room version 3 or later does not name itself, and an event that does is not valid
  JSON for that room.** The id *is* the reference hash over the event, so `event_id` inside the
  object is a field the format does not have. This server's `/send` path already knew that —
  `transportPDU` deletes the field for the versions that derive their ids — but the invite path read
  the stored row and handed it over, and the stored row carries an `event_id` of this server's own
  making. Synapse parses the event it is handed against the room's version, so every invitation into
  a v11 room came back `400 Invalid event JSON` while the inviting room showed the person as
  invited. Proven by running the operator's own parser over exactly the JSON this server sends: with
  the field, `SynapseError: 400 Invalid event JSON`; with only that field removed, it parses.
- **A fallback that runs after any failure hides the answer.** `/v2/invite` was retried on `/v1/invite`
  for *any* error, and the second answer replaced the first in the log. For a v11 room the two
  endpoints are not two spellings of one question: v1 invites carry no room version, so the peer
  parses the event as the oldest format, and this server dutifully reported `Missing params: ['type',
  'depth']` about a refusal whose cause was a field that was present all along. The older endpoint is
  now tried only when the peer says `M_UNRECOGNIZED`, and a refusal is reported as the peer gave it.
- **A `/v2/send_join` owes an `auth_chain` even when it trims the member list.** A server joining a room
  owns nothing of it, so it cannot look up an auth event: every id in every `auth_events` list of the
  events handed over has to be an event that same answer brought. Synapse dropped all ten events of
  the real join for want of one — the room's `m.room.create` — then failed its own assertion about
  auth chain coverage and answered *its* client with a 500. This server sent no chain at all as soon
  as the member list was trimmed, and never noticed, because a Lattice missing an auth event goes and
  fetches it rather than giving up. The answer now carries `auth_chain` (less what is already in
  `state`, which is the trimming MSC4095 itself describes) and `membership`.

**It was verified the same way it was found.** After the release a probe account hosted here invited
`@operator:matrix.example.org`, and the operator's Synapse answered `PUT /_matrix/federation/v2/invite/…`
with `200` where an hour earlier it had answered 400, then logged `synapse.handlers.sync: User membership
change between getting rooms and current token` for that user and room - the sentence on the other side of
the wire that means a client is about to show an invitation. An invite that this server reports as sent is
not yet an invite that arrived; the peer's answer is the only witness, which is why the refusal it gives
should reach the person who pressed the button (queued in TODO.md).

**Why neither suite saw it.** Both ends of `tests/federation` are this same server, whose receiver
forgives the extra field and goes looking for the missing event; Complement's invite tests run
between Synapse servers and never read these bytes. The class is only caught by asserting what a peer
*receives*, so `tests/federation/wireshape_test.go` puts a recording listener in front of a server and
pins the body of the invite and the coverage of a trimmed send_join. Each of the three was then
reverted one at a time and seen red. A listener like that has one trap of its own: it must write the
body it copies on to the peer, because swallowing it looks exactly like a server that answers nothing,
and the failure then shows up three layers away as an empty JSON object.

## Finding of 2026-12-05 — a decline that arrives twice dies inside Synapse, not here

The first federated invite worked end to end, and the first decline of it worked too, but the client
reported `MatrixError: [500]` on `POST /rooms/…/leave` - two of them, five seconds apart. The room was
already left; what failed was the second and third attempt, and it failed on the other server.

Their source says how (`synapse/handlers/room_member.py`, `update_membership_locked`): a leave for a
room whose host is not local is answered by `remote_reject_invite` - a `make_leave` and a `send_leave`
to the inviter's server - **only while the local membership is still `invite`**. Once the rejection has
landed, the row reads `leave`, the branch no longer matches, and the request falls through to
`_local_membership_update`, which tries to create the event on a graph this side never had: no state,
no forward extremities, `assert "Attempting to create an event with no prev_events"` in
`handlers/message.py`. Their own comment names the family - matrix-org/synapse#7139, a room left with
no forward extremities by old state cleanup - and they work around it only on the branch they keep.

Read it as a measurement rather than an excuse: the rejection this server *did* answer, twice, is
visible in both directions - `GET /v1/make_leave/… 200` (617 bytes of template, whose `prev_events` name
the invite, as a rejection should) and `PUT /v2/send_leave/… 200`, and their database holds the leave
event signed by `matrix.example.org` with `local_current_membership = leave` and no state at all, which
is exactly what a never-joined room looks like. So when a client reports a 500 leaving a room hosted
here, the question to ask first is whether their log already contains `%s rejects invite to %s`: if it
does, the rejection went out and only the repeat died.

## Een EDU zonder device_id legde de hele federatie-queue stil (metingen op de live server, december 2026)

Een uitnodiging voor `@operator:matrix.example.org` kwam aan, een kanaal van Lattice kreeg
berichtjes die hun kant niet haalden, en Element X van de ontvanger noemde het kanaal ineen
onversleuteld waarin `m.room.encryption` stond. De oorzaak was een device-list-update zonder
apparaat en de weigering die daarna volgen werd.

Het vakje in de specificatie dat dit gaat heeft `Required: true` bij `device_id`: een update
`{user_id, device_id, stream_id, ...}` beschrijft apparuat, en de eigenaar van de lijst is de
enige die erover mag praten. Synapse leest die sleutel als eerste — `device_id =
edu_content["device_id"]` in `federa/send.py:311`, in `federation/device_lists.py` — en een
update zonder die sleutel gooit `KeyError: 'device_id'`: een 500 met `M_UNKNOWN`,
"Error handing EDU of type m.device_list_update", en geen enkel antwoord op de transactie.

> **De meeting op de live server.** `journalctl -u lattice` laat één transactie zien die
> 2026-12-04 16:57 voor het eerst stukliep en daarna met teruglopende tijden
> (30 s, 2 min, 8 min, 32 min, 128 min, 512 min, …) 24 uur lang dezelfde drie updates opnieuw
> probeerde: `transaction … to matrix.example.org failed after 8 attempts: … "Error handing EDU of
> type m.device_list_update"`. De drie waren door de handelaar aangevuld tot `edus=4` en
> `items=0`: geen enkel event zat erin. Wat er zovaak ging, is te lezen in de volgende alinea.

En het was niet een rare eendaagse gebeurtenis: dezelfde 500 stond 163 keer in de log met
`device_id` ontbrekend. Die updates werden door de handelaar uitgeschreven voor een **gebruiker
zonder apparaten**: `queueDeviceListSnapshot` riep voor elke snapshot met `devices == 0` één keer
de router aan met een lege `device_id`, "the device list as a whole changed". De specificatie
kent die vorm niet, en een peer die het probeert te lezen crasht erop.

De queue-regel is de helft van het probleem. De specificatie zegt: één transactie per bestemming
mag open zijn; de zender mag opnieuw proberen "until it gets a response". Een 500 op een EDU is
geen antwoord op de *content* — de EDU wordt niet in het antwoord genoemd en de specificatie zegt
dat een EDU niet tot een fout op de transactie mag leiden (ontvanger: gooien over een EDU,
`federation/send.py:392`). Dus: `Retry`, dezelfde transactie, dezelfde EDU's, dezelfde 500, en
de events die erachter stonden werden niet meer verstuurd.

**De fix.** Eén regel aan de bron: `queueDeviceListForPeers` slaat een update zonder
apparaat over en `queueDeviceListSnapshot` doet dat ook (`if deviceID == "" { return }`).
Een lijst van nul apparaten is niets om mee te delen, en een lege lijst is iets anders dan "de
hele lijst is verlopen" — als een peer iets moet weten, staat er een apparaat in de update of
vraagt hij opnieuw (`/user/devices/{userId}`). De anderhalve regel in
`attemptTransaction`: als een peer een transactie **beoordeeld** heeft (`peerRefusedTheBytes` —
geen vervoersfout en geen 501/502/503/504) en er zitten EDU's in, worden alleen de EDU's
gedropped (`DropEphemeral`); de events blijven staan, gaan in de volgende poging op eigen
titel, en de log noemt het aantal.

> **Het meetende verschil.** De peer die weigerde, weigert dezelfde drie updates 24 uur lang
> nadat het probleem opgelost is, want zijn outbox is verouderd; en de events die erachter
> stonden, die hadden de kanaal van de ontvanger gehaald.

Het vakje aan de ontvangende kant blijft zoals het was: een EDU die Lattice niet kan lezen wordt
opgeruimd en gemeld en raakt de events niet — die kant is vergevingsgezind, alleen zenden doen
we geen twee keer.

**Wat er nog niet is.** De peer die 500's omdat zijn database omviel, verliest zijn EDU's ook; dat
is de prijs van de regel. De queue van de peer wordt pas leeggemaakt als *hij* opnieuw
vraagt (`/user/devices/{userId}`), en de updates die toen achterlopen, zijn niet
terug te halen. Een kanaal dat in deze staat vastzat, is gerepareerd door de eerste volgende
device-list-verandering; een nieuwe uitnodiging voor dezelfde gebruiker werkte meteen.

## Een federatie-queue die te lang slaapt, en de probeering die hem te vaak deed kloppen (december 2026)

De fix voor de device-list-update zonder apparaat maakte de weigering weg, maar niet de stilte:
`lattice` startte met `federation: 1071 queued transaction(s) from an earlier run are waiting for
peers` en daarna volgde er minutenlang niets. Een kanaal dat opnieuw geprobeerd werd, kwam nog
steeds niet door.

**Een `next_try` buiten het eigen plafond is geen keuze van deze server.** `OutboxRetryDelay`
verdubbelt van vijf seconden tot tien minuten en trekt er tot een kwart jitter af — en die jitter
was ooit in nanoseconden getrokken en als milliseconden afgetrokken, waarmee de volgende poging ver
in het *verleden* kwam en de backoff nooit ingreep. De rijen die daaruit overbleven, hebben een
`next_try` die de huidige regel niet had gekozen: de log van de live server liet
`retried in 20480000ms` zien (bijna zes uur) en `1280000ms`. De lus die zo’n row zou corrigeren, is
precies de lus die hem nooit bereikt, want een bestemming is niet geschikt tot `next_try` voorbij is.

Daarom `HealBackoffs(now, ceiling)` bij het opstarten, met het plafond van de afzender zelf
(`OutboxRetryCeiling`): alles wat verder dan tien minuten in de toekomst staat, wordt Suitable en
de log zegt hoeveel. `TestAQueueStrandedPastItsOwnCeilingIsDueAgain` legt een `next_try` een jaar
verder terug en laat zien dat de to-device-boodschap daarna aankomt.

**De verleiding daarna was fout, en de live server wees het binnen een minuut.** Het leek onrecht dat
een bericht dat *ná* een mislukking geschreven is, wacht achter de backoff van een transactie waar het
niet in zit. `DueDestinations` kreeg daarom `- OR outbox_items.created_ts > outbound_txns.created`.
Dat is precies de regel die de specificatie verbiedt: „a sender must retry the same id and wait for
the 200 before sending a different one” — zolang er één open transactie per bestemming is, is er geen
tweede, en dus is nieuw werk bij een openstaande transactie per definitie wachtgoed.

Het andere bezwaar is meetbaar en was er meteen: `federation-flush` staat op **één seconde**, en een
bestemming met nieuw werk was daardoor bij elke flush Suitable. `podman logs` liet binnen een minuut
hetzelfde `transaction l-1795942280501000000--AViqbkiANR6 (0 PDU(s), 2 EDU(s))` naar
`peer-b.example.org` zien — om de seconde, met telkens een verse backoff van ~500 s die door dezelfde
rij ongedaan werd gemaakt. Dode servers kregen zo een bestorming in plaats van een backoff, en namen
met `outboxDestinationsPerFlush` elke plek in de pass af aan servers die alive zijn — precies het
geval waar de comment bij `OutboxRetryDelay` al voor waarschuwt.

De regel is dus terug, en `TestABackingOffSenderDoesNotKnockAgain` houdt hem: na één mislukte poging
worden er drie flushes gedaan terwijl de peer weer bereikbaar is en er nieuw werk staat, en de peer
mag in dat venster **geen** `/send` zien; daarna moeten beide events alsnog aankomen, oudere eerst.
Wat er wél aan de hand is met een kanaal dat achterloopt, staat in de paragraaf hierboven: de EDU die
de transactie vergiftigde, is daar weggehaald, en een geweigerde transactie betaalt zijn ephemeral
deel in plaats van zijn events.

## Metingen aan één federale join (LatteTest, lab.example.org ↔ matrix.example.org, 5 december)

„Het werkt, maar het is geen soepele rit”: een uitnodiging die niets toont, een link die op
*Joining* blijft hangen, en een mobiel die een notificatie stuurt uit een kanaal dat de desktop nog
niet kent. De log van de partnerserver (`podman logs synapse`) geeft voor elk van die vier gevoelens
 een apart antwoord, en maar één daarvan is van ons.

| tijd | wat er stond | wat het betekende |
| --- | --- | --- |
| 09:25:05 | `PUT /v1/invite/!OaAibg… 400 — Missing params: [type, depth]` (Lattice/0.2.33) | de uitnodiging van vóór de fix: de v1-uitwijping verstuurde een onvolledig object |
| 11:21:31 en 11:21:33 | `handling received PDU … membership=invite`, twee events (`$TXQL…`, `$7ix6…`) | beide uitnodigingen kwamen binnen — de eerste was de oude, die pas uit de wachtrij mocht toen die friemde |
| 12:01:02 | `POST /join/!OaAibg… 404 — Can't join remote room because no servers that are in the room have been provided` | de link uit het adresboek bevatte geen `via`; de partner had het kanaal nooit gekend en wist dus niet waar het heen moest |
| 12:01:10 | `POST /rooms/!OaAibg…/forget 200` | de cliënt dumpte het kanaal uit zijn lijst |
| 12:02:16 | `POST /join/!OaAibg…?via=lab.example.org 200 in 0.557 s` (make_join 0.01 s, send_join 0.08 s, 18 699 B, 24 events) | met één `via` is er niets aan de hand: state-resync klaar om 12:02:17.676 |
| 12:04–12:05 | `m.call.member` van `@operator` geaccepteerd, onze `m.call.member` voor `@operator` **handled** | het MatrixRTC-vlak reist al over federatie |

De vier gevoelens, uit die rijen:

- **„uitnodiging verscheen niet”** — niet-onze: de uitnodigingen liggen binnen (11:21) en ons
  `/v2/invite`-lichaam draagt `invite_room_state` mee in de volledige MSC4311-vorm, dus de ontvanger
  heeft naam en avatar van het kanaal in huis. Wat wél van ons is: **wie uitnodigt, hoort nooit dat een
  peer weigert**. De 400 van 09:25 stond alleen in onze log, niet in het antwoord op `POST
  /rooms/{id}/invite`. Dat is de gladheid bij naam, en staat in wachtrij A.
- **„Joining hangt”** — de 404 hierboven. Een kale `!room:lab.example.org`-link is voor een
  server die het kanaal niet kent onrouteerbaar; de specificatie lost dat met `via` op, en Synapse
  weigert expliciet het server-naam-deel van een room-id als route te gebruiken. Een link uit een
  Lattice-kanaal moet dus `?via=lab.example.org` dragen (of de gebruiker aanvaardt de
  uitnodiging). De join zelf kost 0,557 s.
- **„mobiel kreeg een notificatie, desktop niets”** — duwtje en sync lopen bij de partnerserver
  verschillende kanten op; niets aan onze zijde gemeten.
- **„onversleuteld en versturen faalde”** — dat was de geblokkeerde wachtrij van de vorige
  paragrafen; sindsdien antwoorden `/user/devices/@operator:lattice…` (2 631 B) en `/hierarchy` (236 B)
  allebei 200 in 0,01 s, dus de partner kan apparaatsleutels van onze gebruikers ophalen.

**Wat de log nog meer zei, en wat het plan verandert.** Element X vroeg om
`?org.matrix.msc4140.delay=3600000` op zijn `m.call.member`: de cliënt leeft via MSC4140. Lattice
heeft dat nog niet (RTC-plan L6 stond als „optioneel, niet gebouwd”). En dezelfde host stuurt elke
~50 s `POST /_matrix/client/unstable/org.matrix.msc4140/delayed_events/syd_…/restart` met **401**
naar de partner — dat is `synapse-livekit`, wiens token verlopen is, precies de dienst die Lattice
vervangt. Consequentie: **bellen vanaf een Lattice-account met Element X heeft MSC4140 nodig**; L6
is daarmee geen sierwerk meer maar de volgende stap.


## Findings of 2026-12-05, laat op de dag — MSC4140: een belofte die de server bewaart

Gebouwd omdat de meting het eiste: Element X plant zijn `m.call.member` met een uur vertraging, en
`synapse-livekit` verliest diezelfde belofte elke ~50 s met 401. De vorm is geleend van de live
Synapse 1.165-bron, niet van de MSC-tekst — de clients in dit veld schrijven tegen die vorm.

**De vorm, en waarom elk detail er zit.**

| Vraag | Wat Lattice doet | Waarom |
|---|---|---|
| waar wordt gepland | `PUT /_matrix/client/unstable/org.matrix.msc4140/rooms/{roomId}/delayed_event/{eventType}/{txnId}`, én `org.matrix.msc4140.delay` op `/send` en `/state` | beide vormen zijn in gebruik; de tweede is wat Element X werkelijk stuurt |
| wat is het antwoord | `{"delay_id": "syd_xxx"}`, nooit een `event_id` | er is nog geen event; een client die een id krijgt zoekt een bericht dat niet geschreven is |
| hoe heet het wachten | `delay_ms` en `delayed_since_ts`, naast `delay` en `running_since` | de jongere namen noemt de specificatie, de oudere lezen clients nog — alleen de nieuwe sturen is een stilzwijgende „geen timer” |
| te lang wachten | `400` met de eigen code `ORG.MATRIX.MSC4140_DELAY_TOO_LARGE`, plafond 24 uur | de client kan zich herstellen door minder te vragen; een generieke `M_INVALID_PARAM` geeft hem niets te kiezen |
| stickiness | `sticky_duration_ms` in het body van de dedicated route (beide namen geaccepteerd) | MSC4354 zet hem daar als body-eigenschap, niet als query |

**Vier dingen die niet in de specificatie staan maar wél op de server uitkomen.**

- **Hetzelfde transaction id is dezelfde belofte.** Een PUT die zijn antwoord verloor wordt opnieuw
  gedaan; zonder de `ByTxn`-opzoeking staan er dan twee events in de wachtrij waarvan de client maar
  één handvat heeft — en het andere kan niemand meer annuleren.
- **Een handvat hoort bij het apparaat dat het kreeg.** Elk lees-, annuleer- en restart-verzoek
  filtert op `user_id AND device_id`. De prijs daarvan is klein en eerlijk: een apparaat dat zijn
  database kwijt is, kan een gepland event vanaf een tweede sessie niet redden. Op Synapse geldt
  hetzelfde.
- **`sending` is een toestand die een proces kan overleven.** `Take` markeert een rij voordat hij
  bezorgd; sterft de server daartussen, dan blijft die rij voor eeuwig `sending` en neemt `Take`
  (die alleen `pending` ziet) hem nooit meer. `RequeueSending()` vraagt daarom één keer bij het
  opstarten — op dat moment kan er van onszelf niets onderweg zijn.
- **Een weigering die een tweede poging hetzelfde beantwoordt, wordt één keer gezegd en bewaard.**
  `permanentSendProblem` (M_FORBIDDEN, M_NOT_FOUND, M_INVALID_PARAM) maakt de rij `failed` met de
  reden erin, leesbaar via `GET …/delayed_events/{id}`. Alles wat een seconde later anders kan zijn,
  probeert vijf keer, een minuut uit elkaar. De stilte die ervoor stond, is precies wat bij de
  uitnodigingen zo glad voelde.

**De regel die alles bij elkaar houdt:** een gepland event is een event van deze afzender. Bezorging
gaat door `SendRoomEvent`/`SetRoomState`, dus de kamerrules beslissen twee keer — bij het plannen
(„bewaar niet wat niet verstuurd kan worden”) en bij het versturen (de ruimte kan van gedachten
veranderd zijn). Een feature die daar een eigen bezorgingsroute van maakt, bouwt stille bevoegde
events.

**Bewijs van de tests** (`tests/compat/delayed_test.go`, vijf stuks): rood gezien tegen een flush die
niets verstuurt („the flush sent 0 event(s), want 1”) én tegen een `/send` die de delay-parameter
negeert („a delayed send answered with an event_id” plus „wrote the event now”). De test die zegt dat
een tot mislukken gedoofd event `status=failed` wordt, werd zelf rood door een mutation die niets
doet — die vraag meet dus iets.

**Live bewezen, niet alleen in een test** (v0.2.38, 2026-12-05, met het probe-account tegen
lab.example.org): plannen geeft `syd_…` en geen `event_id`; `restart` houdt een event over zijn
eerste valtijd; `send` zet het in de timeline en maakt het handvat 404; en een event dat op 2 500 ms
gepland werd **kwam vanzelf binnen** zeven seconden later, zonder dat iemand er iets aan deed — dat is
de loop, en dat is het enige onderdeel dat in een compat-test altijd met de hand aangeroepen wordt.
Een 401 `M_MISSING_TOKEN` op een route zonder token is overigens het bewijs dat die route bestaat:
een onbekend pad antwoordt 404 `M_UNRECOGNIZED`.

**Wat nog niet op `/state` gelezen wordt:** Synapse pakt `sticky_duration_ms` daar ook op
(`synapse/rest/client/room.py`, `if self._msc4354_enabled`); Lattice leest hem alleen op `/send`.
Element zet zijn bel-state op `/state`, dus wat er nu verdwijnt is de claim van de client, niet het
event. Bewust niet met MSC4140 meegebouwd — het is een andere MSC, en wat een Lattice-account daarmee
doet moet gemeten worden vóór de eerste echte bel, niet aangenomen.

## Findings of 2026-12-05, 's avonds — één bel, twee LiveKit-kamers

De veldtest van de operator: bellen „werkt opzich”, maar Element zegt dat de verbinding **lost** is
terwijl Element X overgaat en opneemt, en media komt nooit. Gemeten in de log van de SFU zelf
(`podman logs livekit`), in de database van Lattice (`podman cp lattice:/data/lattice.db`) en in de
state van matrix.example.org. Wat er stond:

```
14:04:06.142  participant active  room=e8TV9ON+… participant=Aa35tDz… connectionType=udp connectTime=237 ms
14:04:11.175  mediaTrack published room=e8TV9ON+… kind=audio            ← media werkte
14:04:17.282  API RoomService.ListParticipants   apiKey=APIredacted00001   ← Lattice' eigen sleutel
14:04:17.290  removing participant … reason=SERVICE_REQUEST_REMOVE_PARTICIPANT
14:04:17.293  API RoomService.RemoveParticipant  apiKey=APIredacted00001
14:04:26.599  API RoomService.CreateRoom room=0QotORou… apiKey=APIother00000001  ← de andere dienst
```

en in ons eigen log:

```
14:04:17 livekit: removed Aa35tDz… from e8TV9ON+…: the room holds no m.rtc.slot event for this slot
14:04:17 livekit: reconcile removed 1 participant(s) whose Matrix membership had ended
```

**De oorzaak is één letterteken.** `live_kit_rooms` stond voor dat kanaal op slot
`m.call#ROOM`; de state van hetzelfde kanaal houdt `m.rtc.slot` met state key `m.call#room`. MSC4196
legt de letterlijke slot-id van de bel-applicatie vast als `room`, dus `m.call#room`; de Element-clients
in dit veld sturen nog het literal van vóór die beslissing, `m.call#ROOM` (matrix-js-sdk's
`CallScope.ROOM` — element-hq/synapse#20580 merkt dezelfde overgang op). Omdat de LiveKit-ruimtenaam
een hash is over `(room_id, slot_id)`, leverde dat twee LiveKit-kamers op voor één gesprek:

| | | |
|---|---|---|
| `sha256([room, "m.call#ROOM"])` | `e8TV9ON+…` | waar Element Web in zat, door **ons** aangemaakt |
| `sha256([room, "m.call#room"])` | `0QotORou…` | waar de andere dienst Element X naartoe stuurde |

Daarom: X belt en neemt op, Web zegt „connection lost”, en media komt nooit — de twee zitten niet in
elkaars Room. De removal was ons eigen werk: de reconcile-past vroeg de kamer van de verkeerde
spelling, vond daar geen `m.rtc.slot`-event voor, en gooide de beller eruit.

**Element's eigen dienst doet precies dit al.** `lk-jwt-service` v0.10.0: *„the service now maps
`m.call#ROOM` slot IDs to `m.call#room`. This means clients will end up in the same LiveKit room
regardless of which spelling they used.”* Lattice doet dat nu ook, en met dezelfde reden:
`CanonicalRTCSlotID` vouwt alleen het literal van `m.call` samen (het deel na de `#`), nooit het
applicatietype — dat is iemands anders namespace.

**Twee dingen die erbij kwamen en die ook fout waren.**

- **Een token voor een slot dat de kamer nooit opende** maakte wél een LiveKit-kamer aan. Dat is een
  schaduwruimte: de cliënt krijgt een sleutel, en onze eigen webhook takes hem seconden later weer
  af. `issueLiveKitToken` vraagt nu eerst `rtcSlotOpen` en weigert met de reden erin; de SFU krijgt
  geen `CreateRoom` meer voor iets dat de kamer niet heeft geopend.
- **Een rij die onder de oude spelling is geschreven** blijft een naam dragen waarop geen enkele slot
  van die kamer antwoordt. `RepairLiveKitSlotNames` loopt bij het opstarten van de reconcile-loop
  langs de rijen: naam blijft gelijk → schrijf de slot-id herboren; naam verandert → rij vergeten
  (de SFU sluit een lege kamer zelf, de rij was alleen nog maar een reden om mensen te schoppen).

**Een val die een test groen maakte zonder iets te testen:** `#` in een URL is een fragment.
`PUT /state/m.rtc.slot/m.call#room` komt aan als state key `m.call` — de server zegt dan 200 voor
een *andere* state key dan de test dacht te schrijven. In clients en tests moet het `%23` zijn; het
antwoord van diezelfde vraag noemde de sleutel die er werkelijk aankwam, en dat is hoe dit werd
gevonden.

**Wat hier níét door opgelost is, en wat er dan gebeurt.** Beide clients in dit veld schrijven hun
lidmaatschap als `org.matrix.msc3401.call.member` (state key `_<mxid>_<device_id>_m.call`, content
met `membershipID`, `scope: "m.room"`, `expires: 14400000`) en niet als MSC4143's `m.rtc.member`;
matrix.example.org houdt 35 van die events en geen enkel `m.rtc.member`. De identiteit die de SFU zag
berekent Lattice wél volgens MSC4195 — gemeten: `Aa35tDz…` is
`base64(sha256(CanonicalJSON["@operator:lab.example.org", "@operator:lab.example.org:pj8QOet5T1"]))`,
dus (afzender, `membershipID` uit het legacy-event). Lattice' eigen lidmaatschapspoort vraagt echter
een **sticky `m.rtc.member`**, en die schrijven deze clients niet: de volgende muur na de slotnaam is
dus „no live m.rtc.member event in this slot names that participant”. Zie RTC-PLAN L8; dat is een
keuze (legacy-lidmaatschap erbij eren, of nieuwere clients eisen), geen slordigheid.

**Wanneer een kopie van de database te oud is om waar te zijn** (tweede keer deze dag dat dit
speelt): `podman cp lattice:/data/lattice.db` kopieert het hoofd-bestand maar niet `lattice.db-wal`.
Een SQLite in WAL-modus schrijft nieuwe commits in die `-wal`, dus de kopie toont rijen alsof ze
onverdeeld zijn terwijl de server ze allang vergeten is. De waarheid: copieer beide bestanden en open
de kopie — of, voor een Synapse, gebruik de online-backup-API. Wat deze dag twice aantoonde: een
„row is not deleted” uit een `-wal`-loze kopie is geen bevinding, maar een kopie.

**Nog een verschil dat hierbij hoort:** `/_matrix/client/versions` van Lattice eindigt op `v1.11`,
dat van Synapse op `v1.17`. Beide adverteren `org.matrix.msc4143.stable`; alleen Synapse zet er ook
`org.matrix.msc4143: false` naast (de unstable-vlag expliciet dicht, zodat een client niet op de
unstable vorm valt). Een client die op spec-versie-poort in plaats van op vlaggen, ziet bij ons een
server van vóór de MatrixRTC-wereld.

## Findings of 2026-12-05, laatst — „niet stabiel” was onze eigen reconcile-past, één keer per minuut

De vraag was bij wie het lag: Lattice, Element X of de web-cliënt. Het antwoord staat in ons eigen
log, en het is Lattice:

```
14:30:32 livekit: removed Aa35tDz… from 0QotORou…: no live m.rtc.member event in this slot names that participant
14:31:32 livekit: removed @operator:lab.example.org:pj8QOet5T1 from 0QotORou…: no live m.rtc.member …
14:31:32 livekit: removed @operator:matrix.example.org:DMLUGAXTSQ from 0QotORou…: no live m.rtc.member …
14:31:32 livekit: reconcile removed 3 participant(s) whose Matrix membership had ended
```

Drie deelnemers, elke minuut, in de **juiste** LiveKit-kamer (`0QotORou…` — de slotnaam-fix van
v0.2.39 werkte). De bel van deze clients leeft van `org.matrix.msc3401.call.member`; de poort van
Lattice zocht alleen MSC4143' sticky `m.rtc.member`; dus verklaarde elke reconcile-past het hele
gesprek voor been. Wat de gebruiker davon ziet, is precies wat er gemeld werd: reconnecting, connection
lost, en een call die op media blijft wachten.

**De les die hier blijft: een poort die een dialect niet kent, is geen strengheid maar een
ontkenning.** MSC4195 geeft de homeserver de taak „gooit er iemand uit die niet mag"], en die taak is
niet te doen door één evenement-type te lezen en de rest als afwezig te boekstaven. De cliënten in dit
veld schrijven hun lidmaatschap als state event `org.matrix.msc3401.call.member` op key
`_<mxid>_<device_id>_m.call` met `membershipID`, `device_id`, `expires` (4 uur), `scope` en
`foci_preferred` — en de peers van deze host houden er 35, van geen enkel `m.rtc.member`.

**Wat de poort nu doet** (`internal/service/livekitwebhook.go`):
- Sticky `m.rtc.member` blijft de eerste en voornaamste aanspraak — MSC4143 eerst, altijd.
- Vindt die niemand, dan wordt de legacy-event gelezen: zelfde afzender-eisen (kamer-lidmaatschap
  `join`), expliciete `leave` is uit, en `expires` wordt gehonoreerd vanaf `origin_server_ts` — het
  legacy-verloop is de enige manier waarop een browser die nooit zijn leave stuurde zijn seat teruggeeft.
- De identiteit wordt **op beide manieren** herkend: `base64(sha256(canonical [sender, memberID]))`
  zoals MSC4195 en Lattice hem afleiden, én `membershipID` in het platte text, zoals de staande
  dienst hem uitgeeft. Een kamer waarin beide diensten tokens gaven, bevat beide soorten deelnemers;
  geen van beide is een vreemde, want de aanspraak komt uit dezelfde state.

**Wat het SFU-boekhoude bevestigt.** De sluitredenen van sfu.example.org tussen 14:25 en de
deploy: 16× `SERVICE_REQUEST_REMOVE_PARTICIPANT` (wij, via de API), 5× `IDLE_TIMEOUT`, 4×
`CLIENT_REQUEST_LEAVE` (opgehangen), en `connectionType` doorweg `udp` — dus geen ICE- of TURN-verhaal
en geen netwerkraad nodig: alle ongewone afsluitingen waren onze eigen API-aanroep. Sinds de deploy
staat die teller op 0.

**Wat dit niét soepeler maakt:** verbannen en vertrokken gebruikers gaan er nog steeds uit — een test
per dialect — en een claim die zijn eigen levenstijd voorbij is, ook. Wat wegvalt is het
onthoofden van een gesprek dat de kamer wél toestaat.

**Waar de clients wél aan schuldig zijn, en wat er dan nog open blijft:** de twee services geven
identiteiten op twee wijzen uit voor één LiveKit-kamer, en `m.rtc.member` wordt door geen van beide
geschreven. Zolang dat zo is, leunt een Lattice-bel op de legacy-vorm; de sprong naar
`m.rtc.member` is iets voor de clients (matrix-js-sdk en rust-sdk), en de poort is er al klaar voor.

## Findings of 2026-12-05, laatst — een kamer die elders leeft, moet *gevraagd* worden

`GET /_matrix/federation/v1/backfill/{roomId}` stond in deze repository als eindpunt genoteerd en was
getest, en toch was „omhoog scrollen in een gefedereerde kamer" leeg. De les is dat een **beantwoord**
eindpunt geen bewijs is dat je het ook **vraagt**: `/send_join` geeft de *state* van een kamer mee (leden,
regels, naam) en niet haar *verleden*, en niets in deze server vroeg een peer ooit om ouder nieuws.

Drie dingen die bij het bouwen zijn gemeten en hier blijven:

- **`TopoPos` zet een aangereikt verleden netjes ónder ons eigen nieuws.** De positie is „één hoger dan
  de hoogste positie die we onder haar ouders houden", en anders de *beweerde* depth. Een backfill van
  events met depth 6..9 krijgt dus posities onder onze eigen events (die geteld zijn, in de honderden),
  en een client die terugblaadt ziet zijn eigen join bovenop de geschiedenis — zoals het hoort. Dit is
  precies de reden dat de volgorde op de teller leunt en niet op aankomsttijd: een peer reikt een
  verleden *achterstevoren* aan.
- **een backfill mag geen *outlier* worden.** `hiddenFromTimeline` filtert `not_in_timeline` uit elke
  timeline-lezing; een backfill die als outlier wordt weggezet, is voor de client verdwenen. Synapse
  zet ze wél als outliers weg, en heeft andere leespaden. Kies hier voor „gewone events", want dit zijn
  geschiedenis van de kamer voor degene die pas nu lid is.
- **bladeren (`forward_extremities`) pensioneren werkt in één richting.** Een rij wordt verwijderd door
  de schrijfpoging die haar aanhaalt. Een backfill schrijft het *aangehaalde* event ná de aanhaler (ons
  join-event bestond al), dus blijft er één blad per tak over — en het volgende lokale bericht citeert
  ze allemaal, wat elke partner in een vork placements gedwongen. Na een gelukte vulling dus de
  per-kamer-reparatie (`RepairRoomGraphLeaves`) draaien. Herhaal dit bij elke nieuwe weg die events
  *onder* bestaande events schrijft.

**Negatieven onthouden, maar kort.** Een peer die niets ouders noemt, wordt een uur geloofd (per
peer·kamer, in het geheugen). Duurzaam opslaan zou betekenen dat het negatieve bericht ongeldig wordt
zodra de kamer op die peer groeit — precies het feit dat deze server niet kan zien. Een vergeten entry
kost één verzoek; een vergeten *positief* bericht kost niets.

## 2026-12-05 — a served `/backfill` read `since`, and every peer asks with `v`

`handleFederationBackfill` passed `r.URL.Query().Get("since")` as the starting point. The Server-Serve
API names that parameter **`v`**; `since` appears nowhere in the specification. An empty starting point
is legal and means "start at this room's forward extremities", so the route never failed: it answered
**every** question about a room's past with the newest hundred events of that room, the point the asker
named among them. A peer paging deeper got the same window twice and concluded it had reached the
beginning; a late joiner asking for events older than its own join was handed its join.

The in-repo test agreed with the bug because it asked with `since` too (`tests/federation/history_test.go`
asked `?limit=50&since=`), and its assertion — the named event is not in the answer — was satisfied
anyway, because the named event happened to be one of the leaves the fallback walk starts from. It now
asks with `v` and names an *interior* event, so the fallback answer (which carries the named event and
newer ones) reads red. Found only because Complement's `TestMessagesOverFederation` walks a room of
three hundred events and stops at one hundred: no in-repo test had ever needed two pages from a server
that was not itself.

Two rules this leaves behind. **A parameter's name is part of the contract**: an unknown name must not
be readable as "absent" when absent has a different meaning — a route that silently degrades to a legal
default answers with confident nonsense. And **two Lattice servers agree with each other's mistakes**:
`tests/federation` proves the transport and the DAG, and cannot prove that a foreign server gets what
it asked for, which is the sentence this file already carries and this week confirms again.

## 2026-12-06 — comparing events by `event_id` matches nothing in rooms 11 and 12

The partial-state answer of `/v2/send_join` trims the member list and is allowed (MSC4095) to drop from
`auth_chain` the events `state` already carries. That dedupe read `event["event_id"]` on both sides.
Room versions 11 and later **carry no `event_id` inside the event** — the id is the reference hash over
the bytes — so the map of "already included" stayed empty, the comparison matched nothing, and the
answer shipped its whole auth chain beside a state that held it: 8 events twice in the smallest room
that can be built, in the room versions where chains are longest and the answer's bytes cost the most.

`transportEventID` now names an event the way the receiving server does — the field when the version
writes one, the computed hash when it does not — and the trim is pinned by
`TestSendJoinHandsOverEveryAuthEventItCites` (red: 8 repeated; green: 0), which keeps its existing
coverage assertion so the trim cannot be "fixed" by dropping what the peer still needs.

The rule behind it is older than today and bites again: **this repository already knows that a PDU of a
derived-id room carries no id** (`wireshape_test.go` asserts the bytes a peer receives; backfilled events
get their id computed before they are judged). What was missing is that the same care is needed when two
PDUs are compared to each other, not only when one is looked up. A comparison by an optional field is a
comparison that silently never matches: no error, no log, and an answer that looks complete. Where an id
is needed, derive it.

## 2026-12-06 — an answer's state and its auth chain have to describe the same moment

`TestSendJoinPartialStateResponse` stayed red after the id fix, with exactly one unexpected item left:
`m.room.member|@charlie`, found by the assertion that expects **nothing** beside `state`. The state was
right. The `auth_chain` was walked from `StateRepo.Events(roomID)` — this server's state **after** the
join was stored, because the room has to carry the join before the answer can be built — so the chain
handed the peer its own membership event back, and in a partial-state answer a membership beside `state`
is precisely the promise broken.

Synapse computes the chain from the state *before* the join: the same moment its `state` section
describes. `authChainForAnswer` now takes the events the answer hands over, and both the v1 and the v2
answer return the state before the join. The room-wide walk went away rather than sitting beside its
successor with a rule that is wrong here.

Worth naming as a shape: **a read of "the current state" is a read of a moment that has already moved
under the request.** Two halves of one answer were built from two moments, three statements apart, and
neither half is wrong on its own. Where an endpoint promises a snapshot, take it once and pass it along —
which is what `stateBefore` was already there for, used by one half of the answer and not the other.


## 2026-12-06 — a client discovers a call in three places, and answering two of them is a refusal

`lab.example.org` hosted a room, held a LiveKit SFU behind three flags, minted tokens for it
all day — and told the operator, when *they* tried to place the call: *"Call is not supported. The
server is not configured to work with Element Call and no other call participant provides a usable
transport"* (`MISSING_MATRIX_RTC_TRANSPORT`). A call placed from the other client worked. The
difference was not the media path, the room, or the token: it was **where that client looks for the
SFU**, and our answer not being there.

Read from the clients' own source, the discovery surface is three places, not one:

1. `GET /_matrix/client/versions` — matrix-js-sdk gates its transport fetch on
   `doesServerSupportUnstableFeature("org.matrix.msc4143.stable")`; an older build asks
   `org.matrix.msc4143` and takes `/unstable/org.matrix.msc4143/rtc/transports` reading
   `rtc_transports` instead. **The flag decides whether the client asks at all.**
2. `GET /_matrix/client/v1/rtc/transports` → `{"transports":[…]}` — element-call's
   `TransportAutoDiscovery.discoverPreferredTransport()` tries this first, matches on the
   transport's `type`, and only then falls back to what its host gives it.
3. `GET /.well-known/matrix/client` → `org.matrix.msc4143.rtc_foci` — Element Web's
   `CallStore.getConfiguredRTCTransports()` uses this when the `/rtc/transports` cache is empty
   (or when well-known lookups are the only thing enabled). **We published `m.homeserver` and
   nothing else**, so step 3 returned nothing, and the error the user reads is that step's verdict.

The client dialects, read out of our own room state rather than assumed:

```
Element X     foci_preferred: [{type: "livekit", url: "wss://sfu.example.org"}]
Element Web   foci_preferred: [{type: "livekit", livekit_alias: "!OaAibg6z…", 
                                                 livekit_service_url: "https://jwt.example.org"}]
```

So the newer client *carries a transport other clients can use*, which is why the call it started
worked, and the older one publishes the shape its own deployment's well-known taught it. That also
settles what a Lattice-hosted room must publish: MSC4143's form, `{type: "m.livekit", url,
server_name}` — with `livekit_service_url` deliberately left out, because that field is a pointer to
a standalone JWT service and Lattice is the token issuer. Publishing it would convert "no transport"
into "404 at a service nobody deployed", which is a worse report to read.

The shape of the mistake is worth keeping: **we had recorded the well-known key as legacy** — in
`deploy/livekit/README.md`, in the sentence "no `org.matrix.msc4143.rtc_foci` in `.well-known`" — and
it was not legacy, it was the specification's discovery document, one of three ways to be found.
Refusing *dialects* is a decision; refusing *the specification's second door* because the first one
works is how a deployment ends up unable to be called into. The strike, and the reason for it, now
sits in that file instead of silently disappearing.


## 2026-12-06 — a correct answer with the wrong *name* is a refusal a client cannot read past

The first fix (publish `org.matrix.msc4143.rtc_foci`) was right and not enough: Element Web still
answered *"the server is not configured to work with Element Call"* in a Lattice-hosted room, while
Smaltino called in that same room on that same release, and while `/_matrix/client/v1/rtc/transports`
answered **200** with a body that was correct in every field.

The client's own source is the instrument here. element-call's LiveKit backend today asks for
`transportTypes: ["m.livekit", "livekit"]`; `discoverLocalTransport()` takes the first entry whose
`type` is in that list, and when none matches and no fallback was configured it throws
`MatrixRTCTransportMissingError` — the sentence the operator read. A build from before MSC4195's
rename asks for `["livekit"]` alone. Our answer listed `m.livekit`, the specification's spelling, and
a client that cannot see its own word for a thing concludes the thing is absent.

**The rule: when a name is in the middle of being renamed, name the thing twice.** Not a second
dialect, not a second set of rules — one SFU, one URL, two `type` values on two entries generated by
one function (`Service.RTCFoci`, feeding both `/rtc/transports` and the well-known), newest spelling
first because a client takes the first entry of its preferred type. Plus path twins where the older
clients knock: `unstable/org.matrix.msc4143/rtc/transports` answering `rtc_transports` beside
`transports`, and `unstable/{org.matrix.msc4195,io.element.msc4195}/rtc/livekit/get_token`. Twins of
one handler, which is what makes them deletable — ledger row L7 with the exit spelled out.

What the concession deliberately does **not** buy: `livekit_service_url`, and therefore `/sfu/get`. A
client that requires that field requires a standalone JWT service, and pointing it at one would move
the failure from "no transport" to "404 at a service nobody deployed". Stated as a refusal in
[LEGACY.md](LEGACY.md), where the operator can quote it.

A companion measurement, because it looked like a cause and was not: Element Web also POSTs
`unstable/io.element.msc4195/rtc/livekit/delegate_delayed_leave`, 404 here — and 404 on the operator's
own Synapse, where that same Web build makes calls. **A 404 is only a cause when a client that
survives without it is absent from the comparison.** Synapse's answer set (measured live:
`/v1/rtc/transports` 401 = registered; every MSC4195 path 404; `/versions` advertising
`org.matrix.msc4143.stable: true` with `org.matrix.msc4143: false`) is the cheapest oracle available
for "what does a working deployment actually answer", and it is one `curl` away.


## 2026-12-06 — a grant MSC4195 forgot, and the direction of a call it broke

Element X showed *"waiting for media"* for one peer's video while that peer saw X's video without
trouble; two Element Web clients in the same room called each other fine. Media routing, tokens and
removals were all cleared — the cause was one JSON field our token never wrote.

**Cleared, by measurement rather than by argument:**

* *Tokens admit both directions.* Every join token Lattice signs carries `canPublish: true,
  canSubscribe: true` — in the code and pinned by `TestLiveKitTokenGrants`.
* **The keys cross the federation boundary.** The `to_devices` table around the call's timestamps
  holds `m.room.encrypted` messages in **both** directions, including `@operator:matrix.example.org`
  → `@operator:lab.example.org` for the device that was missing video. Inbound `m.direct_to_device`
  is applied, queued per device, and served by both sync flavours (v2's `to_device`, sliding sync's
  `to_device` extension with MSC4538's naming).
* *The SFU saw the tracks.* `mediaTrack published … kind: video, mimeType: video/VP8, 720x1280,
  isReceiverAdded: true` — and, the tell, **`"encryption": "GCM"`** on every published track: call
  E2EE was on. Both sides left with `CLIENT_REQUEST_LEAVE`, no removals.

**The grant.** MSC4195's list of `video` claims prescribes `roomJoin`, `canPublish`, `canSubscribe`,
`canUpdateOwnMetadata: false`, `hidden: false` — and says nothing about `canPublishData`. Lattice
wrote exactly the prescribed set, so the field was absent, and LiveKit reads an absent
`canPublishData` as **false**. LiveKit's E2EE for calls runs its frame-key handshake over a reliable
data channel: a participant that may not publish data **receives the encrypted packets and cannot
conduct the handshake that would let it decrypt them**. That is "waiting for media", and it explains a
*direction* rather than a whole call — which is exactly the shape the operator reported.

**The rule: an absent field is a value.** Following a specification's example payload literally is not
the same as following its intent, and when the reader of the token is a third party's software, that
software's zero values are part of the contract. `canPublishData: true` is now in every client join
token — never in the API token Lattice signs for the SFU itself, which publishes nothing — pinned by
the same `TestLiveKitTokenGrants`, with the direction of the failure written next to it.

Still open in that call, and not ours: the SFU logged `dependencyDescriptorExtID mismatch
{current: 6, negotiated: 12}` on a downtrack. LiveKit rewrites that extension itself; if a client
still shows no video after this grant, that line is the next thread and it belongs to LiveKit.

## An MXC id is a name, not a location — so media can be imported, not re-uploaded (2026-12-06)

`mxc://<server>/<media id>` names content on a server. When a homeserver takes over a domain it also
takes the right to answer for that name, so Synapse's local objects can be written into Lattice's media
store **under the same media id** and every URI in already-imported events, room avatars and account data
resolves. The plan's old line "media: re-uploading changes MXC ids, which means rewriting events" was
true of re-uploading only; it cost weeks of leaving avatars behind.

Measured while deciding this, on the source: `local_media_repository` holds 3 371 rows claiming
**1 190 MB** while the disk holds **383 MB** of `local_content` — Synapse keeps rows for objects that
left long ago. A migration therefore walks the **files** and joins the rows, and reports the rows without
files as orphans; walking the rows would write hundreds of empty objects. And the distinct local ids the
imported state references number **8, totalling 1.4 MB**: the visible half of "the media is missing" is
nearly free, so a default that takes avatars and caps the rest is worth more than an all-or-nothing flag.
Remote caches (2.4 GB + 1.6 GB of thumbnails) stay behind — another server's content is not this server's
to serve, and clients fetch it from its origin.

## A flip that changes nothing must not look like a flip that worked (2026-12-06)

Measured while switching matrix.example.org, in the order they were hit.

1. **A sed pattern is a pattern.** `sed -i "s#$LITERAL#…#"` with `LITERAL='reverse_proxy /_matrix/* 127.0.0.1:8008'`
   matched nothing: `*` after `/` is a quantifier, so the pattern demanded a space where the file has `*`.
   It exited **0**, `grep -F` had "confirmed" the line (a literal substring match), the flip printed
   success, and every client got 502 while Caddy's own log said `dial tcp 127.0.0.1:8008: connection
   refused`. Reproduced on a copy in one command. *Rule:* escape what you mean (`/_matrix/\*`) or match
   narrowly, and **assert the wanted text afterwards** - a pre-check with `grep -F` proves the file was
   findable, not that the write happened.

2. **`caddy reload` on this box does not apply the file.** The admin API answered, `validate` passed, the
   adapter logged `adapted config to JSON`, and the *running* config kept the old upstream until
   `podman restart caddy`. *Rule:* on host.example.org apply Caddy changes with `podman restart -t 3 caddy`
   (`-t 3` because this container ignores SIGTERM for its full ten-second grace period before podman
   resorts to SIGKILL); the reload is attempted only because it is free.

3. **Caddy takes one path per `reverse_proxy`.** `reverse_proxy /_matrix/* /.well-known/matrix/* upstream`
   is parsed as one matcher plus **two upstreams**, and requests logged
   `dial .well-known: unknown network .well-known` - it still answered 200 for `/_matrix/*` by falling
   through to the real upstream, which is how it stayed invisible for a minute. *Rule:* one rule per path.
   And because that site also has `root * /www/<domain>` + `file_server`, removing the static
   `handle /.well-known/matrix/*` blocks makes those paths fall to disk and answer **404**: the well-known
   must be proxied to the homeserver that builds it, not merely un-stubbed.

4. **A nested heredoc terminates the outer one.** A `python3 - <<'PY'` whose payload itself contained a
   line reading `PY` ended the patch script early; the remaining lines ran as shell. *Rule:* distinct
   markers per nesting level, or write the file with the editor instead of a heredoc when the payload
   contains shell.

5. **An imported pusher can be invalid at its gateway**: `push: forgot 1 pusher(s): the push gateway
   refused the pushkey with a 400: tweaks is of invalid type`. Lattice forgets such a pusher rather than
   retrying forever, which is the right shape - and the line is the whole evidence trail, so a person
   reporting "no notifications" after a migration starts here.

## Content on the filesystem, and what a blob column was hiding (2026-12-07)

The change: an upload's bytes go to a file under `-media-path` (default a `media` directory beside
`-db`, layout `xx/yy/<key>`), and the row keeps `storage`, `storage_key`, `sha256`, `size` and stays
the authority over *what exists*. Measured first, on both running instances, because the argument
"nobody wants blobs in a database" is worth nothing without the size of the blobs:

| instance | media rows | bytes in the blob column | database file |
|---|---|---|---|
| lab.example.org | 50 | 8 771 162 | 18.3 MB — **48 % content** |
| lattice-homeserver (matrix.example.org) | 8 | 930 723 | 10.8 MB |

…so 58 files and 9.7 MB today, and the question was never today: `-media all` from the Synapse store
would have put **380 MB** into a SQLite file that does not shrink on its own.

**The counter-evidence, kept because it is real.** Synapse keeps content in files and promises in a
table, and the two disagree on this very server: 3 345 upload rows against 1 057 files, 1 179 MB
recorded against 383 MB present, plus 26 `url_cache` previews in the same table. A blob column cannot
disagree with itself. That is why this change kept the row as the authority rather than copying the
file-store's habits: the row is written last, a row whose file is gone answers `M_NOT_FOUND` **and is
counted**, and `GET /_lattice/media` shows the number. A file store without those two is how Synapse
got a thousand rows pointing at nothing.

**The order, unlearnt.** The operator asked whether Lattice must be upgraded *before* importing, and
the answer is yes in a way that was not obvious: the price of the migration is proportional to what is
already in the column (58 files now versus 3 345 later, and a `VACUUM` of a 400 MB file cannot run with
the server writing), while the release that carries the file store is the same release that carries the
media import. So: build the store, release once, unspool what exists, and only then run `-media`.
`-media avatars` (1.6 MB) is small enough not to care, which is why it was already run.

Four bugs the new tests found, each of which would have shipped silently:

1. **`limit+1` overflows at `math.MaxInt64`.** The store reads one byte past the ceiling on purpose -
   it is the only way to tell "exactly the limit" from "one more byte than the limit", and that
   difference is the answer the client gets. A caller meaning "no ceiling" passes `MaxInt64`, the
   addition wraps negative, `io.LimitReader` reads that as *nothing*, and the result is an empty file
   with the hash of nothing. `lattice media-unspool` hit it on its first two rows and reported "the
   file written hashes differently from the row" - the check did its job, the caller was wrong.
   *Rule:* guard the arithmetic where a caller is allowed to mean "unbounded", and never let a limit
   be the only thing standing between "empty" and "everything".

2. **A file store could not read a row that carries its own bytes.** Rows written before a content
   directory exist keep their payload in the row; the same server has to serve them or the operator's
   old pictures break the moment the flag is set. *Rule:* the store is chosen by configuration, the
   row says where *its* bytes are - so the file store falls back to the row's payload for a row that
   does not name a file, and the mixed state is a tested shape rather than a migration window.

3. **An empty file is not content.** The reservation row (`POST /create`, before the upload) became a
   zero-length file, and "the file is there" stopped meaning "the content is there": a client racing
   its own upload got `200` with an empty body instead of `504 M_NOT_YET_UPLOADED`, which is the one
   answer that makes it retry. The store now writes nothing for a reservation, and `hasContent` asks
   the row's size before the store. *Rule:* "does this exist" is answered by the row's promise and the
   store's fact together, never by the fact alone.

4. **A streaming wrapper skipped the checks of the path it wrapped.** `UploadToReservedMediaStream`
   went straight to the write, so the ownership and `M_CANNOT_OVERWRITE_MEDIA` checks that the
   byte-taking variant did were gone on the path every Element upload actually uses - a media id could
   be overwritten by another account. *Rule:* put the checks below the variants, in the one function
   both call, because a new entry point that forgets them is the hole, not the missing feature.

**Consequence for an operator, and it is the sharp one:** from now on a backup that copies only the
database loses content. The media directory is part of the server's data, it lives beside the database
by default (so a deployment that mounts `/data` already has it), and the runbooks say so. A deployment
that names `-media-path` outside the database directory now has two things to back up and one way to
lose pictures that did not exist before.

## NULL is not the empty string, and it hid 9.7 MB from the command that moves it (2026-12-07)

Deployed 0.2.52, ran `lattice media-unspool -report` on both live instances, and both said **"content
in the database: 0 piece(s)"**. The measurement taken the day before said 50 rows and 8 771 162 blob
bytes on `lab.example.org`, 8 rows and 930 723 on `matrix.example.org`. Copied the databases out
and asked the tables directly:

```
select coalesce(storage,'<nul>'), count(*), sum(size), sum(length(blob)) from media group by storage
   storage='<nul>'  rijen=50  som size=8771162  som blob=8771162
   storage='<nul>'  rijen=8   som size=930723   som blob=930723
```

`storage` was added to a table that already held uploads, and **SQLite gives existing rows a NULL for
a new column** - not the empty string that a Go zero value writes and not the default of a column that
has none. The predicate reading `storage = '' OR storage = 'db'` therefore matched nothing, because
comparing to NULL is neither true nor false. The report said "nothing to move" about the exact content
`media-unspool` exists for, and the health line grouped those rows under a NULL storage name.

*Rule:* a column added to a live table has three states - value, empty string, NULL - and every
predicate over it has to say which of the last two are the same answer. Here it is spelled once, as
`inlinedCondition` in `internal/persist/media.go`, with the reason beside it.
*Test:* `TestARowThatPredatesTheStorageColumnIsStillMoved` inserts the row with the column left out of
the `INSERT` — the way the migration writes it — asserts the column really is NULL, then requires the
report to count it, the unspool to move it, and the download to answer byte-equal. Seen red before the
fix with the live symptom in its own message (`0 rows, 0 bytes: the unspool would say "nothing to
move"`).

The lesson generalises past this table: **run the migration-shaped data through the new command before
believing the new command.** Both instances had upgraded cleanly, the code was correct against rows it
wrote itself, and the old rows were invisible - which is the worst arrangement, because the tool
reported success.

## The last step of a migration must be runnable where the migration runs (2026-12-07)

`lattice media-unspool` ended by telling the operator to run `sqlite3 /data/lattice.db 'VACUUM'`. There
is no `sqlite3` in the image. The advice was correct and unreachable at the same time, which is how the
final step of a data move gets skipped: the file keeps 9 MB of free pages, and the operator has no
reason to believe anything is wrong.

*Rule:* a command's closing instruction has to name something the operator can execute in the place they
are standing. The flag is now `-vacuum` on the same command, and it says why it is a flag: `VACUUM`
rebuilds the file and cannot share it with a running server, so the failure message is
*"stop the server first (its own writes hold the file)"*.

Run that way on both live instances: 50 pieces / 8.4 MB out of `lab.example.org` (database
18 268 160 → 9 060 352 bytes, 0.21 s), 8 pieces / 909 kB out of `matrix.example.org`
(11 046 912 → 10 149 888), `NRestarts=0` after, four random downloads per instance byte-equal against
the `sha256` the row carries, and the only `media:` log lines since the restart are the two that say
where content lives. The volume-backed instance needed its vacuum from a throwaway container
(`podman run --rm -v lattice-data:/data python:3.12-alpine`) because a rootless volume's files are not
readable from the host account - the instance whose data is a plain directory in the inventory
(`~/iac/lattice-homeserver`) vacuums from the host directly.

## A maintenance command run against a running server stole its stream positions (2026-12-07)

`-media recent -history-since 90d` was run against `matrix.example.org` while it was serving, and the
write itself succeeded - 606 files (248.3 MB) and 18 815 events (26.5 MB) into 15 rooms. Minutes later
the log filled with:

```
PUT /_matrix/client/v3/rooms/!tyJthi9of…/send/m.room.message/1796620580488__inc484:
  M_UNKNOWN: internal server error: insert event: duplicated key not allowed
```

* The server allocates stream positions from a counter seeded once at start-up
  (`service.New` → `db.LatestStreamPos()`), because a restarted server must not reissue positions that
  clients hold tokens for.
* The import is another process. It read the same maximum, took its own block, and left the database at
  `max(stream_pos) = 27 218` while the running server was still handing out positions from `8 4xx`.
  `events.stream_pos` is a unique index, so **every local send collided** - people in a room they were
  still in, unable to talk, with an error that names no cause.
* Repair at the time: `systemctl --user restart lattice-homeserver`, which re-seeds the counter. Zero
  collisions afterwards.

*Rule:* a server that is the only writer is an assumption, not a property. A unique index over a
counter allocated in memory is a claim about the whole file, so the collision is read as what it says -
the counter is behind the database - and the write is retried once from above (`Service.healStreamPos`).
Healing is refused when the counter was **not** behind, because then the conflict is a different unique
index (an event id this server already holds) and a retry would only repeat it.
*Test:* `TestASendSurvivesAWriterThatTookItsPositions` plants a block of foreign positions starting at
the very next number the server would take - which is what an import does - and sends. Seen red without
the healing with the live symptom (`500 M_UNKNOWN` on `PUT /send`), green with it, and the retried
message reads back in the timeline in front of the older one.
*Also learned:* the same run made `cp -a` visible. Copying the source database out of the Synapse
container's mount with `-a` preserved its SELinux MLS categories (`container_file_t:s0:c122,c226`), and
the lattice container - which lives in a different category set - was refused: `permission denied` on a
world-readable file. Copy between two containers' mounts without preserving the label, or relabel.

## 2026-12-07 - opruimen van een levende instantie: drie dingen die ik zelf fout had, en één gedrag dat juist was

De eigen instantie (`lab.example.org`) verhuisde van een quadlet-unit en een podman-volume naar de
compose-inventory van de bak (`~/iac/docker-compose.yaml`, data in `~/iac/lattice`). Het verloop staat
in `docs/SWITCHOVER.md`; wat hier blijft zijn de regels.

**Stop de server voordat je zijn database kopieert, en geloof een verschil van één.** De eerste kopie
had 1 192 events waar de volume 1 193 telde. Dat was geen kapotte kopie maar een server die doorschreef
tijdens het lezen - een verschil van één is het signaal dat je niet stil stond, niet dat je knipfout
maakte. Ik had de eerste poging al afgebroken op een python-fout (`Cursor` is niet onderscheidbaar,
`fetchone()` bestaat wel), dus de twee zaken leken op elkaar terwijl alleen de eerste echt was.

**`podman run` leest geen stdin zonder `-i`.** De volumetelling kwam leeg terug en de test daarop
verdicten "cijfers verschillen". Alleen met `-i` gaat een hier-document naar het proces in de container
- dezelfde val die hier al voor `podman exec` staat opgeschreven, en nu voor `run`.

**Een mxc-id is een naam en de `origin` in een download-URL is onderdeel van die naam.** Een download van
`…/download/lab.example.org/<id>` gaf 404 terwijl het bestand er stond. De rij in kwestie had een
*andere* `origin` dan de server waar ik vroeg - de grootste `size` pakken is dus niet "onze eigen zwaarste
content" -, en de server probeert hem dan bij die origin op te halen, wat netjes mislukt. Een 404 op zo'n
proef zegt niets over verlies: neem de `origin` uit de rij mee. Met die regel serveerden beide instanties
byte-gelijk (ook een bestand van 46 MB).

**De lay-out van de content-map is `xx/yy/<key zonder de eerste vier tekens>`** (`internal/mediastore`,
`path()`). Wie met de hand nakijkt of "alle bestanden er staan" met `xx/yy/<key>` ziet vijftig ontbrekende
bestanden en vijftig wezenloze. De regel staat nu hier omdat het verschil tussen "data is weg" en "mijn
controle was fout" anders elke keer opnieuw betaald wordt.

**Een quadlet-unit verdwijnt en zijn restart-gedrag met hem.** Compose-containers met
`restart: unless-stopped` herleben alleen als `podman-restart.service` aan staat; die stond uit. Sinds
deze ronde staat hij aan (`Linger=yes`), dus een herstart van de bak brengt caddy, livekit en beide
Lattice-instanties terug - en laat synapse en synapse-livekit staan, want handmatig gestopt wint van
`unless-stopped`. Eerlijkheid halve weg: dit is pas bewezen bij de eerstvolgende echte herstart.

## 2026-12-07 - een typing-indicator die zijn eigen timeout niet overleeft

Iemand zag in Element Web dat "X is typing" permanent bleef hangen, sinds deze server Synapse verving.
De vraag van de operator was precies de goede gok: *"zit er iets in de server dat de melding na
inactiviteit weer ongedaan maakt?"* - Synapse heeft dat, en wij hadden het niet.

Wat er wél was: elke typing-rij draagt een `expires_ts`, en elke **lezing** filtert verlopen rijen
(`TypingRepo.ActiveUserIDs`). Daarom is dit zo moeilijk te zien: een client die opnieuw vanaf nul syncet
ziet niemand typen. Wat geen herstelpad heeft is de client die syncte *terwijl* de indicator stond. Diens
token ligt voorbij de enige write die die persoon ooit noemde, en een kamer zijn typing wordt opnieuw
gestuurd wanneer die typing **veranderde** (`typingEvents` poort op `TypingRepo.Recent`). Een timeout die
voorbij is zonder dat er iemand iets schrijft, is dus onzichtbaar voor precies de client die hem nog toont
- tot die iemand de app ververst. `maintenance` prune de rijen na 30 s, wat het stilzwijgend nog stiller
maakt: weg uit de tabel, nooit gemeld.

Het fikse is een sweep (`Service.ExpireTyping`, lus op `TypingExpiryPeriod` van twee seconden): verlopen
rijen krijgen `typing = false` **met een eigen positie**, de openstaande long-polls worden gewekt, en de
peers van de kamer horen het. De volgorde is het hele probleem: schrijven zonder wakker maken helpt een
client die al in een request zit nog niet, en wakker maken zonder te schrijven geeft hem niets nieuws.

**Vreemde accounts worden niet mee aangekondigd.** Een typing-rij van een anders account staat hier omdat
een peer het zei; die peer gaf het een levensduur en ruimt het zelf op. "Zij gestopt" schrijven zou zijn
instaan voor een persoon die we niet in huis hebben. De rij vervalt hier dus wél, zodat onze eigen lezingen
stoppen, maar er gaat geen woord de deur uit.

**En de test die dit al dekte, was oneerlijk.** `TestTyping` had een sectie "The timeout expires on its
own" die keek naar het `m.typing`-event *als er een kwam* - en er kwam geen. Een test die niets eist als de
server zwijgt, is groen op de bug. Nu: een client moet eerst écht zien dat iemand typt, en na de timeout
moet de volgende sync het event bevatten met `typing: false` en een lege lijst, en de sweep moet er één
optellen (tweede keer nul).

Twee bewijsroden, beide gezien: de sweep uitzetten geeft "took down 0" op drie plaatsen; het domeinbewakings-
`continue` weglaten geeft "queued 1 federation item(s) for a foreign user's expired typing, want 0". De
tweede assertie meet bij de **wachtrij** en niet bij de gedraaide bytes: een destination die net 503 gaf
wacht op zijn backoff, dus "de bytes noemen hem niet" zou óók waar zijn als er nooit iets gequeue'd was -
een afwezigheidsbewering die niets ontkracht. De federatietest maakt de peer daarom kort onbereikbaar om de
transactie in flight te houden (toe voor de eigen aankondiging, met de payload als bewijs) en telt items
voor de vreemde.

## Een nul die niet wordt uitgesproken, bestaat niet (2026-12-07)

**Wat er gemeten werd, is de rauwe sync en niet de structuur.** Een wegwerp-paar op de live-server: het
bericht dat een ander noemt geeft bij binnenkomst
`"unread_notifications":{"notification_count":1,"highlight_count":1}`, en na `POST /read_markers` met
`fully_read` én `read_receipt` op dat event: **`"unread_notifications":{}`**. De ankerposities in de
database waren wél opgeschoven - de server wist dus best dat de kamer gelezen was; hij zei het alleen
niet. `internal/matrix/sync.go` gaf beide cijfers `omitempty` mee, en een nul integer verdwijnt daarachter.

**Waarom dat een badge vastzet.** matrix-js-sdk (`src/sync.ts`, develop 2026-12-07) zegt:

```ts
if (!encrypted || joinObj.unread_notifications.notification_count === 0) { … Total … }
```

In een kamer mét `m.room.encryption` aanvaardt de cliënt het totaal van de server dus **alleen als het
getal er staat en nul is**; een afwezend veld leest als "hier is niets over gezegd" en het cijfer op het
scherm blijft staan. De specificatie maakt beide velden van `unread_notifications` verplicht, juist omdat
"geen cijfer" en "geen ongelezen" twee verschillende verhalen zijn.

**De afwezigheid die wél mag.** Het per-conversation-object van MSC3771 houdt zijn `omitempty`: dezelfde
cliënt doet `resetThreadUnreadNotificationCountFromSync(Object.keys(...))` en "elke thread die niet in
dit object staat heeft impliciet nul meldingen" - zonder het object reset hij ze allemaal. Een regel voor
twee plaatsen opschroeven zou dus een gat dichten en een ander openen.

**Vastgepind, en rood gezien.** `tests/compat/unreadbadge_test.go` leest het object van de draad af als
map en vraagt om de velden *bij naam*; een structuur kan een uitgesproken nul niet onderscheiden van een
nul die het zelf verzon. Met `omitempty` terug erin falen beide tests ("notification_count is missing
from the response, and a client that is not told the count fell to zero keeps showing the old one" en
"an encrypted room that was read has to answer notification_count: 0").

**Wat hierbuiten blijft, bij de cliënt.** Voor de *highlight* in een versutelde kamer geldt een andere,
eigenwijsere regel: `if (!encrypted || local <= 0)` - de cliënt vertrouwt daar zijn eigen telling en laat
die only door zichzelf op nul zetten (vandaar dat "mark as read" in Element Web wél werkt). Hun eigen
code-comment noemt MSC2654 als de reparatie daarvan. De vermeldingen zelf waren overigens terecht: een
bericht waarin de weergavenaam als heel woord voorkomt, is volgens `.m.rule.contains_display_name` een
vermelding, en onze matcher doet dat op woordgrenzen - dus `pad/naar/naam` is er geen.

## Een container heeft één eigenaar (2026-12-07)

De inventaris van de machine (`~/iac/docker-compose.yaml`) zei dat Synapse er nog stond en dat de
homeserver *ergens anders* vandaan kwam: een quadlet-unit. De containers zelf waren allang weg. Een
inventaris die de werkelijkheid beschrijft is geen versiering - het is het enige bestand waarop een
volgende persoon vertrouwt als de server om één uur 's nachts stil staat.

**Verhuisd, met de werkelijkheid als bron.** Eerst opgescheurd wat er draaide, niet wat er herinnerd
werd: `podman inspect` gaf image, `--user 1000:1000`, `userns=private`, `network=podman`,
`--publish 127.0.0.1:8010:8008`, drie `--add-host`-regels naar ens19, en twee binds
(`./lattice-homeserver:/data:z`, `~/switch:/import:ro,z`). Daarna de volgorde die geen gat laat:

```
systemctl --user stop <instantie>                      # systemd laat los, container is --rm
mv ~/.config/containers/systemd/<instantie>.container ~/switch/backups/
systemctl --user daemon-reload                         # en niet vergeten: anders blijft de eenheid bestaan
podman-compose up -d <instantie>                       # scopes: ALLÉÉN deze service
```

**De scope is de veiligheid.** Tegenover negen draaiende containers roep je in die boom geen
`podman-compose up -d` zonder naam aan: het bestand is dan de bedoeling en de live processen zijn dat
niet. Met de servicenaam ernaast gebeurt er niets met caddy, livekit of de rest - gemeten: hun
`Up`-tijden staan ongemoeid (47 h, 6 h, 2 h).

**Wat daarna gelezen werd.** Image ongewijzigd (`734efc4763f4`), `restart=unless-stopped`, beide binds,
dezelfde loopback-publicatie, `Lattice/0.2.56` door Caddy, `{"m.server":"matrix…l:443"}`,
`/_matrix/key/v2/server` 200, een download van **46 589 260 bytes** byte-gelijk door de server zélf én
via het publieke pad, en `podman-compose restart <instantie>`: exit 0 in **11 seconden**, daarna weer
`Lattice/0.2.56`. De net-check uit `deploy/switchover/` met de echte namen: eigen domein 200, SFU 200,
de ontmantelde test-instantie géén antwoord - haar Caddy-site is weg, dus die `extra_hosts`-regel is
inert en kan met het DNS-record mee.

**`restart:` betekent niets zonder die ene eenheid.** Voor containers uit compose is
`podman-restart.service` wat `restart: unless-stopped` bij een boot waar maakt (aangezet 2026-12-07,
`Linger=yes`); systemd's `Restart=always` verdween met de unit mee.

**Bijvangst van de controle.** De startregel `N queued transaction(s) … waiting for peers` is waar de
vlakke noemer faalt: 463 rijen, waarvan **460 voor één peer** die niets antwoordt (well-known en
`:8448` geven beide geen verbinding, ter vergelijking een andere peer geeft 200), één voor een peer die
voor altijd weg is. Zie TODO FL-1.

## `limited: true` is het signaal waarmee een cliënt het hele kanaal leegveegt (2026-12-09)

**Wat de persoon ziet.** Bericht komt binnen, kanaal openen, groene lijn zichtbaar, een reactie typen en
versturen - en het kanaal laadt opnieuw. Onder Synapse: de groene lijn verdween en je bericht schoof eronder.

**Wat de cliënt doet met het signaal.** matrix-js-sdk (`src/sync.ts`, develop 2026-12-07) kent één
ingang die dit verklaart:

```ts
} else if (joinObj.timeline.limited) {
    for (…timelineEvents…) if (room.getTimelineForEvent(eventId)) { limited = false; break }
    if (limited) { room.resetLiveTimeline(prev_batch, …); client.resetNotifTimelineSet() }
}
```

Een `limited`-antwoord betitelt de window als **gat**: de cliënt gooit zijn live-timeline weg en bouwt
hem_from_scratch. De redding is de lus ervoor - heeft hij *één* van de geleverde events al, dan wordt
het gewoon aanvullen. **En die redding faalt op een verse reactie**: lokaal heet die `$pending…`, de
echte id kent hij nog niet. Dus juist bij "ik verstuur iets" zet `limited` een reset in plaats van een
aanvulling. De tweede weg is `Room.refreshLiveTimeline()` (`src/models/room.ts`), wat
`resetLiveTimeline(null, null)` doet en het nieuwste event via **`/context`** opzoekt - een 404 daar
laat een kamer met een lege timeline achter.

**Gemeten op de live-server, met een Element-achtig filter (`timeline.limit = 1`).**

| wat er tussen twee syncs gebeurde | ons antwoord |
|---|---|
| één event (je reactie alleen) | `limited=false`, 1 event |
| twee events (bericht + jouw reactie) | **`limited=true`**, 1 event, het andere weg |

Daarnaast uitgesloten, met metingen in plaats van vermoedens:

* **de volgorde van ons window is het niet.** `TimelineFor` schotelt het *einde van de grafiek* voor
  (`topo_pos desc`), niet het einde van de aankomstlog. Nagekeken op alle 21 kamers met een lid van
  dit account: voor `since` = laatste tien events is de verzameling rijen bij limit 1, 5 en 20 in
  **0 van 21** kamers anders dan bij aankomstvolgorde. (Voor platte chatkamers is dat ook zo: gelijke
  `depth` maakt `topo desc, stream desc` aan `stream desc` gelijk.)
* **de afgeleverde reactie is correct**: `m.relates_to` met `rel_type/event_id/key`, `unsigned` met
  `transaction_id`, `age`, `membership: join`; `/relations` op het doel geeft 200 met de annotatie.
* **`/context` bestond alleen op `/v3`** - op `/v1` antwoordde de server `404 M_UNRECOGNIZED`, terwijl
  `/relations` wél op beide prefixen staat. Sinds deze beurt staan `context`, `messages` en `event`
  ook op `/v1` (getest: dezelfde centrumpagina, en geen 404 op de twee andere lezingen).

**Wat er nog open is (TODO LI-1).** `limited` zeggen we op basis van `TimelineCount(since)` - de *on-
gefilterde* telling - tegen `len(events)` ná filter, MSC2675-gate en negeerlijst. Daarmee kan een event
dat deze lezer nooit te zien mag krijgt, een gat claimen dat hij nooit kan dichten: de reset vindt het
nooit, en de cliënt heeft wél zijn kanaal geleegd. De reparatie is de overschot-regel van Synapse
(`limit + 1` halen, filteren, en `limited` alleen zetten als er na het filteren écht meer overbleef),
met de eigen noot: een sync die zojuist het event van de cliënt zélf draagt, moet geen gat claimen
zolang een wijder window het had meegekregen - daar is de reset het duurst en het nutteloosst.

## v0.2.60: the release cut, and the shell mistake that cut it thin (2026-12-10)

v0.2.60 is tagged on `269c8d8` and carries the URL previewer plus the three refusals fuzzing earned. The tag
commit itself holds only the version stripe: the script that was to write the release note and the TODO line
asserted an anchor in README that no longer exists — README was rewritten in the Dendrite style and its long
release story moved here — and the git chain after that script was joined with `;` instead of `&&`, so it ran
on despite the failure. Two lessons, both cheap and both recurring:

* A docs layout is a set of anchors. If a document's shape changes, the scripts that write into it change
  with it; measure the anchor before asserting on it.
* `;` between a preparation step and `git commit && git push && git tag` is a way of saying "commit whatever
  state you happen to be in". Chain the whole thing with `&&`, or check `git status` between the steps.

The tag is not moved: the commit it points at contains exactly the code that should ship, and the note about
the release belongs in this file, in the commit after it.

## The live preview rollout, and the hole that only a running server shows (measured 2026-12-11)

v0.2.60 was cut with the previewer and rolled to `matrix.example.org` with `LATTICE_URL_PREVIEWS=true`.
The rollout itself is a footnote (image `ea7fb4825f4d`, `NRestarts=0`, start line `version 0.2.60`); what
matters is that testing it live found something no test in the repository had found, because the test
always asked with a token.

* **A preview is a fetch, so an anonymous preview is an open fetch.** `GET /_matrix/media/v3/preview_url`
  was registered with the media paths that answer without a token (`download`, `thumbnail`, `config`),
  and the newer `/_matrix/client/v1/media/preview_url` was registered as authenticated. Proof from the
  live box, with no `Authorization` header at all: a complete card came back, its picture re-hosted as
  this server's content, and the test site counted two visits. The specification's entry for the route
  names `security: accessTokenBearer`, and Synapse reads the user (`get_user_by_req`) before it even asks
  whether previews are on. Both spellings now answer `401 M_MISSING_TOKEN` unsigned, and the number of
  outbound fetches stays zero for an unsigned caller — that count is the assertion, because "nothing was
  fetched" is the only thing worth protecting here.
* **`cache_age` is not a gap.** The first live answer carried no `cache_age`, which reads like a missing
  required field from the r0.6 text the upstream test quotes. It is not in the endpoint's response schema
  today ("The OpenGraph data for the URL, **which may be empty**") and Synapse does not send it either:
  its expiry lives in its own cache table (`expiration_ms`), never in the body. We match the reference
  implementation, and the internal marker an oEmbed answer brings in is stripped before the answer leaves.
* **"Only a title" is not a gap either.** `https://example.com` answered `{"og:title","og:url"}` with a 200.
  That is what Synapse does with a page whose only statement is its title, and the spec allows a partial
  or empty answer. The refusal that does exist is for the two cases where the answer would be a lie: a
  site that answered non-2xx, and a redirect to another host that wants to let us in first. Both are
  pinned by their own tests, and both were seen working on the live box (`https://127.0.0.1:8010/...`,
  `169.254.169.254` and `100.64.0.1` all answered `M_INVALID_PARAM`, one log line each).
* **"Follow Synapse" is a claim that has to be re-read at the source.** The old code comment said the
  disabled answer is a 502 "like Synapse"; Synapse answers `403 M_FORBIDDEN, "URL Previews are disabled"`.
  A 403 tells a client to stop asking; a 502 tells it this page failed, and every link in the room asks
  again. Now 403, with the file and line in the comment.

The lesson is not "the previewer was broken" — it is that a feature whose whole shape is *going out because
someone asked* has to be tested with the credentials of someone who did not ask. The tokenless request is
now a test, and it is the first thing to write for any future endpoint that reaches outward.

## Availability is derived, and what it is derived from is the whole feature (2026-12-12)

Presence was the last domain that was advertised as absent and it was absent for a specific and
instructive reason: the field existed, the row existed, the endpoint answered, and nothing was ever
*streamed*. `SyncResponse.Presence` was never filled, and matrix-js-sdk has no presence polling to
fall back on — no `src/presence.ts`, no `getUserPresence` call left in the sync loop — so a client
that had once painted a dot had no way to learn anything new about it. Element X was unaffected for
the opposite reason: MSC3575 carries no presence at all, so its room list simply never asked.

* **Reading is not being there.** Every authenticated request ran the activity write, so a client
  that asked not to be marked present (`set_presence=offline`) was marked present anyway, and — the
  symptom that made this visible — an account that had said "unavailable" was silently contradicted
  by its own client polling its own profile. Synapse updates presence in `user_syncing`
  (`handlers/events.py`), which a `/sync` calls and a `GET` does not. Here: a sync and anything that
  changes something count; reads do not. That single distinction is what let the old expectation in
  `tests/compat/userdata_test.go` — *PUT unavailable, GET, read unavailable* — hold again.
* **A claim is a claim with a timestamp.** A hand-set state used to be the answer forever, so the
  one account in this deployment that had said "unavailable" on 2026-12-06 would keep its half-on dot
  for as long as it never said anything else. The rule now reads the row's statement against its own
  `sent_ts`: it may lower the derived state, never raise it, and the first activity past that
  timestamp passes it by. Same shape as Synapse raising a device's `UNAVAILABLE` on the next sync.
* **What was told cannot be recomputed from what is stored.** The first version decided a change by
  comparing `presenceAt(row, changed_ms)` with `presenceAt(row, now)`. It looked right and could not
  fire: when the announcement happens in the same millisecond as the activity — which is nearly
  always — both sides read the same clock distance, so nine minutes later the lapse read as "no
  transition" and the dot stayed on. Fixed by storing the sentence (`announced` on the row) instead
  of deriving it. The general form: *a transition is a comparison against what was said, not against
  what the numbers were.*
* **A change that no token covers is a change told forever.** Presence announcements allocate from
  the event stream counter, but `committedStreamPos` — the position a `/sync` token names — is read
  from the tables listed in `persist.streamModels`. Presence was not in that list, so every
  announcement sat *ahead* of every token issued after it and bob was told alice was online on every
  round trip, forever. Adding `&Presence{}` (and naming the column `stream_pos` so the existing
  query finds it) made the token cover it. The trap for anyone adding a new streamed thing later:
  the list, not the counter, decides what a token means.
* **Anonymous read of who is home.** `GET /presence/{userId}/status` was registered without
  authentication; `curl` from this jail answered `{"presence":"online","currently_active":true,
  "last_active_ago":0}` for a real account, and the difference between `200 offline` and `404` is an
  account-existence oracle. The specification names `security: accessTokenBearer` and Synapse calls
  `get_user_by_req`; the route is `a.authenticated` now, pinned by a test that asserts the anonymous
  question is refused. Third instance of the same class in a week (`/preview_url` was the second) —
  the audit of unauthenticated routes is now a standing item rather than a discovery.
* **Not federated.** Nothing sends `m.presence` and an incoming one is dropped on receipt, so both
  directions of "is my counterpart there" answer offline; `TestRemotePresence` stays blocked on
  purpose. The expiry sweep refuses rows whose domain is not this server's: speaking about another
  server's users, under our own name, is how a homeserver starts inventing presence.

Tests: `tests/compat/presence_test.go` (activity, not the button; no repeats; the audience is the
room; `set_presence` honoured; a stated "away" ends at activity; a join introduces both ways; an
unsigned caller is refused). Every one of those was red first, and three of them were red for
reasons this entry did not predict — the recomputed transition, the uncovered token position, and a
test harness whose frozen clock put "new activity" in the same millisecond as the baseline.

## v0.2.61: the same afternoon, on the running server (2026-12-12)

Presence reached `matrix.example.org` at image `9fc13fddbc5d` (rollback `ea7fb4825f4d` = 0.2.60)
and the feature was proved there rather than at home, which is the only place the interesting part
lives: two throwaway accounts in a private room, the first saying `unavailable` with a status
message, the second reading its sync.

* The statement arrived as `{"presence":"unavailable","status_msg":"proef: weg",
  "currently_active":true,"last_active_ago":0}` — a claim lowering the answer, carrying its message.
* One message from the same account then moved it to `online` with no button pressed anywhere.
  That is the whole complaint of the switch from Synapse, closed by a send.
* The following sync carried no repeat (`presence.events` empty), which is what `announced` and a
  position covering it buy.
* Unsigned `curl` got `401 M_MISSING_TOKEN` on `/presence/{userId}/status` and on both spellings of
  `preview_url`; a nonexistent account is no longer distinguishable from an existing one by status.

Two small measurements worth keeping, because both were my own error before they were the server's:

* `preview_url` is `/_matrix/media/v3/preview_url`. `/_matrix/client/v3/preview_url` is not a route
  on any server, and `M_UNRECOGNIZED` on it read like a broken release for ninety seconds.
* Throwaway accounts are made with `lattice add-user` inside the running container — registration is
  closed by a token flow here, and the command's own help says the account can sign in while the
  homeserver holds the same file. `remove-user` deactivates and keeps the name, so counting
  afterwards counts `deactivated=1`.

## Een rood op een documentencommit, en de invariant was het verkeerde deel (2026-12-12)

The `fuzz` lane went red on a commit that touched only markdown: `FuzzASlidingWindowAsksForRoomsThatExist`
returned

> the refusal says nothing useful: `M_INVALID_PARAM: the range of the list "%!" is not a pair of numbers`
> for `{"lists":{"%!":{"rAnge":[0]}}}`

Nothing in the server was wrong. A client is allowed to call a sliding-sync list `%!`; the refusal
quoted that name with `%q`, which is exactly what a client needs to find which of its lists to fix,
and the test's helper `containsFormattingAccident` treated **any** `%!` or `%%` in a message as
evidence of a format string built with the wrong arguments. Fourth entry in this repository about a
fuzz target asserting the wrong property (see 2026-12-09: duplicate JSON keys, a non-UTF-8 name, a
seeded `rand` that is ignored) — the pattern is that *a property phrased over text will eventually be
handed the text it cannot mean*.

* The helper now looks for what Go **adds** rather than for a percent sign: `(MISSING)`,
  `(BAD VERB)`, `(BAD FLAG)`, `(NOVERB)`, `(UNBOUND)`, `%!(`. Real residue is parenthesised; a client's
  own name is not.
* The finding stays as a corpus file (`a-list-named-like-a-format-verb`) and a plain
  `TestARefusalNamesTheListTheClientChose` covers `%!`, `%s` and `%%` as list names — accepted when no
  range is given, refused with the name quoted when the range is one number, and never carrying Go's
  residue.
* 60 s of fresh search on that target: 11,6 M inputs, clean.

Worth keeping beside this: the lane was red on `d6fb8fe`, a commit with no code in it. Fuzzing on
every push means a target can find something on a day nothing changed — which is the point of running
it, and the reason a found input is only trusted once it is minimised, replayed and pinned by an
ordinary test.

## "The dots do not work in rooms that are not yours" (2026-12-12)

Reported by the operator, diagnosed by the maker of the peer server, and correct in every part:
`m.presence` was accepted and dropped (`fedrecv.go`), and nothing was ever sent. Local rooms lit up
because everyone in them is this server's own; a room whose people live elsewhere could only ever
answer *offline*, in both directions. The queue named it (PR-2) — what follows is what measuring the
reference implementation added to the idea.

Measured in Synapse's `handlers/presence.py` and `federation/sender/`:

| what | value | where |
| --- | --- | --- |
| a peer is reminded of an online account after | 25 min | `FEDERATION_PING_INTERVAL` |
| a remote account is forgotten after silence of | 30 min | `FEDERATION_TIMEOUT` |
| states per outgoing EDU | 50 | `MAX_PRESENCE_STATES_PER_EDU` |
| inbound shape | `{"push": [{user_id, presence, last_active_ago, status_msg, currently_active}]}` | `incoming_presence` |
| whose accounts a server may speak of | its own only, by domain of `user_id` | `incoming_presence` |
| audience | every server with a joined user in any room of the account | `get_interested_remotes` |

Two gaps the peer's author found in *his* server are the two that a change-only rule always leaves,
and they are the reason this is not one function:

* **The late joiner.** Presence was sent when it changed, so a person online before a server arrived
  in the room was never mentioned to it — that server held them offline until the next change. Fixed
  on both sides now: whoever enters a room is handed the current non-offline answers of the local
  accounts in it. It rides the same moment as MSC4354's sticky-event push, for the same reason: a join
  is when two sets of people stop being strangers.
* **The one who stays online.** A transition-only server goes silent about a person who does not
  change, and a peer that forgets after 30 minutes therefore greys out an active person every half
  hour. Hence the 25-minute repeat, driven by `federated_ms` on the row rather than by a new local
  announcement — a repeat is not a change and must not wake the room or bump the stream.

The rest is the shape of the trust:

* An incoming statement is stored as *their* sentence (`announced`, `changed_ms`) and answered from
  that, never re-derived from activity: this server cannot see what another server's person is doing,
  so deriving an answer would be inventing one. What the sweep decides for a foreign row is the one
  thing their silence settles here — 30 minutes without a word ends it, locally.
* **Nothing foreign is repeated onward.** A server forwarding presence it did not witness turns a
  rumour into a statement under its own name; the sweep and the join push both filter on the account's
  domain, and a test asserts the queue stays empty for a statement received from elsewhere.
* One EDU is bounded (`presencePushCap` = 250, five times what Synapse ever sends), because "accept
  what a peer says" without a bound is a write-amplification door: one transaction, ten thousand rows.
* `last_active_ago` is taken as told up to one day. A peer that claims five years is not saying "long
  ago", it has lost the moment — so no age is stored, and the state stands. For a foreign account the
  word is the fact; the timestamp never was.

## Wat de levende server vertelde dat de tests niet zeiden (2026-12-12)

After v0.2.62 went live, the presence rows were read from a copy of the database and one account
stood out: the operator's own — `announced = "unavailable"`, `federated_ms` set once, never again. The
repeat filter selected `announced = 'online'`, so an account that says "away" is never repeated, and a
peer that stops hearing flips it to **offline** half an hour later. The result is not a stale dot, it
is a different sentence: `offline` is something their own server never said about them.

* Synapse repeats every state but offline. Its comment is the reason in one line: *"Need to send ping
  to other servers to ensure they don't timeout and set us to offline."* Measured in
  `handlers/presence.py`, in the branch that runs for local users before any state test.
* `StaleFederations` is now `FederationsDue` and selects `online` **and** `unavailable`; "offline"
  stays silent, because a peer that defaults an unheard-of account to offline is then simply right.
* `TestAnAccountMarkedAwayIsRepeatedToo` pins it, red first with the old query ("let @alice go quiet
  while it was still saying unavailable, so two.example will call them offline").
* A column added by a migration is **NULL** on the rows that already existed, and `NULL <= x` is
  NULL, so `FederationsDue` skipped exactly the account that needed repeating (`@pico` on this box,
  `updated_at = 2026-12-06`). The query now says `federated_ms IS NULL OR federated_ms <= ?`. This is
  the second time in this project - the media table's `storage` column sprang the identical trap in
  v0.2.53 - so: whenever a release adds a column that a query will compare against, the comparison
  must name NULL, and the test must set the column to NULL rather than to zero.
* The reading itself nearly misled: a `cp` of a live WAL database is not a snapshot. The first
  reading came from a copied `lattice.db` + `-wal` and showed an age that did not fit; the
  `sqlite3.Connection.backup` over a `mode=ro` connection is what produced the numbers above. Same
  lesson as the Synapse import, in the other direction - and it is why measurements that decide a
  fix get taken through the backup API.

## De publiekslijst van een Presence vergeten jezelf (2026-12-12)

The federation work went live and the operator reported the good half working - the people on the
peer's server have dots now - and the missing half was themselves: "mijn bolletje is niet groen".

* What we knew about them was right: `announced = "online"`, `federated_ms` filled, and the EDU for
  it delivered. The word we give a peer was never the problem.
* The problem was our own sync. `presenceEventsForSync` asks who shares a room with the reader and
  `CoResidents` answers that with `user_id <> ?` - the natural reading of "the other people in my
  rooms", and it drops the one person every client paints a dot for: the reader themself.
* Synapse's rule is a room intersection, not a name comparison: `is_visible(observed, observer)`
  returns true when `get_rooms_for_user(a) & get_rooms_for_user(b)` is non-empty - and a person shares
  all of their rooms with themselves. So Synapse answers this question about you, and a client that
  learned your own state from the sync stream under Synapse had nothing to learn it from here.
* The reader is now the first name in the list. The test (`TestASyncTellsAPersonWhatTheyThemselvesAre`)
  asks for two things: a fresh sync names you, and the next one says nothing more - because your own
  activity is recorded on every sync, and a server that answered it every time would never let a
  long-poll wait. Red before green: "@alice:test.server never learned anything about
  @alice:test.server".

## Een lege lijst is niet hetzelfde als niets (2026-12-12)

Proving the own-presence fix on the live server, the *second* sync was the interesting one: it
carried `"presence":{"events":null}`. A decoded Go test cannot see the difference — `nil` and
`[]Event{}` both have length zero — so the shape had to be asserted in the bytes, which is now what
`mustSeeNoPresence` does.

* The client decides with `if (Array.isArray(data.presence?.events))` (matrix-js-sdk `sync.ts:1123`),
  so a null is walked past in silence. The spec calls `events` an array and Synapse sends `[]`.
* Same class as `unread_notifications` in v0.2.56: a field that means "here is the answer, it is
  zero" must be *present and well-shaped*, because the guard a client writes for a missing field is
  also the guard that swallows the answer.

## Wie er is, vragen mag alleen wie er ook is (2026-12-12)

The README pass took one more look at the presence endpoints. `GET /_matrix/client/v3/presence/{userId}/status`
needed a token since v0.2.61, but that is all it needed: any signed-in account could ask about any
local account, and the answer is a small biography — `{"presence":"online","currently_active":true,
"last_active_ago":0}`.

* That is the same shape of mistake as the unauthenticated version of this endpoint: the *stream* had
  always been right (a sync speaks of roommates), and the query door had no rule at all. With a
  closed registration and five accounts in the house it is a curiosity; with one bot invited it is a
  who-is-home list, and 404-versus-200 adds enumeration on top.
* Synapse checks visibility here too (`rest/client/presence.py`: `is_visible(observed, observer)`,
  else `AuthError(403, "You are not allowed to see their presence")`), so matching it is also the
  drop-in answer: no client can depend on the open behaviour, because it was never available under
  the server this project sets out to replace.
* The room intersection is shared with the stream (`CoResidents`) so the two doors cannot disagree —
  leave the room and the permission ends, which the test asserts on both sides.
* One ordering choice, written down because it is the kind that gets "fixed" later: an unknown name
  answers 404 *before* visibility. Synapse would answer 403 to a stranger asking about a name that
  exists at all; we say "nobody answers to that name" first. The leak is nil by comparison — the user
  directory already lists the house's accounts to any member.
* Red first: `got status 200 body {"currently_active":true,"last_active_ago":0,"presence":"online"},
  want 403`. And the old `TestPresence` had to move to a clock, because joining a room *is* activity:
  the action that makes a question legal is the action that makes the person asked about no longer
  idle, and the test wanted both.

## Een preset is geen publicatie (2026-12-12)

While refreshing the README's presence row, the live room directory was read to check one detail and
answered - **unauthenticated**, which is correct - with thirteen rooms. All thirteen were probe rooms
left behind by earlier live tests. None of them had ever asked to be published.

* `CreateRoom` inferred publication from the join rule: `visibility` defaulted to `public` when the
  preset resolved to `join_rule: public`, and `presetDefaults` resolves `join_rule: public` when the
  request names no preset at all. So a `POST /createRoom` with only a name - what a script writes -
  put the room in the directory. `preset: public_chat` answers *who may join and what history they
  see*; it is not a decision to advertise.
* Synapse publishes only on the explicit `visibility: "public"` create parameter, and Element sends
  that parameter when a person ticks "Anyone can find and join". A drop-in replacement that publishes
  more than the server it replaces has leaked thirteen room names here and would leak a family room
  the first time a bot created one.
* `TestAPublicChatPresetIsNotPublishedToTheDirectory` pins all three shapes (joinable-only out,
  explicitly published in, private out), red first: the answer carried `"name":"just joinable, not
  advertised"` in the chunk.
* An unnamed value is now refused at the door (`visibility` must be `public` or `private`, 400) rather
  than stored and read back as neither.
* Two older tests had to be told out loud: `TestCreateRoom` and the federation directory tests
  expected their rooms in the directory while never asking for it - which is the same assumption the
  server had, written into the tests. They now send `visibility: "public"`.
* `TestAJoinNamesTheDeviceListsThePeerShouldExpect` went red once during the run and green alone:
  the known device-list flake in `tests/federation/keys_test.go`, unrelated to this change.

## Een naamloze prekey, en een beschuldiging die klopte met geen enkele rij (2026-12-12)

Een gebruiker van `peer.example.org` kon urenlang geen berichten van één ander lid ontcijferen;
het losste vanzelf op rond 07:45 UTC. De keten is uit de database gereconstrueerd omdat er géén
logregel op zit (Observability):

* 2026-12-11 22:52:30 - twaalf `m.room_key.withheld`-rijen, allemaal code `m.no_olm`. Dat is de
  zin "ik kon geen Olm-sessie met je opzetten", dus het probleem zat vóór de sleutel, niet in de
  kamer.
* 2026-12-12 06:26:55 en 07:35:26 - 88 van onze one-time keys geclaimd. De claims lukten; het
  antwoord ernaartoe was het probleem.
* 2026-12-12 07:44:59 - één echte `m.olm.v1.curve25519-aes-sha2` naar apparaat `WSIMYQNCRO`, wat
  het "net 10 minuten geleden" van de operator is. Vanaf dat moment liep het weer.

De oorzaak was de naam van een geclaimde sleutel (`/keys/claim` antwoordde met de kale kolomwaarde;
een rij uit `import-synapse` draagt Synapse's `AAAAAA` zonder `signed_curve25519:`-prefix). De peer
schrijft erover: zijn client liet een sleutel met een naam zonder `algoritme:id` *stilletjes* vallen,
kreeg dus geen one-time key, kon geen sessie openen en stuurde `m.no_olm`. Geciteerd en
overgenomen als KE-9; `claimedKeyName` zet het algoritme uit de rij zelf vóór de id.

**De beschuldiging die ik zelf terugneem.** Bij het lezen van die twaalf withheld-rijen zag ik
`PICOURIER…`-apparaatnamen bij rijen van een ander account en concludeerde ik dat de peer apparaten
van twee accounts door elkaar stuurde. Een kruiscontrole met de `devices`-tabel wijdt het tegendeel:
**0 van de 12 koppelingen klopt niet** - tien rijen staan op de tien apparaten van het ene account,
twee op de twee `PICOURIER…`-apparaten van het bot-account dat zelf in dezelfde kamer zit. Het enige
dat mis was, is de naam van de claimed key; beide servers adresseerden de juiste apparaten.

**Wat de vraag wél opleverde.** Het federation-pad van `/user/keys/query` had in het geheel géén
federatietest (het antwoord dat een peer voor zijn versleuteling gebruikt stond alleen client-side
geborgd). Twee pins erbij, met elks rood bewezen door de fout in te bouwen:

* `TestOneBatchOfToDeviceMessagesKeepsEachUserWithItsOwnDevices` - één `m.direct_to_device`-EDU met
  twee gebruikers en per gebruik twee apparaten. De eigenschap is het *paar*: een boodschap aan
  `@bob / BOBONE` is alleen onder dat paar terug te lezen. Zonder `target_id` in de leesvraag leest
  `@carol` het apparaat van `@bob`; met een gehoiste gebruikersvariabele in `applyToDeviceEDU`
  krijgt `@carol` helemaal niets.
* `TestAKeyQuestionAboutTwoUsersOfOneServerKeepsThemApart` - een bevraging over twee accounts, elk
  met eigen apparaten, over de draad. Genest op `userIDs[0]` in plaats van `key.UserID` geeft exact
  het symptoom van de valse beschuldiging: *"de device key filed under @bob names @carol inside"*.


## Een wachtrij die niemand durft leeg te maken (2026-12-12)

De federatie-wachtrij van de levende server, gemeten met de SQL van `GET
/_lattice/federation/queue` zelf:

```
1553 items over 4 bestemmingen
   peer.example.org   1541 (509 pdu / 1032 edu)  oudste 141 uur  tries=968  volgende poging over 340 s
   drie anderen          4 elk (1 pdu / 3 edu)   oudste 124 uur  tries 838, 842 en 857
```

Eén van die drie is een server die deze machine zelf ontmanteld heeft; zijn vier items kunnen
nooit meer bezorgd worden en geen enkel code-pad vergeet ze. De startup-regel noemt al die
cijfers als één getal, dus een échte vastloper leest als ruis.

* **Kijken was al klaar, kwijtraken bestond niet.** De endpoint geeft per bestemming aantal,
  pdu/edu, oudste tijdstip, de transactie in flight, pogingen, volgende poging en laatste fout.
  `OutboxRepo.Prune(beforeTS)` stond intussen wél in het contract, mét het betoog ("een PDU die
  een dag niet bezorgd kon worden is een PDU waar de rest van de kamer voorbij is, en die is via
  de graaf van de kamer terug te halen") - maar zonder enige aanroep en zonder enige test. Zes
  dagen onbegrensde groei was dus geen besluit, alleen een ontbrekende regel code.
* **De vondst die er echt toe deed: een prune zonder de retry te mensen is een mislukking die
  zich herhaalt.** Een `OutboundTxn` bewaart zijn *eigen* payload ("zodat een poging opnieuw
  dezelfde bytes stuurt"). Rijgen de items weg en blijft de transaction, dan gaat precies wat zojuist
  weggegooid is bij de volgende poging weer de draad op. Eén assertie op `Outstanding(...)` na een
  drop dekt het; de mutation (retry laten staan) geeft "whose stored payload would go out again".
* **Besluit: de horizon is een vlag, niet een veeg.** `-federation-outbox-age`, default 24 uur
  zoals `Prune` beargumenteert, `0` betekent "lever of bewaar". De housekeeping rapporteert
  `federation_outbox_pruned` en `federation_transactions_retired` naast zijn zes andere aantallen.
* **En de handmatige drop krijgt een bonnetje**: `lattice federation-drop <bestemming> -yes`, met
  droge-run als standaard. Twee bestemmingen in bovenstaande tabel verschilden een paar letters;
  een drop op de verkeerde is een gat in de geschiedenis van een levende peer. Het receipt noemt
  aantal, de pdu/edu-split, oudste en nieuwste, wat bleef, en de transaction die met de lege queue
  meegaat (na hoeveel pogingen en met welke fout).
* **Wat de volgende uitrol automatisch doet**, staat hier zodat het geen verrassing is: bij de
  eerste maintenance-pass zijn al die 1 553 items ouder dan 24 uur en gaan ze weg, tenzij
  `-federation-outbox-age 0` op de server staat. Voor de gedimensioneerde peer is dat gratis; voor
  een peer die terugkomt betekent het dat het gat in de kamers via `/messages` of een re-join
  gevuld moet worden in plaats van uit deze wachtrij.


## De horizon werkte, de rapportage niet (2026-12-12)

v0.2.68 live om 15:32:45 CET (beeld `1af60fa665ea`, restarts 0; rollback `e1c3cbb6a5ac` =
0.2.67). De eerste onderhoudspass van het huishouden deed wat FL-1 beloofde:

```
1 553 → 325 items;  geen enkele rij ouder dan 24 uur over
qwatrix (onbereikbaar)  1 541 → 319, oudste 12-11 16:35 = precies binnen het venster
drie doden                  4 → 1 stuk (de verse presence-EDU van de herstart)
```

qwatrix loopt nu met ~14 EDUs per uur weer vol (presence-herhaling per 25 minuten over vijf
accounts), en de horizon houdt het op ongeveer één dag in plaats van onbegrensd - dat is precies
het verschil tussen een wachtrij die je durft te lezen en een getal bij het opstarten.

Twee rapportage-fouten kwamen bovendrijven doordat de cijfers van het commando niet bij de rauwe
tabel pasten. **Beide waren vertoon, geen verlies** - en beidegolden al vóór dit commando:

* `GET /_lattice/federation/queue` splitste events en ephemeral messages **altijd als 0/0**. De
  rij wordt uit één SQL-statement met aliassen gelezen (`… AS pdus`) en GORM's afkortingsregels
  maken van `PDUs` iets anders dan `pdus`, dus de kolom bond niet; `Items`, `oldest_ts` en de
  velden van de transaction in flight bonds wél, dus het rapport zag er aannemelijk uit. Op de
  levende server stond "318 item(s), 0 event(s) / 0 ephemeral" terwijl de tabel 110 pdu en 212
  edu kende. Een drop wordt besloten op precies die verdeling, dus dit was de gevaarlijkste van
  de twee. `column:`-tags vastgezet en `TestTheQueueTellsEventsAndEphemeralApart` (2 pdu + 3 edu,
  rood gezien als 0/0). De eerdere FL-1-metingen in dit document komen uit rauwe SQL en kloppen.
* Het onderhoudsrapport noemde zijn eigen nieuwe aantallen niet: het veld zat in de struct, de
  logregel was niet meegenomen. Die zegt nu ook `N federation queue item(s) older than 24h0m0s
  (M transaction(s) in flight retired with an empty queue)`, plus de media-reserveringen die er
  ook al niet stonden.
* **Niet gevonden, wel vastgehouden:** de vier transactions in flight van de doden leven nog
  (861, 864, 880 en 990 pogingen) omdat elke bestemming direct na de pass weer een verse EDU
  kreeg - de rij is dus niet leeg en `RetireEmptyTransactions` laat ze met opzet staan. Wat ze
  meedragen is dezelfde content die er net uit ging; een peer die terugkeert krijgt daarmee alsnog
  wat hij miste. Pas een handmatige `lattice federation-drop <bestemming> -yes` retirement ze af,
  en dat is de bedoeling: dat is een besluit met een bonnetje, geen bijwerking van het veegwerk.


## Wat "oldest" eigenlijk moest betekenen (2026-12-12)

Na de uitrol van 0.2.69 stond in de lijst: `qwatrix 318 item(s), 110 event(s) / 209 ephemeral,
oldest 2026-12-06 15:41:54` terwijl de rauwe tabel als oudste rij 12-11 16:35 kende. De splitsing
klopte nu dus wél - en de *leeftijd* niet.

* `States` voegt twee lezingen samen: de wachtrij per bestemming en de transactions in flight.
  De samenvoeging nam het **kleinste** tijdstip van de twee, en een transaction draagt zijn eigen
  starttijd. Daarmee leek een bestemming die een uur geleden verse post kreeg zes dagen oud, en
  dat is precies het getal dat een operator leest als "de horizon heeft dit gemist". Nu: `OldestTS`
  is het oudste ding dat nog in de wachtrij staat, en de leeftijd van de poging is een eigen veld
  (`txn_created`), want die verklaart een pogingenteller van 861.
* Dezelfde samenvoeging sorteerde op **alfabet**, terwijl de toezegging (`FederationQueue`: "per
  server, oldest work first") en de kop van het command iets anders beloven. Sort is teruggezet op
  oudst wachtend werk, naam als bandbreedte.
* Een val die ik zelf ingebouwd had tijdens het repareren: de SQL-rij draagt de txn-id wél (hij
  `LEFT JOIN`tegen `outbound_txns`) maar geen starttijd, dus eenblote toewijzing schreef de echte
  leeftijd met nul over. De toets zag het onmiddellijk (`the report loses the age of the attempt
  itself (0)`).
* ** Procesles, tweede keer:** `git checkout internal/persist/federation.go` om een mutatie
  ongedaan te maken gooit ook het oncommitterde werk weg - dezelfde val als FINDINGS 2026-12-11
  (T101). De fix is niet "voorzichtiger zijn" maar de volgorde: mutaties in een
  *aparte* kopie van het bestand, of committerd werken, en herstellen met `git diff`-bewijs in
  plaats van een terugdraa-commando op een bestand dat ook nieuw werk bevat.

## De veeg die de naam behield (2026-12-17)

"Ik zou graag bellen willen fixen" bleek geen kwaliteit-vraag maar een 500. De levende server
had het antwoord de hele tijd zelf geschreven: **elke** `POST /_matrix/client/v1/rtc/livekit/get_token`
sinds de start van het beeld van 12-13 antwoordde `M_UNKNOWN: internal server error: duplicated key
not allowed` — 42 van de 42 pogingen, en nul daarbuiten. De cliënt noemt dat "Call is not
supported" / "waiting for media"; de camera had er niets over te zeggen.

De keten, gereconstrueerd uit de tabel en de log:

* `live_kit_rooms` is het ledger van LiveKit-kamers die deze server maakte. De reconcile-veeg
  (`Forget`, eenmaal per minuut, horizon 24 h) ruimt namen van kamers waar niemand meer naar
  vroeg. Het model draagt `gorm.Model`, dus `Delete` is een **soft delete**: de rij wordt
  onzichtbaar voor élke lezing, maar de unieke index op `name` blijft bezet.
* De LiveKit-kamernaam is een hash van `(room_id, slot_id)` — afgeleid, niet gekozen. De volgende
  call in dezelfde Matrix-kamer vraagt dus exact die naam opnieuw op: `First` vindt niets (de ghost
  filtert uit), `Create` botst op de ghost, `Touch` geeft de botsing door als interne fout, en de
  call is dood vóór de eerste toon.
* Het veldbewijs staat in de gekopieerde database: de rij van `!phWiIiQPMGzqTLIcJt` is gemaakt
  12-06 18:07, voor het laatst ververst 12-06 18:40, **ge-delete 12-07 18:40:40** — de veeg die
  de naam voor altijd bezette. RT-6 bevestigde Web↔Web-calls op 12-06; de calls waren dus niet
  "instabiel", ze waren sinds 12-07 dood, en niemand las de log van de mislukte pogingen.
* `live_kit_seats` had dezelfde constructed, nog erger: `ForgetSeat`/`ForgetRoom` hadden géén
  enkele aanroeper (de comment "bounded to the calls in progress" was een belofte die niets
  hield), dus dort daar niets — tot de eerste die hem wél aanroept precies dezelfde ghost legt.

De reparatie past in de huisregel die OP-6 alanschreeuwt: **"soft delete is a standing trap."**
Een ledger-rij van dit soort is niets waard ná de token die hem nodig had — de veeg goes hard
(`Unscoped`), en `Touch` van beide tabellen geneest een ghost die een ouder beeld achterliet
(bestaande databases, waaronder deze, hebben die rijen nú). De twee aanroepers die er iets aan
hebben: `get_token` wordt weer 200, en de reconcile-pass beoordeelt een opnieuw gezette seat weer
als de zijne in plaats van als die van een vreemde.

Bewijs, rood vóór groen gezien: `TestACallInARoomTheSweepAlreadyForgottenStillGetsAToken` (rood:
`got status 500 ... want 200`, exact het veld-foutje) en `TestASeatRewrittenAfterTheSweepIsStill-
Judged` (rood: dezelfde 500; na de ruim-reparatie zou hij falen op "the pass removed []"). De
klok-beweegbare variant van de LiveKit-opstelling (`liveKitClockServer`) maakt de dag steekproef-
baar in plaats van gewacht.

Wat de zoektocht verder opleverde, allemaal meetpunt:

* **RT-8 is al waar, en de voorgestelde reparatie was verkeerd.** MSC4354 zoals merged (2026-10-20)
  zegt letterlijk: "There is no mechanism for sticky events to expire earlier than their timeout
  value"; vervanging door `(sender, type)` is er expliciet *future work*, en het addendum noemt als
  remedie dat de cliënt de leave zélf sticky stuurt — wat beide SDKs doen. Synapse meten (PR
  #19365, `sticky_events`): er wordt niets gedeleted bij een nieuwe sticky event, alleen een
  achtergrond-ruiming van *verlopen* rijen. De groene `TestReconcileClearsASeatWhoseClaimHasEnded`
  (ontskipd, en bewezen rood door de claims weer oudst-eerst te lezen) is precies de nieuwste-
  claim-wint-regel die de pass al sinds 12-06 heeft.
* **RT-1's aanname is gemeten en valt weg.** Synapse' `/state`-PUT pars geen sticky parameter —
  stickiness zit daar alleen aan `/send` en aan de delayed-event-body (waar `state_key` +
  `sticky_duration_ms` juist níét mogen). Element schrijft `org.matrix.msc3401.call.member` op
  `/state` in het Legacy-dialect, en dat kent geen stickiness; Lattice leest het via L1 met diens
  eigen `expires`. Een sticky `/state` zou een dialect toevoegen dat de referentie niet spreekt.

## De vlag die het dialect bepaalde (2026-12-17, tweede bevinding)

Uitgerold, ghost gerepareerd, en toch: "disconnected from call" zodra Element X op de phone
joinde. De LiveKit-log gaf de vorm: de phone kreeg token en RTC-sessie (grants correct,
`CanPublishData: true`), en **160 ms later** vertrok hij uit zichzelf — `CLIENT_REQUEST_LEAVE`,
`sessionDuration 0s`. De kamertabel ernaast: de Mac (`@pico`) schreef élke claim in het legacy
dialect `org.matrix.msc3401.call.member`, er bestond géén enkel `m.rtc.member`-event, en de
roestige state van eerdere vergaderingen stond er nog bij.

De keten was geen bug in de gate maar een **ontbrekend woord in `/versions`**:

* matrix-js-sdk (`UNSTABLE_MSC4354_STICKY_EVENTS`, client.ts:571) en Element Call
  (`matrix_rtc_modes.md`: "The Matrix 2.0 option is disabled if the homeserver does not support
  sticky events") schakelen sticky-lidmaatschap pas in als de server `org.matrix.msc4354`
  noemt. Lattice implementeerde stickiness volledig (ontvangen onder beide spellingen, sync-sectie,
  federatie-catch-up) maar noemde het niet — en zweeg daarmee zijn eigen beste feature dood.
* Het gevolg splitste één huiskamer in twee dialecten: de Mac bleef in `compatibility` en
  schreef legacy state; Element X spreekt alleen sticky en **weigert een kamer met live legacy
  members** — vandaar de leave na 160 ms. (Deze toedeling hield niet: zie het vierde bevinding
  verderop — de telefoon-weigering was een machtigingsniveau, geen dialectkeus.) De kamers van
  12-06 (RT-5/RT-6, Web↔Web) werkten
  juist doordat álles legacy was.
* De vlag is geen cadeau maar een belofte die deze server houdt; de assertie staat in
  `TestVersions` en is rood gezien vóór de vlag ("unstable_features does not advertise
  org.matrix.msc4354"), met dit veld-foutje erboven geschreven.

Wat de uitrol hiervan verandert is meetbaar, niet te geloven: schrijven beide kanten
`m.rtc.member`, verdwijnt de legacy-claim uit de state en begint L1 (LEGACY.md) af te tellen
naar zijn exit. Wat het niet oplost: een Mac met een te oude Element Web blijft legacy
schrijven — dan zegt de `/_lattice/legacy`-teller dat, en is de client de volgende die omhoog
moet, niet de server.

## Het lege object dat de call verstikte (2026-12-17, derde bevinding)

De belknop zelf gaf twee nieuwe storingen, allebei vóórdat er iets de server bereikte
(in de log geen enkele request meer na 10:14, terwijl de pogingen 12:0x plaatsvonden):
Element X greyed de knop uit in de DM, en Element Web zei `Couldn't start call!
Invalid ICE server configuration.: SyntaxError: Failed to construct
'RTCPeerConnection': ICE server parsing failed: Empty uri.`

* De fouttekst staat in matrix-js-sdk `src/webrtc/call.ts:2248` — dat is het **legacy
  1:1**-pad, niet MatrixRTC. Dat pad vraagtom TURN-configuratie en botste daar op dit
  adres.
* De mechanismen zijn na te lezen in twee bronnen die samen één vonnis vormen.
  `synapse/rest/client/voip.py`: een Synapse zonder TURN draait antwoordt `200 {}` —
  een **leeg object**, geen sleutels. `matrix-js-sdk/src/client.ts:6248`: de cliënt test
  `if (res.uris)`, en een lege array is **truthy** in JavaScript. Lattice antwoordde
  bewust `{"uris": [], "ttl": 86400, ...}` — dus waar Synapse "geen TURN" fluistert
  (uris afwezig, falsy) schreeuwde Lattice "TURN geconfigureerd, maar dan leeg", bouwde
  de cliënt `iceServers: [{urls: []}]` en weigerde Chrome elk ijzer met een lege uri.
* De fix is dan ook geen reparatie maar een taalcorrectie: `handleTurnServer` schrijft
  nu `matrix.Object{}`, exact zoals de referentie-implementation. De test die dit afdwingt
  (`TestThirdPartyAndTurn`) was rood gezien vóór de fix, met de gemeten tekst eronder.
* Wat dit wel en niet oplost: de ICE-crash is weg — legacy 1:1-bellen van de Mac against
  dit adres faalt nu rustig zonder knal, en de Group Call (Element Call, LiveKit) raakt
  dit endpoint nooit. Wat overblijft is de client-kant: een Element X kan een legacy 1:1
  niet ontvangen (element-x-android #3937), en zolang de Mac het legacy dialect schrijft
  blijft de telefoon een room met live legacy members weigeren — dat is de versievraag
  uit het bevinding hiervoor, niet die van dit adres. (Ook deze voorspelling werd later die
  dag vervangen door het vierde bevinding.)

## De machtigingslijst die het belletje verbood (2026-12-17, vierde bevinding)

Na de uitrol van 0.2.73: bellen tussen twee Element Webs werkt, de telefoon blijft disconnecten
en zijn bel-icoon is ausgegraut. Beide bevindingen hierboven (dialect, en de overgebleven
legacy-claims) schreven die verschijnselen toe aan de split tussen `org.matrix.msc3401.call.member`
en `m.rtc.member`. De state van de kamers zelf gaf het antwoord — en dat was geen dialect:

* `m.room.power_levels` van `!gi6f8…:matrix.enimatek.nl`, de DM waarin de telefoon en de Mac
  bellen: `{"users": {"@pico": 100}, "users_default": 0, "state_default": 50, "events": {}}`.
  Het account op de telefoon (`@enimatek`) ontbreekt in `users` en staat dus op **0**.
* Lidmaatschap van een call — sticky `m.rtc.member` óf legacy `org.matrix.msc3401.call.member` —
  is een **state-event**, dus `state_default` 50 vereist. De telefoon mag geen van beide
  dialecten schrijven, ongeacht wat de server adverteert.
* Dat verklaart beide storingen in één: de join via de webcall haalde LiveKit wel (token, grants,
  sessie — de server poort niet op PL), schreef daarna zijn eigen claim niet (toedeling: de cliënt),
  en vertrok — `CLIENT_REQUEST_LEAVE`, `sessionDuration 0s`, tweemaal om 10:50:21 en :22 in de
  SFU-log. En Element X greyt de startknop wanneer de gebruiker `m.call.member` niet mag schrijven
  (element-meta #2229: „current user power level >= power level required for m.call”).
* Naar alle vier de pico-DM’s gekeken: in élke ontbreekt `@enimatek` in `users`. De telefoon heeft
  op deze server dus **nooit** in een call gekund; de Web↔Web-bellen van vandaag werken omdat
  `@pico` overal 100 is. De state is gemigreerd zoals deze van Synapse meekwam — hier is niets
  kapotgemaakt, hier is nooit iets gerepareerd.
* De weigering belandde niet in de log: Lattice schrijft 5xx op zijn stderr, de 403-cliëntfouten
  van de telefoon zijn er niet. Wie een disconnect onderzoekt die er niet is, moet de state lezen.

Herstel is één kliks in de Mac-Element-Web (gebruiker @pico: kamer → instellingen →
gebruikers/bevoegdheden → @enimatek beheerder), en geen regels code. Test na die grant opnieuw;
pas als de telefoon dan nog na 0 s vertrekt, herleeft de vraag uit het tweede bevinding of de
per-member-encryptie (`m.per_member`, MSC4143) van de sinds 13 december openstaande slot de
sleuteluitwisseling tussen de twee RTC-stacks haalt.

## Het gesprek draaide op het oude dialect en niemand merkte iets (2026-12-17, vijfde bevinding)

Na de grant van `@enimatek` naar 100 in de pico-kamers (client-call door de brug als @pico, geen
code): bellen werkt, in beide richtingen, mét video. Dat is de bevestiging van het vierde bevinding —
en tevens het vonnis over de theorieën die eraan voorafgingen:

* De kamertabel na twee goede gesprekken toont uitsluitend `org.matrix.msc3401.call.member`-events,
  van beide accountes, en géén enkel `m.rtc.member`. Het hele huishouden draaide dus al die tijd op
  het **legacy** call-dialect (`compatibility`), web én telefoon.
* Daarmee is de aanname uit het tweede bevinding — „Element X is sticky-only en weigert een kamer
  met live legacy members” — **onjuist bewezen**: Element X joinde en belde hier probleemloos tegen,
  en mét, legacy claims. De `CLIENT_REQUEST_LEAVE` was nooit een dialect-weigering; het was, precies
  zoals het vierde bevinding mat, het ontbreken van de machtiging om die claim zelf te schrijven.
* Ook de slot die sinds 13 december open staat met `m.per_member`-encryptie bleek onschuldig: de
  sleuteluitwissing tussen de twee RTC-stacks werkte gewoon. Wat ik in het derde en vierde bevinding
  als „volgende verdachte” aanwees (per-member-encryptie, Mac-dialect, Matrix-2.0-modaliteit) is
  nooit nodig geweest.
* Les voor de logboek-lezer: drie opeenvolgende bevindingen (dialect-vlag, TURN-vorm, en de
  aanhoudende dialect- hypotheek) waren stuk voor stuk waardevolle, meetbare correcties aan de
  server — maar de klacht van de gebruiker werd door géén daarvan opgelost, want die zat in één
  power-level-rij in de state van de kamer. Wie een disconnect ziet, leest eerst `m.room.power_levels`
  en de `state_default` van de call-event-types, en dan pas `/versions`.

Wat blijft: de `m.rtc.slot` van 13 december staat nog steeds `open` op nul live members — onschuldig
voor het bellen, maar het is een spook van dezelfde soort als het `livekit_rooms`-rij uit het eerste
bevinding. RT-13 sluit hiermee af op de power-level-oorzaak; RT-2 (L1, legacy-dialect) telt verder,
nu met het bewijs dat deze server het legacy-dialect nog echt nodig heeft: dit hele huishouden belt
ermee, en het werkt.

## De som die twee scholen lazen (2026-12-17, zesde bevinding)

Een niet-te-ontsleutelen voorbeeld-event (`vgTna4rY…` in `!cnHNs…`) leidde naar de back-up: die
sessie **staat in de server-backup** (`@enimatek`, versie 2, 2233 stuks) en de endpunten antwoorden
braaf - met per kamer alleen `sessions`.

* De specificatie (en Synapse) lezen een accountsom als `{rooms: {!kamer: {total: N}}}`;
  ruma - en dus elk rust-apparaat - deserialiseert `{rooms: {!kamer: {sessions: {sid: …}}}}`.
  Lattice koos ruma's vorm en noemde `total` niet. Een cliënt die op de specificatie bouwt,
  telt dan overal nul en hoeft de kamer dus nooit op te vragen; een rust-cliënt die `total`
  mist, er net zo doorheen komt. Het antwoord is nu beide spellen tegelijk, zoals het adres
  ook `first_known_index` en `first_message_index` allebei schrijft. Test eerst rood gezien.
* Wat dit op zichzelf niet verklaart: Smaltino heeft na de verificatie de back-upsleutel
  nooit opgehaald - de gedeeltelijk leesbare geschiedenis is live-delen, geen herstel. De
  server kant is toen gemeten: met een eigen token op een eigen back-up levert Lattice exact
  het antwoord dat ruma verwacht. Wat rest is de vraag of de verificatie de `m.megolm_backup.v1`
  heeft meegedeeld en of Smaltino daarna "zet back-up aan" doet; dat is client- en
  gebruikerswerk, en de console van de cliënt is daar de getuige van.

## De banner die bleef staan (2026-12-17, zevende bevinding)

"Bij Synapse lees je op web een bericht en verdwijnt de notificatie van je mobiel; hier
blijft-ie staan." Dit is geen client-truc: op het moment dat iemand een receipt of read marker
zet, klopt de old server opnieuw aan élke push gateway met een body die over géén event gaat -
`{"id":"", "type":null, "sender":"", "counts":{"unread":N}}` (`HttpPusher._update_badge`,
aangeroepen door `PusherPool.on_new_receipts`) - en een app die het aantal ziet dalen ruimt
zijn banner op. Synapse noemt die push in een comment "largely redundant"; de telefoons niet.

* Lattice had de notificatie-kant volledig (regels, tweaks, counts per kamer, retry) en miste
  deze halve kant volledig: na `POST /receipt/…` en `POST /read_markers` gebeurde er tegen de
  gateway niets. Een telefoon die voor een bericht was gewekt, toonde de banner tot de app zelf de kamer
  opende en reconcileerde.
* Het antwoord is twee minuten werk met een val erin: het aantal wordt opnieuw gerekend uit
  dezelfde `unacknowledgedCounts` die de notificatie zelf ook gebruikt, en het onthouden van
  "dat zag de gateway al" mag óveral winnen, behalve ná een nieuwe notificatie - want
  "alles lezen, nieuw bericht, op web lezen" rekent dan wéér nul, hetzelfde getal dat de map
  al zag, en dat zou de nieuwe banner laten staan. Dus: onthouden per
  (gebruiker, gateway, formaat), vergeten zodra er een echte notificatie voor die groep langs
  komt. Rood gezien: "after the read receipt no badge update reached the gateway".

## De gast die op "uitgenodigd" bleef staan (2026-12-26)

"Ik heb iemand uitgenodigd in een kamer waar ik zelf eerst in werd uitgenodigd; in Element X
staat ze bij de leden, maar ze blijft uitgenodigd, kan niets sturen en ziet niets."

* Gemeten op de live server, uit een kopie van de database: kamer `!<room-id>`, de uitnodiging
  voor `@family-b` om 10:40:55 UTC (`$pOeS70tWQ…`), daarna geen enkele `join` van dat account -
  en wél een rij in `sliding_sync_rooms` voor haar Element X iOS-verbinding met `sent=1` en een
  `ack_pos` voorbij de uitnodiging. De uitnodiging was het apparaat dus binnengekomen; de
  cliënt maakte er geen uitnodiging van.
* Wat er op de draad stond: de gelaagde staat onder `stripped_state` alleen - de naam die
  MSC4186 sinds 2026-06-29 (ffc54bc, "Rename invite_state to stripped_state") schrijft.
  De matrix-rust-sdk die in Element X zit (matrix-sdk-base 0.19,
  `response_processors/room/msc4186/mod.rs`) leest echter `invite_state`, en zijn regel is:
  "No invite state events" → `get_or_create_room(room_id, RoomState::Joined)`. Zonder dat veld
  *archiveren* ze de kamer als binnen met geen enkele staat: een lege kamer in de lijst, waar
  niets te lezen en niets te sturen is (de server wijst haar berichten terecht af) en dat
  accepteren wordt nooit aangeboden - bij de uitnodiger blijft de naam op "invited" staan.
* Dit verklaart waarom dezelfde uitnodiging op een v2-`/sync`-cliënt (Element Web, Smalt)
  wél zichtbaar en te aanvaarden was: daar heet het veld al jaren `invite_state`.
* Het antwoord: een uitnodiging én een knock reizen nu onder állebei de namen - de cliënt
  beslist "uitgenodigd" aan de aanwezigheid van het veld, dus weghalen kan niet; een
  geweigerde uitnodiging wordt onder `invite_state` níét meegegeven, want dezelfde regel zou
  die als een verse uitnodiging terug op de lijst zetten. Eerst rood gezien:
  "carries no invite_state, so a stock client files it as a joined room with no state and
  never offers to accept". Groen: `TestAnInvitationNamesItsStrippedStateAsStockClientsReadIt`.
* Veldbewijs geleverd met de uitrol (v0.2.76, live 2026-12-26 16:45 UTC): twee wegwerp-
  accounts op `matrix.example.org` - de uitgenodigde ziet de kamer nu onder állebei de namen
  (`invite_state` met `m.room.create`, `m.room.member`, `m.room.join_rules` naast
  `stripped_state`) en zijn `join` slaat (200); beide accounts daarna gedeactiveerd. De
  hangende kamer van `@family-b` herstelt zodra haar Element X opnieuw opent (één nieuw
  bericht in die kamer werkt ook); dat laatste ooggetuigenverslag is nog tegoed.
