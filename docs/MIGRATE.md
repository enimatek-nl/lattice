# Moving people off a Synapse — the runbook

`lattice import-synapse` copies the accounts of a Synapse homeserver into Lattice, so that the
people on it keep the identity they already have: the same user ID, the password they already type,
the devices and keys that make encrypted messages work, the key backup, and the account data that
holds their secret storage, their ignore list and their filters.

This file is the order of operations. [IMPORT-PLAN.md](IMPORT-PLAN.md) is why each step exists and
what was measured in Synapse's schema; [FINDINGS.md](FINDINGS.md) holds the oddities found in real
databases. Read this one while working, that one when something is surprising.

Everything below was rehearsed against a live Synapse (6 accounts, 60 devices, SQLite, schema 95)
into a throwaway database. The source is opened read-only in code — `mode=ro` — so no run of this
command can write to the database it is reading.

## What you are agreeing to

The import is a **takeover**. An account's identity is its user ID, and device keys, cross-signing
keys and a key backup's `auth_data` all name that ID in signatures this server cannot re-make. So:

* Lattice runs as the source's domain (`-server-name matrix.example.org`), and
* the Synapse that served that domain stops, and
* the accounts keep their MXIDs. `@we:matrix.example.org` stays exactly that.

A run whose `-server-name` is not one of the source's domains refuses to write and says what to do
instead. If you want a *new* identity instead — `@we:lattice.example.org` succeeding
`@we:matrix.example.org` — then the keys, the secrets and the backup cannot come along at all, and
you want `-skip keys,backup,account` rather than this runbook.

Two things follow from the domain being the same, and both are easy to get wrong:

* **Do not let both servers answer for the domain at once.** Federation peers cache device lists,
  presence and room state under a server name; two answers for one name means peers keep whichever
  they saw last and neither is wrong from their side. Stop the Synapse before the run that moves
  keys, not after.
* **Start Lattice after the import, not before.** The source published stream positions under this
  same domain — the one that matters is the device-list position, `1211` on the server this runbook
  was rehearsed against. A peer that has already seen `1211` files a lower number as stale and never
  asks again, so the imported rows are seeded above the source's positions and this server's own
  counter has to begin above them. The run prints the number it started from and says so.

## Before you start

| | |
|---|---|
| Storage | Synapse must be on SQLite. A PostgreSQL DSN is not read; the source is a file. |
| Where | Synapse's `database: args: database:` in `homeserver.yaml` is the path, as the container sees it. |
| Enough disk | A copy of the database plus a Lattice database of its own, in the directory `-db` points at. |
| The pepper | If `password_config.pepper` is set, you need its value, and the server needs it later. |
| A way back | The Synapse's own backup, taken before any of this, and the container or unit that can start it again. |

`-dry-run` writes nothing, including when the database named by `-db` does not exist yet. It is
always the first command.

## 1. Make a consistent copy

A Synapse that is running has a write-ahead log. `cp` of `homeserver.db` while it is up can copy a
database split mid-checkpoint — and a corrupted copy looks like an empty account, not like an error.
The online backup API copies over a read-only connection, so the source is not written and Synapse
does not have to stop for this step:

```sh
python3 - <<'PY'
import sqlite3
src = sqlite3.connect("file:/data/db/homeserver.db?mode=ro", uri=True)
dst = sqlite3.connect("/tmp/homeserver-copy.db")
src.backup(dst)
dst.close(); src.close()
PY
```

Inside a container, run it there (`podman exec -i <synapse> python3 -` and feed the same script).
The copy holds password hashes, access tokens and key material. Treat it as the secret it is and
delete it at the end.

## 2. Read the report

```sh
lattice import-synapse -source /tmp/homeserver-copy.db -db /var/lib/lattice/lattice.db \
  -server-name matrix.example.org -all -dry-run
```

The report answers, in this order: whether this is a takeover and of which domain; which sections
this build writes and which it only reports on; and per account, how many devices, keys, one-time
keys, fallback keys, cross-signing keys, signatures, backup versions and sessions, account-data
types, push rules, pushers, filters and tokens the source holds. Then the two things that decide
whether you continue:

* **the drop report** — every count of what was *not* taken, with the reason next to it. Dehydrated
  devices, superseded cross-signing rows, backup versions the person deleted, push rules that name
  neither a match nor an action, expired tokens, tokens that act as another user. None of these is a
  mistake; all of them are things you would otherwise look for and not find.
* **the stream positions the source published**, which is the number this server has to start above.

`-json` gives the same report for a script.

## 3. One account, for real

Take the account you can inspect afterwards — usually your own:

```sh
lattice import-synapse -source /tmp/homeserver-copy.db -db /var/lib/lattice/lattice.db \
  -server-name matrix.example.org -user alice
```

In a terminal this asks you to type the domain, because what it is about to do is make this server
that domain. `-yes` skips the question for a script.

Then sign in as that account **against the new server** — the password is the one from the old
server, and `-sessions` means a client that was already signed in stays signed in:

* the session list looks the same (device IDs came along);
* `/keys/query` of your own user returns the keys you had;
* the account data is there: your ignore list, your direct-message rooms, your tags;
* and if the account has secret storage, unlock it. This is the test that matters most, and it is
  the one that fails quietly: a missing `m.secret_storage.*` row or a key backup whose `auth_data`
  was signed by a master key that is not here produces no error anywhere, only a client that will
  not unlock.

## 4. The rooms, and the first request

The sections so far write the person's own data. Which channels they are in is a section of its own —
`rooms` — and it is the one that decides whether the move is noticed at all:

* the memberships the source counts: joins, pending invites, and the rooms they left (kept as left, so
  the window of a room someone departed still reads);
* each room's **current state**: the create event, join rules, power levels, history visibility, name,
  encryption flag, and the membership event of every member — as the source's own bytes, because an
  event's id is a hash over them;
* and the *other* members' rows, which is what a message has to go to: a server that does not know
  `@peer:other.example` is in the room has nobody to push to, and a channel where nothing arrives is
  worse than an empty one.

What does not come by default is the room's **history**: without `-history-since` a migrated room shows
its new messages and stops where the import began. That is a flag away (section 4b), and the window's size
is knowable in advance — `-dry-run` says how many events and how many megabytes. Say what you chose before
the cutover (section 9), because a person discovering an empty scroll-back blames the move, not the flag
you did not pass.

The first request a carried client makes is worth understanding too, because it looks like a failure and
is not. A client that was never logged out sends the position it synced at on the old server, which this
server cannot read. The answer is `M_UNKNOWN_POS`, and the client reacts by throwing the token away and
syncing from the start: one extra full sync, after which the positions are this server's own.

## 4b. Content and the conversation

Two sections belong to the server rather than to a person, so they run after the accounts and are chosen
by their own flags. Both are opt-in because each can carry a great deal more than a migration of rows.

**Content.** A media reference is `mxc://<server>/<media id>`, and a takeover keeps the server part, so
the bytes can be written **under the id Synapse gave them**. Nothing is rewritten and nothing is renamed:
every `mxc://` inside the imported state, in room avatars and in account data resolves on this server
afterwards.

```sh
lattice import-synapse -source /tmp/homeserver-copy.db -db /var/lib/lattice/lattice.db \
  -server-name matrix.example.org -user alice -yes \
  -media avatars -media-store /opt/storage/synapse/media_store
```

| `-media` | what it takes | measured on a real source (3 345 own uploads, 1 057 files, 383 MB on disk) |
| --- | --- | --- |
| `avatars` | only what the imported state and account data point at | **43 files, 1.6 MB** |
| `recent` | the `-media-since` window, plus every avatar whatever its age | 90 days: 608 files, 248 MB |
| `all` | the whole `local_content` tree | 1 057 files, 380 MB |
| `none` | nothing (the default) | — |

Read the dry run before the write: it prints how many of how many files would travel, the byte total, and
one line per reason something stayed behind. Four of those reasons are worth knowing in advance:

* **`its file is gone from the store`** — Synapse's table claimed 3 345 uploads where its disk held 1 057
  files (1 179 MB recorded, 383 MB present). The walk goes file-first and reports a row with no file
  rather than writing empty content. If an avatar the state points at is among them, the run names it.
* **`a url_cache preview, which belongs to the site the link names`** — 26 rows are previews Synapse
  fetched for somebody else's link. Not your content, not carried.
* **quarantined content** never travels; an admin said do not serve it.
* **thumbnails and remote caches** (152 MB and 4 GB on that box) stay: this server generates its own
  thumbnails and caches other servers' content on demand.

The cost is Lattice's own, and it is a directory now: `-media` writes the bytes into **this server's
content store**, which is a file under `-media-path` (default: a `media` directory beside `-db`, so on a
container that mounts `/data` the media travels with the database and every backup that takes `/data`
takes it too). `-media-max 500MB` bounds the run, and files are taken newest first so a cap keeps what a
person is most likely to open.

**A server that already holds content moves it with one command.** `lattice media-unspool -report` says
what would move; `lattice media-unspool -sweep` moves it and afterwards removes files no row claims and
counts rows whose file is gone. Each file's SHA-256 is verified against the bytes it replaced before its
row is rewritten, and a row whose file does not verify is left exactly as it was and named. Media ids do
not change, so nothing in a room or a client cache has to. Then `lattice media-unspool -vacuum`, with the
server stopped, gives the freed pages back: emptying the blob column does not shrink the file, because
SQLite keeps freed pages for reuse. Measured on the two live instances on 2026-12-07: 50 pieces and
8.4 MB out of `lattice.cybertim.net` (database 18.3 MB to 9.1 MB, 0.21 s), 8 pieces and 909 kB out of
`matrix.enimatek.nl` (11.0 MB to 10.1 MB), every sampled download byte-equal against the row's own hash
before and after.

**The one way to get this wrong quietly** is passing `-media-path` to the import and not to the server,
or the other way round: the rows arrive, the ids are right, and the bytes sit in a directory nobody
reads. Both commands derive the same default from `-db`, so the safe move is to pass nothing on either
side. If a deployment does name a directory, name the same one in both, and check afterwards with
`GET /_lattice/media` (admin): `backend` says where the server looks, `storage` counts the rows per
place, and a server reading a row that names a file it cannot find says so in the log and counts it.

**The conversation.**

```sh
lattice import-synapse … -history-since 90d
```

This carries the messages of the rooms the run imported into, as ordinary timeline events, from the
source's `events` and `event_json`. Positions come from this server's own counter, redactions in the window
are applied, edits and thread relations keep what they point at, and the graph ends are repaired so that
the next message sent there attaches to one place instead of forking the room. Nothing is notified: history
is not an event that just happened.

Sizes on the same source, over the 16 rooms five accounts share: 30 days is 9 215 events / 18.5 MB, 90 days
19 277 / 26.5 MB, a year 62 393 / 61.7 MB, everything 85 633 / 83 MB. So the reason rooms open empty was
never size.

Two honest limits. A redaction whose target predates the window destroys nothing here, and the run counts
those (`redaction(s) whose event stayed behind`): the older copy stays readable on this server, and the cure
is a wider window. And imported events keep the **old server's signing key** — see section 9.

`-verify` does not yet answer questions about content or the window: it compares the sections that are per
account. The report lines of the run itself, and the counts in the database afterwards
(`select count(*), sum(size) from media`), are what to check for now.

## 5. Check both sides with `-verify`

```sh
lattice import-synapse -source /tmp/homeserver-copy.db -db /var/lib/lattice/lattice.db \
  -server-name matrix.example.org -user alice -verify
```

`-verify` reads the source and this server and asks the same questions per account: is every real
device here, does every device key still verify against its own self-signature, is the *current*
cross-signing key of each usage the same key, is every account-data row byte-equal, is every
non-deleted backup version here with the same `auth_data` and the same sessions, does every push
rule still say what it said, is every pusher's gateway URL the same, are the saved filters under the
ids clients hold, and does every importable token still work?

It writes nothing, and **it exits non-zero on any difference** — which is what makes it usable as
the last step of a script:

```sh
lattice import-synapse … -verify -all -sessions || { echo "migration incomplete"; exit 1; }
```

`-json` reports the same verdict as one document, with `ok` at the top and per-account `checks`.

**A difference and a note are different things and this is deliberate.** A difference is something
missing, changed, or present here that the source never had. A note is a difference the migration
expects:

* a one-time pool that got smaller, because the person's own devices hand keys out with every
  encrypted message — a check that failed on this would be right for a day and useless after it;
* fallback keys left behind when a device uses the same key ID twice (this server stores pool and
  fallback keys in one table under one unique index; the index fix is queued in
  [TODO.md](TODO.md));
* dehydrated devices, superseded cross-signing rows, deleted backup versions, tokens that expired or
  acted as another user;
* a hash still in Synapse's form (the pepper section below).

The one direction that is always a difference is a target that has **more** than the source: keys
cannot appear from nowhere, and a session token this server holds and the source never had is a
credential nobody migrated.

## 6. The cutover

In order:

1. **Stop the Synapse.** Its container or unit, however you start it. It stays down; if you restart
   it later, it will write stream positions this server does not know about.
2. **Import everything** into the database Lattice will run on:
   ```sh
   lattice import-synapse -source /tmp/homeserver-copy.db -db /var/lib/lattice/lattice.db \
     -server-name matrix.example.org -all -sessions -yes
   ```
   A database that does not exist yet is created here, including its parent directory — this
   command is also how you initialise a homeserver from an existing one.
3. **Verify**: `-verify -all -sessions`, exit code 0.
4. **Repoint the domain**: `.well-known` delegation or the DNS SRV records for
   `matrix.example.org`, and the client trusted-hosts/`client-resource` files, to this server.
   A client that had the old server's URL cached needs the new one; that is a client-side story,
   not an import one.
5. **Start Lattice** with `-db`, `-server-name matrix.example.org`, and — if there is a pepper —
   `-synapse-pepper` or `LATTICE_SYNAPSE_PEPPER`.
6. **Ask peers.** Nothing in this build sends `m.device_list_update` for imported keys yet
   ([IMPORT-PLAN.md](IMPORT-PLAN.md) numbers that step), so a peer's cache of this domain updates
   when one of these devices next uploads a key. The run says this out loud rather than letting you
   watch a peer send encrypted messages to keys it no longer has. The observable tests are: a second
   Lattice on another domain querying an imported user and getting the imported keys, and
   cross-signing chains verifying in Element from a fresh device.

## 7. The pepper, and when it can go

Synapse hashes `NFKC(password)` plus `password_config.pepper` at bcrypt cost 12; Lattice hashes the
password it is given, at its own cost. So an imported hash is stored with a marker naming the form
it is in, and this server checks it that way:

* with a pepper: run the server with `-synapse-pepper <value>`. Without it the person's correct
  password simply fails — a wrong password, not a server error, which is why a pepper that is set
  but not passed looks like a broken migration;
* the first successful sign-in rewrites that account's hash in Lattice's own form, keeping the
  source's cost so a migration cannot quietly lower the work factor;
* once no account carries the marker, the pepper leaves the deployment. Until then it is a
  deployment setting of the migration, not of the server.

`-password reset:<new>` and `-password lock` exist for the case where you would rather not carry a
pepper at all, and for accounts you want alive but unauthenticated.

## 8. Rollback

The source was opened read-only, so there is nothing to undo there. The two things that are outside
your database are the DNS/`.well-known` answer and the peers' caches:

* point the domain back at the Synapse and start it. Its own database still has the accounts,
  positions and tokens it had;
* the window during which Lattice answered for the domain is the window peers may have cached. That
  is the argument for the order above: the shorter the Synapse is down, and the later peers are
  told, the less of this is a problem;
* to remove what Lattice has, remove its database. If you imported into a database that has served
  people since, do not — take the accounts out by user ID (`users`, `devices`, `device_keys`,
  `cross_signing_keys`, `one_time_keys`, `account_data`, `key_backup_*`, `push_rules`, `pushers`,
  `filters`, `sessions`) rather than deleting a live server's file.

Nothing in the import re-signs anything, so there is no half-written signature to clean up.

## 9. What does not come with the person

Say these before the migration, not after:

* **Room history, unless `-history-since` carried a window of it** (section 4b). The channels come with
  the person, and so does talking in them; what is absent is whatever the window did not reach. Beyond the
  window there is still the peer route — this server asks another server for a room's past when somebody
  scrolls into it — but a room's past on the *old* server is only here if the window said so.
* **The old server's signing key.** The imported state events carry signatures from the key in the
  Synapse's `signing.key`, which does not travel and should not. Peers that already hold those events —
  which is every current member's server — know them by id and do not re-verify, so existing rooms
  carry on. A peer that never saw them will reject them, which is one more reason the old server is
  stopped rather than deleted, and its `signing.key` kept somewhere findable.
* **Media, unless `-media` carried it** (section 4b). An MXC id is a name, not a location, and a takeover
  keeps the domain, so importing the bytes under their existing ids is what makes the old messages resolve
  here — re-uploading through the client API would change the ids and require rewriting events. What no
  flag can bring are the bytes the old server no longer has: on the measured source 2 288 of 3 345 uploads
  had no file on disk.
* **The private halves of anything.** An Olm account's identity key, the cross-signing private keys
  and the to-device message sessions live in client storage and inside SSSS ciphertext. No database
  holds them. What comes is what a client needs to recover them itself: the SSSS rows, the backup,
  the master key. So a *new* device still needs the recovery key or one of the original devices.
* **Third-party IDs** (email, phone) and the verification flows built on them.
* **The old server's admin state**: user directory entries, dehydrated-device backups, read receipts
  for rooms this server does not have (`receipts` is a reported section, not a written one).

## 10. When something is surprising

| What you see | What it means |
|---|---|
| `refusing to write: this server serves X and the source serves Y` | Not a takeover. Run Lattice with `-server-name <the source's domain>` after stopping the Synapse that serves it, or `-skip keys,backup,account` for a new identity. |
| `is not a readable SQLite database` | Wrong file, or a PostgreSQL server was meant. |
| `has no users table` | A copy of something else — Lattice's own database answers this way too, on purpose. |
| a schema version under 61 | Too old for this reader. Upgrade the Synapse, then copy again. |
| correct password rejected after a takeover | `password_config.pepper` exists and the server is not running with `-synapse-pepper`. |
| a client errors on its first sync after the switch, then recovers | Expected, once: the position it held came from the old server, this one answers `M_UNKNOWN_POS`, and the client syncs from the start. |
| a room the person was in is missing from their list | `-verify` names it (`… as join`). A room the source marks forgotten stays forgotten — that was their request. |
| a room is listed but sending into it fails | Its state did not come: the run reports `room(s) the source holds no state for`. This server cannot authorise an event it has no rules for; the state arrives over federation when the room next talks. |
| `-verify` says a hash "is still Synapse's" | Not a difference; it is the note that the pepper is still needed for that account. |
| `-verify` reports fewer one-time keys | A note, not a difference: the pool was consumed. |
| `-verify` reports more keys than the source | A real difference. Something wrote keys this account never had. |
| `-sessions` warning | You asked for the source's tokens to become live sessions here. That is what keeps clients signed in, and it is why the copy of the source database must be deleted afterwards. |
| `-verify and -dry-run ask different questions` | Verifying compares a database that has already been written. Drop one of the flags. |
| `-sessions` is off and clients must log in again | Expected. Sessions are opt-in precisely because a token is a credential. |

## 11. Finish

* Delete `/tmp/homeserver-copy.db` (and any `-wal`/`-shm` beside it) and the binary you copied into
  the container. The copy held hashes and live tokens.
* `-verify -all` one last time, on the day, and keep its output with the deployment log.
* When every imported account has signed in once, drop `-synapse-pepper`.
* The queued work around this feature is in [TODO.md](TODO.md): the announce step (peers and other
  devices learning about imported keys on their own) and the unique index that lets a one-time key
  and a fallback key share an ID.
