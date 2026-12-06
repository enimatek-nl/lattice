# Moving an account off Synapse — the plan (added 2026-12-04)

Split out of TODO.md on 2026-12-04, with its own M-numbered steps (M for migration) so it does not
collide with the release plan in [STEPS-LOG.md](STEPS-LOG.md) or the L-steps in
[RTC-PLAN.md](RTC-PLAN.md).

## What the feature is

`lattice import-synapse`: take one account — or every account — out of a Synapse database and make it
an account on this homeserver, so that the person behind it does not have to start over.

Today the only way onto Lattice is `lattice add-user` or registration, and what that costs the person
moving is more than a new password. They get a new device identity, so every device that ever verified
theirs is asked to verify again; their key backup is not there; pushers have to be re-registered, so
notifications stop until the app is reconfigured; and everything stored as account data — the list of
users they ignore, who is a direct message, their secret-storage keys and the encrypted backup of their
master key — is gone. That is not "a fresh start with a new name", it is the part of a Matrix identity
that takes months to rebuild, and it is the reason a curious operator stops at the door.

So the test of this feature is not "rows landed". It is:

- the same MXID logs in with **the password they already type**, on the same device id;
- `/keys/query` answers the device keys and cross-signing keys they had, byte for byte, so the other
  devices that trusted that key are not asked to trust it again;
- `/room_keys/version` still has their backup, and `/sync` still carries the secrets their client
  unlocks with the recovery key;
- their ignored users, their direct-message map, and their push configuration come with them.

Everything below follows from those four lines, including the parts that are deliberately *not* done.

## The two places where this goes quietly wrong

Both of these are the reason the feature is a plan and not an afternoon.

**1. A Synapse password hash is not a hash of the password.** Verified in Synapse `develop`
(`synapse/handlers/auth.py`, `_hash_password` and its checking twin, read 2026-12-04): the bytes handed
to bcrypt are `unicodedata.normalize("NFKC", password).encode() + pepper.encode()`, truncated to 72
bytes because bcrypt ignores anything past that, with `bcrypt_rounds` defaulting to 12. Lattice stores
`bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)` — the raw password, no
normalisation, no pepper, cost 10 (`internal/service/account.go:90`, checked at `:232`). The stored
strings are both perfectly ordinary bcrypt hashes; nothing in `$2b$12$…` says a pepper was involved. So
`bcrypt.CompareHashAndPassword` as it stands will reject an imported hash for anyone whose Synapse has a
pepper configured — and for anyone whose password contains a character that is not NFKC-stable, even
with an empty pepper. Importing the hash verbatim therefore needs a marker saying *which* input form
this hash was made over, a login path that can check that form, and a rewrite into Lattice's own form on
the first successful login so the marker and the pepper do not live in the deployment forever.

**2. Device keys are also cached outside the database that holds them.** Every homeserver that shares a
room with this user has Lattice's (formerly Synapse's) device list stored on *its own* side, positioned
by *this* server's device-list stream — Synapse keeps that in `device_lists_stream` with a generator
position. Peers treat a lower position as old news: they keep their cached copy and do not re-query. A
Lattice that takes over a domain and starts its counters at 1 therefore produces an import that is
complete in every local read and invisible to the network, which is exactly the shape of bug this repo
keeps finding in the federation logs. The importer has to (a) take its stream positions from Lattice's
own counter space and (b) make sure the outbound device-list position ends up *above* what the source
server had published, then emit the change through the path that already exists
(`DeviceStreamRepo` plus `queueEDUForDestinations(..., "m.device_list_update", ...)`,
`internal/service/fedsend.go:517`).

Lattice's counter is seeded from the highest position in the database (`db.LatestStreamPos()`,
`internal/service/service.go:158-164`), which gives the importer a rule with no exceptions in it: **never
copy a `stream_id` from Synapse**. Synapse's positions mean "position in Synapse's stream"; copying one
can collide with a position Lattice already issued or skip over one a client is holding. Take a fresh
position from `LatestStreamPos() + n` and keep from the source only what the *relative order* of two rows
means (which cross-signing key is the newer one).

Worth knowing before promising anything to an operator: this very server's log for 2026-12-04 carries
`matrix.enimatek.nl … M_UNKNOWN: Error handing EDU of type m.device_list_update` 163 times in 24 hours.
Some peers will refuse the notification. The import command therefore reports what it queued rather than
claiming the network was told, and `-verify` is what an operator trusts.

## What is in a Synapse database, and where it goes

Table and column names below are read from Synapse's own schema (`schema/main/full_schemas/72/full.sql.postgres`,
134 tables) and cross-checked against `develop`. Not every table is listed — only the ones that describe
a *user*, which is the subject of this feature.

| Synapse | what it holds | Lattice | in | note |
|---|---|---|---|---|
| `users` (name, password_hash, creation_ts, admin, is_guest, deactivated) | the account | `persist.User` (`ID`, `Localpart`, `PasswordHash`, `Admin`, `Guest`, `Deactivated`, `CreatedAt`) | yes | `user_type`, `appservice_id`, `consent_*`, `shadow_banned`, `upgrade_ts` have no column here: reported as dropped, never guessed at |
| `profiles` (displayname, avatar_url) | the profile | `persist.ProfileField` | yes | Lattice's profile is its own record, so this is a plain copy |
| `devices` (device_id, display_name, last_seen, ip, hidden) | sessions' devices | `persist.Device` (`DisplayName`, `LastActiveTS`, `LastActiveIP`) | yes | `user_agent` and `hidden` are dropped; device ids are copied unchanged — that is the point |
| `e2e_device_keys_json` (key_json) | device keys, self-signature included | `persist.DeviceKey.KeyJSON` | yes | stored verbatim; re-signing them is impossible, the private ed25519 key is on the client |
| `e2e_fallback_keys_json` (algorithm, key_id, key_json, used) | fallback keys | `persist.OneTimeKey` with `Fallback: true` | yes | no `used` column in Lattice, so rows with `used = true` are skipped: offering a consumed fallback key produces sessions that cannot open |
| `e2e_one_time_keys_json` | one-time keys | `persist.OneTimeKey` | yes | only unclaimed rows. Worth importing because the client still holds the private halves, so a peer that claims an imported key can still start an Olm session instead of failing until the client next uploads |
| `e2e_cross_signing_keys` (keytype, keydata, stream_id) | master / self-signing / user-signing public keys | `persist.CrossSigningKey` (`KeyID`, `Usage`, `Data`) | yes | |
| `e2e_cross_signing_signatures` (user_id, key_id, target_user_id, target_device_id, signature) | who signed whom | **merged into the key JSON** | yes | Lattice keeps signatures *inside* `CrossSigningKey.Data` and `DeviceKey.KeyJSON`, not in a table of their own, so the importer assembles them. A signature over a key that is not being imported is reported and dropped — a half-imported trust graph is worse than a smaller one |
| `e2e_room_keys_versions`, `e2e_room_keys` (auth_data, session_data) | server-side key backup | `persist.KeyBackupVersion`, `persist.BackupRoomKey` | yes | opaque blobs under the user's backup key; copy unchanged. This is what "my backup is still there" means |
| `account_data`, `room_account_data` | account data, global and per room | `persist.AccountData` | yes | carries `m.ignored_user_list`, `m.direct`, `m.secret_storage.key.*`, `m.cross_signing.<usage>`, `m.megolm_backup.v1`. The SSSS rows are what lets a client with the recovery key recover the cross-signing private keys after the move |
| `ignored_users` | same list, denormalised | nothing | no | it is derived from `m.ignored_user_list`; importing one and not the other would create a disagreement |
| `push_rules`, `push_rules_enable` | notification rules | `persist.PushRule` (`Default`, `Positions` keep order) + `User.PushRulesVersion` | yes | only rows that differ from the default set; bump `PushRulesVersion` so a client that cached the old ones resyncs them |
| `pushers` (pushkey, kind, app_id, data, lang, device_id, access_token) | push endpoints | `persist.Pusher` | yes | 1.165 carries `device_id` next to the `access_token` foreign key, so the device is copied directly and only a row with an empty `device_id` needs the token resolved. A pusher pointing at a device that is not imported is reported, not attached to a device at random. `deleted_pushers` is a tombstone and is ignored |
| `user_filters` (user_id, filter_id, filter_json) | saved `/user_filter` bodies | `persist.Filter` (`UserID`, `FilterID`, `Body`) | yes | almost one column each. Keep the source's `filter_id` — a client that stored that id expects it back — and raise `NextFilterID` above the imported maximum, for the same reason stream positions are never copied: reissuing an id a client already holds is worse than starting later |
| `access_tokens`, `refresh_tokens` | live sessions | `persist.Session` | opt-in | off by default: importing a token mints a working session for whoever holds the old string. With `-sessions`, `NextBatchToken` is set from the *target's* current position — a Synapse `since` value means nothing here |
| `user_threepids` (medium, address, validated_at) | email / phone numbers | **nowhere** | no | Lattice keeps no contact addresses on purpose (`internal/service/threepid.go`), and inventing that feature is not a side effect of a migration. Report the count per medium, never the addresses — they are someone's PII |
| `receipts_linearized`, `receipts_graph` | read position | `persist.Receipt`, `persist.ReadMarker` | optional | only for rooms this server already has; the scope is (room, user, type, thread_id) since the MSC4102 work, so a threaded receipt must not overwrite the unthreaded one |
| `event_push_actions`, `event_push_summary` | unread counts | `persist.Notification` | optional | the summary is derived, so import the actions and let Lattice recount |
| `local_media_repository` + files | uploads | — | no | MXC ids are per-server: the media would have to be re-uploaded and every event that references it rewritten, which is a room-history migration wearing a user's clothes |
| `erased_users` | who was erased | a guard, not a row | yes | an account listed here asked to be forgotten. It is not an import candidate, and importing it would undo an erasure, so it is checked before anything else about that user |
| `user_ips`, `user_directory`, `profile_updates`, `push_rules_stream` | login history, directory, change streams | — | no | Lattice keeps no login history, and the directory and the streams are derived from the rows above — copying a derived table invites it to disagree with its own source |
| `rooms`, `events`, `room_memberships`, `state_*` | the server's history | — | no | see Non-goals |

## The database this is written against (measured 2026-12-04)

The source is not hypothetical: it is the Synapse on this same host, and the numbers below are what its own
catalog says, read through a read-only connection while the server served traffic.

```
container   synapse (ghcr.io/element-hq/synapse:latest = 1.165.0), host genius
config      database: {name: sqlite3, args: {database: /data/db/homeserver.db}}
            server_name: "matrix.enimatek.nl"     password_config: no pepper configured
file        /opt/storage/enimatek/synapse/db/homeserver.db — 267 MB plus a 5 MB WAL, live
schema      schema_version 95, upgraded            (a fully migrated current Synapse)
```

| section | rows in this database |
|---|---|
| local users | 6, all `@…:matrix.enimatek.nl` — 1 admin, none deactivated, none guest, no `user_type` |
| devices · device keys · one-time keys · fallback keys | 60 · 21 · 1207 · 21 |
| cross-signing keys · signatures | 100 · 33 |
| key backup versions · stored sessions | 9 · 3070 |
| account data · room account data | 73 · 38 |
| pushers · push rules (+ enable rows) · deleted pushers | 5 · 13 (+13) · 8 |
| access tokens · refresh tokens · sessions | 27 · 0 · 0 |
| third-party identifiers | **0** — the drop-report for contact addresses will be empty here |
| filters · erased users | 8 · 0 |
| `device_lists_stream` | max stream_id **1210**, generator row `('device_lists_stream','master',1211)` |

Per account, in the shape `-dry-run` should print it — devices · device keys · cross-signing keys ·
signatures received · backup versions · backup sessions · pushers · account data · tokens:

| account | dev | keys | xsign | sigs | bkp ver | bkp sess | push | data | tok |
|---|---|---|---|---|---|---|---|---|---|
| `enimatek` | 17 | 11 | 6 | 22 | 2 | 1894 | 2 | 28 | 11 |
| `weena` | 7 | 3 | 3 | 2 | 1 | 1176 | 1 | 12 | 4 |
| `max` | 12 | 2 | 9 | 3 | 3 | 0 | 1 | 13 | 3 |
| `sophie` | 9 | 2 | 6 | 2 | 2 | 0 | 1 | 16 | 3 |
| `pico` | 9 | 2 | 6 | 3 | 0 | 0 | 0 | 1 | 3 |
| `tokbot` | 6 | 1 | 3 | 1 | 1 | 0 | 0 | 3 | 3 |

The account-data types confirm the secret-storage story on real rows instead of on the spec: `m.direct` (5),
`m.secret_storage.default_key` (4), `m.cross_signing.master`, `m.cross_signing.self_signing`,
`m.cross_signing.user_signing` (4 each), `m.megolm_backup.v1` (4), `io.element.recovery` (4), plus
`im.vector.*`/`io.element.*` settings. Four of the six users really do have their cross-signing private
keys — encrypted — and their backup recovery key sitting in this file, waiting for a recovery key. Two
users hold 97% of the backed-up Megolm sessions between them, which also says what a failed import costs.

**Passwords, and one trap.** Every hash is `$2b$12$…` and no pepper is configured, so the hashed bytes were
`NFKC(password)` at cost 12. The `-pepper` flag still has to exist — a pepper is a one-line change on the
source side whose only symptom is that nobody can log in afterwards — but it will be unused here. The trap
is on the other side: Lattice re-hashes at `bcrypt.DefaultCost`, which is **10**, so a "rewrite on first
successful login" carried out carelessly would lower every imported account's work factor while pretending
to have migrated it. The rewrite keeps the cost the stored hash was made at, and a test pins that the
rewritten hash still says `$2b$12$`.

**Reading it without disturbing it.** `sqlite3 -readonly`, and `sqlite3.connect("file:…?mode=ro",
uri=True)`, both read the live file with Synapse serving. The consistent copy a runbook wants is the online
backup API over that same read-only connection — one Python call, verified 2026-12-04 against a fixture:
500 rows copied into a new file, and an `INSERT` through the same connection refused with `attempt to write
a readonly database`. `cp` of a live WAL database is not that: it can split a checkpoint and hand the
importer a database state that never existed.

**What looking corrected**, in the same cause as "probe, do not recite" below: there is no
`device_max_stream_id` table — the generator is a row in `stream_positions` (`device_lists_stream` 1211,
`account_data` 41414, `pushers` 4483, `push_rules_stream` 18, `receipts` 92235, `events` 82017) — and
1.165's `pushers` carries `device_id`, so a pusher maps to a device directly rather than through a token
lookup. Both are written down here because they were found by looking, which is the method the importer has
to use too.

## The command

It belongs in `internal/cli`, next to `add-user`, `remove-user` and `users`, with the behaviour that
package already has: the same flags and `LATTICE_*` variables as the server, and a database opened the way
the server opens it (pure-Go SQLite, WAL, busy timeout) so the command works against a running homeserver
without stopping it.

```
# a consistent copy of a live Synapse: no write to the source, no stopping it
python3 -c 'import sqlite3 as s; a=s.connect("file:homeserver.db?mode=ro",uri=True); b=s.connect("copy.db"); a.backup(b)'

lattice import-synapse -source ./copy.db -user @weena:matrix.enimatek.nl -dry-run
lattice import-synapse -source ./copy.db -all -only identity,password,account,push
```

| flag | meaning |
|---|---|
| `-source` | path to a SQLite file — a copy, not the live file. Opened read-only, always. A PostgreSQL DSN is refused with a sentence saying PostgreSQL is not supported yet, not with a driver error |
| `-user` / `-all` | repeatable MXID list, or every local account. At least one is required |
| `-dry-run` | read the source, print the report, write nothing. This is the flag an operator runs first and the one a runbook quotes; without it the ready sections are written |
| `-password` | `verbatim` (default: the hash is carried over and keeps working), `reset:<password>`, or `lock` (everything but a usable password, so the person is told to choose one instead of failing forever) |
| `-pepper` | the source's `password_config.pepper`. This server needs it as `-synapse-pepper` / `LATTICE_SYNAPSE_PEPPER` until every imported account has signed in once |
| `-force` | update an account this server already holds; without it the account is skipped and said |
| `-yes` | write without asking. In a terminal the domain being taken over has to be typed back, the way `remove-user` asks for the user ID |
| `-only` / `-skip` | comma lists over `identity,password,devices,keys,backup,account,push,sessions,receipts` |
| `-password` | `verbatim` (default), `reset:<password>`, or `lock` (import everything, force a reset on first login) |
| `-pepper` | the Synapse `password_config.pepper`, or `LATTICE_SYNAPSE_PEPPER`. Needed only while un-migrated hashes exist |
| `-sessions` | import access tokens too, off by default |
| `-force` | allow a target account that already exists, after printing the diff between the two key sets |
| `-no-notify` | do not tell peers, for a staged cutover where the old server still answers |
| `-json` | the report as JSON, for a script that migrates forty accounts and needs to check them |

Four rules the implementation should hold to, because each one is a way a migration can lie:

- **Never write to the source.** Open read-only (`file:...?mode=ro`, `default_transaction_read_only=on`)
  and refuse a source that reports a write. The recommendation in the docs is a restored copy, not the
  production database, so that a mistake is recoverable in both directions.
- **Refuse a domain mismatch for the crypto parts.** Key objects sign `user_id`, so a device key imported
  under a *different* MXID is not valid and a client will be told to re-verify a device that can never be
  verified. Same-domain import does everything; cross-domain imports only the non-crypto sections and
  says so loudly (`-allow-domain-mismatch` for an operator who wants the account data and nothing else).
- **Be idempotent.** The same source twice produces the same target: sections are upserted by their own
  natural key, and the second run reports "unchanged" rather than duplicating keys or pushers.
- **Report every drop.** A run ends with a count per section and a list of what was left behind with its
  reason (`user_threepids: 2 email addresses dropped, Lattice stores no contact addresses`). Silent
  omission is how a migration looks finished.

**SQLite is the only source — decided 2026-12-04 by measuring the server this was written for.** The Synapse
to export from is `database: {name: sqlite3}`, one file, and the driver for reading it is already a
dependency of this repository (`ncruces/go-sqlite3`, pure Go). So no new dependency, no Postgres client in
the server binary, and no reason for a second artefact: the command lives in `internal/cli` beside
`add-user` and opens the source with the driver it already has. The `synapseSource` boundary stays anyway,
because a Synapse in PostgreSQL is what a future operator will have and adding it behind that boundary is
then one file rather than a redesign — it is simply not built now, and `-source` says so plainly instead of
pretending to try.

**Probe, do not recite.** Synapse's tables move between versions, and this table was checked against the
schema rather than against memory: the device-key table is `e2e_device_keys_json` (the older name
`e2e_device_keys`, which turns up in old code and older blog posts, appears nowhere in schema 72), and a
table of client-reported inbound sessions named `device_inbound_session_ids` — which one would happily
have written into this plan from memory — appears in neither schema 72 nor `devices.py` nor
`registration.py`. Whatever a `develop` HEAD adds next spring is likewise not in this table. The importer
therefore asks the source which of its expected tables exist and reports the rest, instead of failing on a
missing table or
trusting a list written down in a document. This table is the intent; the source's own catalog is the
truth.

## The steps

Work them in the order **M1, M2, M3, M4, M5, M6, M7, M8**. The order is not taste: M3 touches the login
path and M4 touches what the network believes about this server, so each gets its own step and its own
tests before anything is allowed to depend on it. M9 is a stretch.

### M1. A command that reads a Synapse database and writes nothing — done 2026-12-04

Worked in full: **M2** writes the account (flags, creation timestamp, localpart validation
shared with `add-user`), the profile, and refuses an account listed in `erased_users` before
anything else about it. It writes only in a takeover — `-server-name` must be the source's
domain — and `-force` is what lets it touch an account this server already holds; without it
the account is skipped and said. A run into a database that does not exist yet creates the
directory and the schema, which is the setup path: this command can fill the database a
homeserver is about to start on for the first time.

**M3** carries the password in three modes (`-password verbatim|reset:<new>|lock`). Verbatim is
the default and the point: the hash is copied, marked `synapse`, and the login path then checks
it the way Synapse made it — `NFKC(password) + pepper`, truncated to 72 — rewriting it on the
first successful sign-in. Two decisions came out of testing it.

- **The rewrite keeps the source's cost.** Lattice's own default is bcrypt 10 and every hash on
  the real source is 12, so the obvious implementation would have halved the work factor of
  every migrated account while appearing to migrate it. A test asserts the cost afterwards.
  (The version prefix differs for a harmless reason: Go's bcrypt writes `$2a$`, Python's `$2b$`,
  and verification accepts both — so a test asserts the cost, not the string.)
- **A rewritten imported account keeps an `nfkc` scheme marker.** Dropping the marker would make
  the account's password spelling-sensitive from the day it was migrated: Synapse has always
  compared `NFKC(password)`, so a person whose accents arrive precomposed on one device and
  decomposed on another signed in fine there and would start failing here, silently, weeks later.
  `persist.User.PasswordScheme` therefore has three states — empty (this server's own accounts,
  unchanged), `synapse` (needs the pepper), `nfkc` (hashed here, normalised) — and a test pins
  that the NFKC rule does **not** widen what authenticates a native account.

An account whose source hash is argon2 or legacy pbkdf2 gets no password and a sentence naming
the way out, and an account with no hash is refused with `M_FORBIDDEN` rather than a 500 about a
hash being too short. The pepper is a migration setting: once no account carries the `synapse`
scheme, `-synapse-pepper` can leave the deployment.

Verified against the real source into a **throwaway** database (production was not touched):
`@tokbot:matrix.enimatek.nl created: identity, password (verbatim as bcrypt cost 12, rewritten on
first sign-in)`, with the source's creation timestamp carried and the hash stored marked. Copy,
throwaway database and binary were deleted afterwards — a Synapse copy holds password hashes and
access tokens, so it should not outlive the run that needed it.

Ran against a consistent copy of the real source (the online-backup line from the usage text,
267 MB, Synapse still serving): six accounts reported, nothing written anywhere — the source
digest identical before and after, and the target path left uncreated. It corrected two things
on the spot, both of which the tests now pin.

- `stream_positions` calls its value `stream_id`, not `id`. The position is read from whichever
  of `stream_id`, `id`, `pos`, `value` the source has, and the fixture can be built in either
  spelling so both stay true.
- `user_filters` keys its rows by localpart in the rows an upgraded installation left behind and
  by full user id in the newer ones — the table carries `user_id` and `full_user_id` for exactly
  that reason. A count that asked `user_id` for the MXID reported **0 filters to somebody who has
  8**; the importer now matches localpart, MXID and `full_user_id`.

The report it produces, on the real source, ends like this — which is the part an operator needs
and the part a tool that only lists successes hides:

```
what stays behind
  device user agents and hidden flags (devices)   Lattice's device record has no column for either
  deleted_pushers                                 a tombstone, not a wish
  push_rules_stream                               derived from rows that are imported (17 row(s))
  user_ips                                        Lattice keeps no login history (120 row(s))
  rooms, events and state                         a homeserver's history is not an attribute of a
                                                  user; rooms arrive over federation
  media (local_media_repository and its files)    MXC ids belong to the server that issued them
  private Olm and cross-signing keys              they live in client storage and in SSSS
                                                  ciphertext, not in any database
```

and the per-account line for the account with the most to lose:

```
per account        dev  keys  otk   fbk   xsgn  sigs  bkv   bksess  pdata  rdata  push  filt  tok
  enimatek           17    11  610   11     6    22    2   1895      28     26     2     4   11   bcrypt cost 12
  enimatek         secrets: m.cross_signing.master, …user_signing, m.megolm_backup.v1,
                   m.secret_storage.default_key, m.secret_storage.key.ISWN…, m.secret_storage.key.qR3V…
```


- [x] `internal/cli/import_synapse.go`: the flag set (`-source`, `-user`, `-all`, `-dry-run`, `-json`),
      registered in `commands()` and therefore in `IsCommand`, so `lattice import-synapse` is an operator
      command and not a server flag.
- [x] `internal/synapseimport/source.go`: the `synapseSource` interface and its one SQLite
      implementation, on the driver already in the tree, opened `file:…?mode=ro`. A test that a write
      through the returned handle fails, and one that a DSN is refused with the unsupported sentence.
- [x] Catalog probe: which of the expected tables and columns exist, printed per source, reporting the
      versions that differ from the mapping table instead of assuming them. Already run once by hand
      against the real source — that run produced the measured section above and corrected two remembered
      table names in it — so M1's job is to make that probe the command's first output.
- [x] `-dry-run` report: the users found, the count of rows per section per user, and what would be
      dropped with the reason. Exit 0, write nothing.
- [x] Exit criteria: `-dry-run` against a copy of the real source prints the per-account table above and
      agrees row for row with the `sqlite3` an operator can run. Six accounts and a few thousand rows beat
      a synthetic fixture as a first target, because a fixture only ever contains the cases someone
      thought of.

### M2. The account and the profile — done 2026-12-04

- [x] `users` → `persist.User`: localpart, admin flag, guest flag, deactivated flag, creation timestamp.
      Refuse an MXID whose domain is not this server's `-server-name`.
- [x] `profiles` → `persist.ProfileField` (displayname, avatar_url).
- [x] Reuse the validation `add-user` already applies to a localpart, rather than accepting anything the
      source happens to contain — a Synapse with a weird legacy localpart should produce a report line, not
      an account this server cannot address.
- [x] `-dry-run` gains a per-user block; `-user` accepts a localpart and a full MXID alike.
- [x] Exit criteria: `lattice users` shows the imported account with the same flags and the same creation
      date as the source; the sections not yet implemented report as "not imported in this version" rather
      than silently.

### M3. The password they already type — done 2026-12-04

The only step that touches the login path, so it is deliberately alone.

- [x] A scheme marker on `persist.User` — `PasswordScheme string` with values `lattice` (default, and
      what an empty column means for every existing row) and `synapse` — added to `models()` so
      AutoMigrate adds the column. Do not encode the scheme in `PasswordHash`: a bcrypt string is fixed
      width and a prefix on it would break every other reader of that column.
- [x] `internal/service/account.go`: at login, when the scheme is `synapse`, check
      `bcrypt.CompareHashAndPassword(hash, NFKC(password) + pepper)` with the 72-byte truncation, matching
      Synapse byte for byte. Pin the behaviour with a hash made by real bcrypt at cost 12 over a known
      pepper, and one vector containing a character where NFKC changes the bytes (`é` as e + combining
      acute, which normalises to the precomposed form) so the normalisation is tested and not assumed.
- [x] On the first successful login, re-hash in Lattice's own form (no pepper) and clear the scheme — at
      the **cost the imported hash carries**, not `bcrypt.DefaultCost`: this source stores 12 and Lattice's
      default is 10, so the default would quietly halve the work factor of every migrated account. The
      migration then drains itself account by account, and the deployment keeps the pepper only until the
      last imported account has signed in. `-verify` should be able to say how many are still on
      `synapse`.
- [x] `-password=verbatim|reset|lock`: verbatim is the default; `reset` sets a given password in Lattice's
      form (for an operator who does not want to carry a pepper); `lock` imports the account with no usable
      password and a clear message telling the person to use "forgot password" — better than a login that
      fails forever with a message that says "wrong password".
- [x] The `Locked` flag already on `persist.User` is what `lock` uses; do not invent a second state.
- [x] Exit criteria: an imported account logs in with the source password (pepper set), a *second* login
      succeeds after the pepper flag is removed — proving the rewrite happened — and `-verify` reports the
      count of still-un-migrated hashes.

### M4. Devices, keys, and the network finding out — storage built 2026-12-04, announcing is not

- [x] `devices` → `persist.Device`, `e2e_device_keys_json` → `persist.DeviceKey`, one-time keys and
      fallback keys → `persist.OneTimeKey`, all keyed by the same device ids. `devices` and `keys`
      are separate sections (sessions without their keys is the cautious first step), but which
      devices *exist* is one rule for both: hidden, dehydrated sessions have no place here, and
      neither has their key material or their pool. Key JSON copied
      verbatim; nothing here is re-signed, because the private halves never left the client.
      An object is re-encoded only when a signature has to be added to it, and that is said.
- [x] Cross-signing: `e2e_cross_signing_keys` → `persist.CrossSigningKey`, then merge
      `e2e_cross_signing_signatures` into the key objects as `signatures.<signer>.<key_id>`. A
      signature whose target is not in the import is reported and dropped. Every object written
      is checked against its own self-signature (`matrix.VerifyEd25519Signature`), and one that
      does not match is refused with the reason next to the object it is about.
- [x] Stream positions from Lattice's counter, never from the source — and the run **starts above
      the position the source published under the same domain** (1211 on the source this was
      written against, so the first imported row is 1212). The command prints the sentence about
      it, including "let this server start after the import", because a running server keeps its
      counter in memory.
- [x] Local-only: the cross-signing table of a Synapse also caches other homeservers' users
      (67 of 100 rows on the real source, over six domains), and those stay where they are. The
      same guard covers a source whose *accounts* span several domains: an account of a domain
      this server does not serve is skipped with the reason, because writing it would rename it.
- [ ] **Announce**: queue the `m.device_list_update` EDUs through the existing path
      (`queueEDUForDestinations`, `internal/service/fedsend.go:517`) — `-no-notify` to skip. The
      run says plainly that it stores without announcing, so nobody waits for peers to notice.
      Needs a small exported hook on `*Service`: the importer is a CLI over a `persist.Database`.
- [x] Exit criteria met locally, in tests: `/keys/query` answers the imported devices, key objects
      come back byte-identical apart from the signatures that were merged in, merged signatures
      equal the source's rows byte for byte, only the current cross-signing key per usage is
      served, hidden (dehydrated) devices and their keys stay out, and every stored object
      verifies against itself.
- [ ] **Still owed**: a second Lattice in a test federation re-querying and holding the imported
      keys, and the cross-signing chain verifying client-side in Element (screenshot in the
      runbook). Both need the announce step or a live peer.

Four things a real source taught this step, measured 2026-12-04 on Synapse 1.165 (all of them in
`docs/FINDINGS.md`; each is a way an import goes wrong quietly):

- **The signatures that make a device trusted are not in the device key object.** The object
  carries its self-signature; the signature from the user's own self-signing key lives in
  `e2e_cross_signing_signatures`. Copying objects alone moves the keys and leaves the trust.
- **Rotated cross-signing keys stay in the table** — 100 rows for 23 users, 48 superseded, each
  with its own key id. Lattice stores keys by id, so importing the history would serve a client
  several master keys per user with no way to tell which is current.
- **`devices.hidden` is how Synapse stores a dehydrated session** — 33 of 60 devices on the real
  source, and for a bot the hidden ids *are* its cross-signing key ids. They are not sessions and
  must not arrive as devices to trust.
- **A device's pool and its fallback keys can share a key id** (two olm counters, both starting at
  zero: `AAAAAAAAAAw` and `AAAAAAAAAAA`), while Lattice keeps both kinds under one
  `(user, device, key_id)` index. The pool keeps the id and the fallback is reported; the index is
  the deeper fix and is recorded in `docs/TODO.md`.

### M5. Account data, secrets, and the key backup — done

- [x] `account_data` → global `persist.AccountData`, `room_account_data` → per-room rows, contents copied
      unchanged. Positions from Lattice's own counter, one per row, in the source's `stream_id` order.
- [x] Key backup: `e2e_room_keys_versions` → `persist.KeyBackupVersion`, `e2e_room_keys` →
      `persist.BackupRoomKey`, for the versions the person did not delete; the sessions of a deleted
      version stay out and are counted in the report.
- [x] The SSSS and cross-signing *account data* (`m.secret_storage.key.*`,
      `m.cross_signing.master|self_signing|user_signing`, `m.megolm_backup.v1`) carried with the same care
      as the keys: read as bytes, written as bytes, never decrypted, and named as secrets in the report so
      a person can see which of their own secrets came along. The runbook line they owe ("without the
      recovery key or an original device, signing is lost whatever this command did") belongs to M8's
      `docs/MIGRATE.md`.
- [x] `/sync` resends them: each imported row gets its own position, so a client that syncs from the
      beginning — which is all a new homeserver offers — receives every type rather than the one whose
      row happened to be last.
- [x] Exit criteria met locally, in tests: `/sync` on the imported account shows `m.direct`, the ignored
      user list and the secret types; `/room_keys/version` answers the source's newest version with
      byte-identical `auth_data`, algorithm and count; `/room_keys/keys` returns the current backup's
      sessions with their own ids; the deleted version answers `M_NOT_FOUND` by not existing.

Two decisions worth keeping visible, because both are places where copying the source would have been
the obvious and wrong move:

- **The source's account-data position is not carried over.** The device-list position *has* to be beaten,
  because federation peers compare that number across servers and cache a lower one as stale. A sync token
  is not like that: it belongs to one homeserver, and no client arrives here holding a number minted
  there. Carrying every stream number "to be safe" would make this server's counter a museum of the old
  one's, and would still not make a stale token work.
- **A backup's `auth_data` is checked, not just copied.** It carries the account's master-key signature, so
  it is only meaningful next to the key that made it. The run therefore verifies which key ids signed it
  and says out loud when this server does not hold one of them: `-only backup` without `keys`, or a backup
  signed by a master key that was later rotated, both arrive as a complete backup every client will refuse
  to restore. Silent here means the person discovers it at 01:00 with a phone that will not unlock.

What the real source said, measured the same day on the same snapshot: `@enimatek` holds **28 global and 26
per-room** account-data rows, of which **7 types are secrets** (three cross-signing, `m.megolm_backup.v1`,
`m.secret_storage.default_key`, two `m.secret_storage.key.*`); **24 of the 26** per-room rows belong to
rooms the new server does not have yet — they are kept, because they are that person's own tags and
settings for rooms that will arrive over federation, and the run counts them. The backup: 9 versions across
5 accounts; `@enimatek`'s version 1 was deleted (with its zero sessions) and version 2 holds **1899
sessions**, all of which arrived byte for byte — room id, session id, first index, ciphertext — with the
`auth_data` (361 bytes) identical and signed by the master key M4 imported.

Two things this step surfaced about the tools rather than about Synapse:

- **The fixture had a hole that hid a whole section.** `tests/fixtures/synapse.go` returned as soon as it
  had written a key ring, so every account with keys silently wrote no account data, no backup, no
  pushers, no tokens. The M5 tests found it by asserting on rows that could not exist. A builder that
  returns early is a test suite that passes while testing nothing.
- **Probing the source kept paying for itself.** This Synapse stores its accounts under `users.name`, not
  `users.user_id`, and its generator positions in `stream_positions (stream_name, instance_name,
  stream_id)` — where the *position* column is called `stream_id`. A remembered schema would have guessed
  one of those wrong; `internal/synapseimport/source.go` asks.

### M6. Push: rules and pushers — done

- [x] `push_rules` + `push_rules_enable` → `persist.PushRule`, the rule's kind and id read out of the
      path the source stores them in, its position from the source's own `priority_class, priority`,
      and its enabled state from the table that actually holds it.
- [x] `pushers` → `persist.Pusher`, with the device taken from `device_id` where the source has one
      and from `access_token` where it does not. `deleted_pushers` is a tombstone and is reported,
      not obeyed.
- [x] **This server's default rules are seeded first** (`service.DefaultPushRules`, then
      `User.PushRulesVersion = service.DefaultRulesVersion`), because a Synapse keeps only what a
      person changed and the rules of the specification come from its code. Copying the table alone
      gives the migrated account its two room mutes and none of its mention rules.
- [x] Exit criteria met locally, in tests: `/pushrules` answers the imported mute, `/pushers` answers
      the imported endpoints with their gateway URL, their app and their device name, the rule order
      inside a kind is the source's, and **a message to the imported account reaches the push gateway
      URL the app registered with the old server** — the whole point of the section, tested against a
      sink rather than asserted about.

Three things the real source said, in order of how quietly they would have gone wrong:

- **An empty list is not a definition.** Two of `@enimatek`'s rows are `global/underride/.m.rule.message`
  and `.m.rule.encrypted` with `actions='[]'` and `conditions='[]'` — the spelling Synapse leaves
  behind when somebody touched only the switch. Read as a definition, they replace this server's
  `notify`-on-messages rules with a rule that has no conditions (so it matches every event) and no
  actions (so it notifies on nothing), and everything behind it in the kind goes quiet. The first
  rehearsal did exactly this; the import now asks whether either column *has entries*, and a row that
  says nothing changes nothing and is counted as such: `2 rule(s) needed nothing`.
- **The switch is in another table.** `push_rules` has no `enabled` column: `push_rules_enable` holds
  one row per rule somebody touched, keyed by the same path, and absence means enabled. Reading only
  the rule table hands the person back a notification set in which everything they muted is on again.
- **A rule's identity is a path.** `global/room/!abc:example.org` — scope, kind, id — split on the
  first two separators only, because a rule id may itself contain one. A `scope` other than `global`,
  or a kind outside `push.Kinds`, is reported rather than placed by guesswork.

Two smaller things the section settled on the way:

- **A pusher whose device is not here is still imported.** On the real source every pusher names a
  `device_id` (1.165 keeps one), but a device can be deleted or dehydrated; silencing a person's
  phone because a session record is gone would be the import doing harm. The endpoint is stored, and
  named, because an endpoint no client can list is an endpoint nobody can revoke.
- **`/pushers` sent `"device_id":""` for an endpoint without a device** — found by looking at the
  response of an imported, deviceless pusher, against a comment in the same function promising the
  field is optional. An empty string is not a session id; the field is now only sent when there is
  one. The push tables were also read off the source rather than remembered: the account column is
  `user_name`, and `pushers` has `enabled`, not `deleted`.

### M7. Filters, and the sessions a person is signed in with — done

- [x] `user_filters` → `persist.Filter`, **under the ids the source issued** (`"0"` included, since
      Synapse counts from zero), read under whichever column the source keys by, and only when the
      body is JSON. A client stores the *id* and sends it on every `/sync`, so renumbering a filter is
      losing it, not tidying it.
- [x] `access_tokens` (+ `refresh_tokens`) → `persist.Session`, behind **`-sessions`**, which is a
    section no default run takes: a token is a credential, so it joins a run because somebody named
    it. The run says what it made possible.
- [x] `deleted_pushers`-style tombstones and the source's own dead rows are left behind: a token whose
      expiry has passed, and a token that *puppets* another user (`access_tokens.puppets_user_id`) —
      the latter is a permission an administrator granted on the old server, not a session a person
      holds, and importing it would import the permission.
- [x] Exit criteria met, in tests and live: an imported token answers `/account/whoami` and `/sync`,
      `/logout` revokes it, an unknown string is still 401, the source's expired token works nowhere,
      a default run leaves zero live tokens, and `-sessions` *adds* to the usual set instead of
      becoming the whole of it.

The auth change is the one to read twice. Lattice access tokens are JWTs signed with the server
secret; an imported token is an opaque 43-character string (`syt_…`) that no secret here can sign.
`Store.Authenticate` therefore treats **the session row as the authority**: a string that does not
parse is looked up, and a row that holds it is a session — identity read from the row, expiry honoured,
deleting the row revoking it. Nothing in the string keeps a session alive. This is exactly the
credential model Synapse and Element already use, and a client cannot be handed a new token: the
session it already stored is the reason to migrate.

Measured on the source, and checked after the import: 27 tokens over 6 accounts, 11 of them
`@enimatek`'s, **none with an expiry** (so all import as never-expiring, the same reading Lattice
uses for 0); every token's device present; `refresh_tokens` empty, so the refresh path is exercised
by the fixture (a source access token good for ten years beside a refresh session good for one hour
expires in **one hour** — the hard limit is the one a person set on purpose). Filters: 4 rows for
`@enimatek`, ids 0–3, bodies stored as **blobs**, `user_id` holding the *localpart* and
`full_user_id` the MXID; all four bodies byte-identical after the import.

One counter needed fixing, and it is the kind that only bites after a migration: `NextFilterID` read
`max(id) + 1` over row ids, while the number clients hold is the `filter_id` column. A migrated
account arriving with ids 0–3 would have had the next visitor handed `1` — replacing a person's saved
filter with somebody else's. The counter is now bounded by the ids in use, which is the set that
actually must not repeat.

The live check, run against a throwaway database built from the real source and then deleted: a
token the person's client received from Synapse (`syt_ZW5p…`, 43 characters) answers
`{"device_id":"DMLUGAXTSQ","user_id":"@enimatek:matrix.enimatek.nl"}` on `/account/whoami` and syncs,
while an invented string gets 401.

### M8. `-verify`, the runbook, and the honest limits

- [x] `lattice import-synapse -verify -user …` reads both sides and asks twelve questions per account:
      the account and its flags, a hash that still authenticates (with the `synapse`-scheme pepper note),
      every real device, device keys with their self-signatures verified, the *current* cross-signing key
      per usage, the one-time and fallback pools, account data byte for byte, backup versions with their
      `auth_data` and every stored session, push rules and switches, pusher gateway data, saved filters,
      and access tokens. It exits non-zero on any difference and `-json` answers in one document, so a
      migration script can gate on it (`internal/synapseimport/verify.go`).
      What the plan sketched as "diff the rows" turned out to need one more thing to be true: the
      exclusions are not re-derived here but read from the same predicates the writer uses
      (`classifyPushRule`, `tokenImportable`, the hidden-device set, the current-key-per-usage split,
      `Deleted` versions). A verifier that decided for itself would report a hole wherever the import
      made a judgement, and an operator gating a cutover on it would learn to distrust the exit code.
      Two differences are notes rather than failures: a pool that shrank (the person's own devices
      consume keys, so failing on that is right for a day) and rows this server has because the account
      is being *used*. A target holding **more** than the source is always a difference.
- [x] [MIGRATE.md](MIGRATE.md): the runbook — the copy (`sqlite3.Connection.backup` over a `mode=ro`
      connection, never `cp` of a live WAL database), `-dry-run` first, one account first, `-verify`, the
      cutover order (stop the Synapse before the run that moves keys, start Lattice after the import so
      its counter begins above the imported positions), the pepper and when it can leave, rollback, and
      the limits. Written against the live server rather than as an intention: the rehearsal of section 4
      is the real six accounts.
- [x] The limits, in the runbook and not only here: history does not come with the user; media ids name
      the old server; the private Olm account and the private cross-signing keys are in no database and
      no tool moves them; third-party IDs are dropped; a peer that refuses `m.device_list_update` keeps
      its stale cache until it decides otherwise.
- [ ] Exit criteria: a second operator follows `docs/MIGRATE.md` against a lab Synapse without asking
      questions that are not answered in it. (The rehearsal on the live server ends with six accounts
      matching and exit 0, and with a deleted device key naming itself and exit 1; that is this command
      proving itself, not a second pair of hands.)

### M10. The rooms a person is in (added 2026-12-04 by the acceptance criterion)

The criterion arrived in the operator's words, and it is worth keeping them: *an account can be moved
from Synapse, and Lattice is a drop-in replacement for Synapse in its most basic form — the user does
not have to log in again at the switch and is still in their channels.*

That is two requirements, and the second one was not in this plan. M2..M8 move a person's own data.
Which rooms they belong to is not their data: it is the room's, held as state by every server in the
room, and the old server kept a copy of that answer per (user, room) in `local_current_membership`. A
Lattice that does not have it shows an empty room list to somebody the rest of the world still
believes is in twelve rooms — which is worse than a slow migration, because it looks like the
migration ate their chats.

- [x] A `rooms` section: the memberships the source counts (`join`, `invite`, and `leave` kept as a
      room they left, since Lattice answers a departed member's window too), and each room's
      **current state** — the events themselves, byte for byte, plus the room row with its version.
      Not its history: those events are stored as outliers (`not_in_timeline`), because they are
      where this server's knowledge ends rather than a timeline to show somebody.
- [x] The two invariants under the visible one, both of which fail silently:
      *speakable* — a room without its `m.room.power_levels` is a name in a list, because this server
      authorises a new event against its own state; and *reachable* — a room whose **other members**
      are unknown has nobody to send to, so a message goes nowhere and nothing says so. The section
      therefore writes the membership rows of every member the state names, not just the imported
      user's.
      A third, smaller one: a room with no forward extremity has no `prev_events` for the next event,
      which is a message no peer will look at — so the leaves of what was imported are seeded.
- [x] The first request after a takeover answers `M_UNKNOWN_POS`, not `M_INVALID_PARAM`. A person who
      does not log in again keeps their client, and their client keeps the *old server's* `since`
      token, which this server cannot read. The specification's answer is `M_UNKNOWN_POS` — a client
      acts on it by dropping the token and syncing from the start, one invisible full sync — where a
      request error is a message a client shows and retries. `internal/service/service.go` `ParseToken`,
      with `/sync` and `/messages` both covered by tests.
- [x] Exit criteria, measured. On a fixture: `/sync` answers with the rooms and their `m.room.name`,
      an invite stays an invite, a left room is not joined, a room whose state the source lacks still
      appears (and is said to be unspeakable), and **a message sent into an imported room is
      authorised and comes back on the next sync**, with extremities to attach to afterwards. On the
      live source: 50 memberships and 377 state events across six accounts, `-verify` clean at exit 0
      for membership and byte-equal state, and one deleted membership naming
      `!CcWjxySPScWJEleZKD:matrix.org as join` at exit 1.
- [ ] Still open, said rather than hidden: **scrolling back meets an empty room.** Reading an event by
      id works; asking a peer for the past of a room does not yet (`docs/TODO.md`), so a migrated room
      shows its new messages and stops when the person scrolls up. That is the difference between
      "drop-in replacement in its most basic form" and "the whole server", and the runbook says it in
      the section an operator reads before the cutover, not after.

### M11. Media, without re-uploading it (added 2026-12-06, by the operator asking what is left)

**The one idea that makes this possible.** A media reference is `mxc://<server>/<media id>`, and a
takeover keeps the server part: `matrix.enimatek.nl` is this server now. So the bytes can be written
into Lattice's media store **under the id Synapse gave them**, and every `mxc://` URI already inside
imported events, room avatars and account data resolves again. Nothing is rewritten, because nothing was
renamed. The earlier line in this file — "media: re-uploading changes MXC ids" — was true of
re-uploading and was never true of importing; it is corrected here rather than quietly deleted.

**Measured on the source on 2026-12-06** (Synapse 1.165, `/opt/storage/enimatek/synapse/media_store`):

| what | rows recorded | bytes recorded | bytes on disk |
| --- | --- | --- | --- |
| `local_media_repository` (this server's own content) | 3 371 | 1 190 MB | **383 MB** in `local_content` |
| `local_media_repository_thumbnails` | 10 139 | 398 MB | 152 MB |
| `remote_media_cache` + thumbnails (other servers' content) | — | — | 2.4 GB + 1.6 GB |
| avatars: the local ids referenced by imported state **and account data** | **43** | **1.6 MB** | 42 present, 1 gone |

*(The first count here said 8 objects / 1.4 MB; it had asked one account's room state. The built
selection reads the state and the account data of all five and finds 43, of which 40 are PNGs.)*

By type the local store is octet-stream 502 MB, gif 266 MB, png 210 MB, jpeg 129 MB, mp4 55 MB.

Two things fall out of that table and both belong in the design. The recorded bytes are three times the
bytes on disk, so **the walk goes file-first, not row-first**: every object under
`local_content/<xx>/<id>`, joined to its row for `media_type`, `upload_name`, `user_id` and
`created_ts`, with rows that have no file reported as orphans instead of written as empty content. And
"all avatars" is a 1.4 MB, eight-object problem — the visible thing people notice after a media-less
migration is nearly free, which changes what a sensible default is.

**Shape of the section** (opt-in, like `sessions`):

- [x] `-media none|avatars|recent|all`, with `-media-store <dir>`: `avatars` writes only the ids the
      imported state and account data point at; `recent` adds what `-media-since` covers and keeps every
      referenced file whatever its age (a picture a person sees on every room list does not age out);
      `all` takes the whole `local_content` tree.
- [x] `-media-since 90d` and `-media-max 500MB` as caps, applied to the row's `created_ts` (the file's
      mtime when no row names it). Files are taken newest first, so a cap keeps what a person is most
      likely to open. `-dry-run` prints the plan - how many of how many, how many bytes, and a line per
      reason something stayed behind - before anything moves.
- [x] Written with `origin = <server name>`, `media_id` unchanged, `content_type` from `media_type`,
      `file_name` from `upload_name`, `user_id` from the row. `Size` always equals the bytes written,
      because the download path reads a row with no size and no blob as an upload still on its way.
      The `(origin, media_id)` pair is already the upsert key, so a rerun reports "already here"; a row
      whose length differs from the source's is left alone unless `-force`, because two servers holding
      different bytes under one name is a disagreement an operator should decide, not a tool.
- [x] **Not imported, each with its own reason line:** `remote_media_cache*` (2.4 GB and 1.6 GB of
      thumbnails: other servers' content, which this server may cache on demand but never serves as its
      own), the 26 rows with `url_cache` set (previews, dated by fetch day, belonging to the site the link
      names), `quarantined_by` rows (an admin said do not serve this), and thumbnails (152 MB, all derived
      — Lattice generates its own).
- [x] **The cost, said out loud:** Lattice stores content in the database (`persist.Media.Blob`), so the
      imported bytes land in `lattice.db` and every backup follows them. 383 MB of content means a database
      several hundred MB larger, which is a fine trade or a bad one depending on the box — hence the caps,
      and hence the dry-run byte total.

**Exit criteria.** A file count and byte total in the report equal to what was copied; a sample of
`GET /_matrix/media/v3/download/<domain>/<id>` byte-equal to the source file with `Content-Type` from the
row; an avatar rendering in a client without a re-upload; a re-run reporting "already here" for every
object; and a list of rows without files whose count matches the row-minus-file gap in the table above.

**Status (2026-12-06).** Built and rehearsed on the real source into a throwaway database: 43 pieces,
1 665 785 bytes, `size` equal to `length(blob)` on every row, 40 PNGs and 3 JPEGs, the orphan and reason
counts matching the table above line for line. Covered by `TestImportSynapseCarriesThePicturesTheRooms
PointAt` (which reads the `mxc://` out of the imported room state and asks the running server for exactly
that) and `TestImportSynapseContentWindowAndCap`. Still open: an avatar rendering in a real Element
(that is the operator's eyes), and applying it to the live `matrix.enimatek.nl` database, which is a
write to a running server and therefore an operator action.

### M12. A window on the timeline (added 2026-12-06: "everything up to X weeks, including avatars")

The rooms arrive with their state but no timeline, so a room opens empty and scrolling back stops at the
import. A window fixes exactly that, and the source says it is cheap:

| window | events | JSON |
| --- | --- | --- |
| last 7 days | 3 078 | 6.6 MB |
| last 30 days | 10 053 | 20.6 MB |
| last 90 days | 20 152 | 28.6 MB |
| everything | 85 633 | 83.3 MB |

- [x] `-history-since 90d` walks `events` + `event_json` for the rooms the imported members hold (the
      rooms as this run wrote them, so a server-wide window cannot drag in rooms nobody here is in) and
      stores them as ordinary timeline events — **not** outliers, because `hiddenFromTimeline` filters
      `not_in_timeline` out of every read, which M10 learned while storing state. Synapse's `outlier`
      events are left out: they are an event a server heard about and never verified.
- [x] Stream positions come from this server's own counter (the rule from M3: never copy a `stream_id`);
      the graph ends are repaired per room afterwards (`EventRepo.RepairRoomGraphLeaves`), because a leaf
      is retired only by the write that cites it and a fill written oldest-first leaves the join event
      beside the carried events; and the import notifies nobody and queues nothing — history is not an
      event that just happened.
- [x] Redactions, edits and replies come along as themselves: the relation columns are filled in (so
      `/threads` and `/relations` see what they point at, which the direct write would otherwise lose)
      and an `m.room.redaction` in the window marks its target. `/messages` pages, `/search` and backfill
      then have something local to work with.
- [x] `-dry-run` sizes the window before anything moves: 30 days is 9 215 events / 18.5 MB, 90 days
      19 277 / 26.5 MB, a year 62 393 / 61.7 MB, across the 16 rooms these accounts share.
- [ ] The caveat is the one M10 already carries, and it grows: these events were signed by the old
      server's signing key (`ed25519:a_tPNY`). Peers that already hold them dedupe by id, which is every
      peer in this deployment; a peer that has never seen them cannot verify them, because this server
      publishes only its own key (`ed25519:3F8d50EQ`). The report says how many events arrive under a key
      this server does not publish.
- [ ] A redaction whose target predates the window destroys nothing here: the message stays readable on
      this server although the old one hid it. The count is reported ("redaction(s) whose event stayed
      behind"); the cure is a wider window, and the honest limit is that "everything" is 83 MB.

**Status (2026-12-06).** Built and rehearsed on the real source: 19 146 events into 16 rooms, 131 already
here (the state events of the window, which the rooms section carried), 37 redactions applied. Covered by
`TestImportSynapseCarriesTheConversationOfTheWindow` — which pages `/messages` back to the carried
messages, refuses to accept the ones outside the window, and then sends a new message to prove the room
did not fork — and by `TestImportSynapseLeavesTheTimelineAloneByDefault` for the default of carrying
nothing.

### M9. Stretch: the whole server, twice

- [ ] Batch mode over `-all` with a resumable cursor and a per-account report file — forty accounts is a
      script, four is a shell loop, and a run that dies on account eleven should not restart from one.
- [ ] A second, delta pass (keys, backup, account data, receipts since a position) so an operator can
      import while the old server is still live and do a short final pass at cutover. This is only
      worth building once M8's diff is trustworthy.
- [ ] `receipts` as a first-class section rather than optional.

## Testing

- [ ] `tests/fixtures/synapse`: a builder that writes a synthetic Synapse SQLite database with the tables
      above and one row per edge case this plan names — a hash made over a pepper, a password that is not
      NFKC-stable, a used fallback key, a claimed one-time key, a cross-signing signature whose target is
      absent, a pusher whose token is missing, a room-scoped account-data row, a deleted backup version, a
      `user_type: bot` account, an `appservice_id` account. A fixture whose rows are only the easy cases
      tests the mapping and nothing else.
- [ ] Unit tests on the mapping as pure functions (row in → model out), including every drop and its
      reason, so the report is covered by tests rather than by hope.
- [ ] `tests/compat` coverage of the whole user-visible path: import → `/login` with the source password →
      `/keys/query` byte-compares against the fixture → `/room_keys/version` and `/room_keys/keys` →
      `/sync` account data → `/pushers` → login a second time and assert the stored hash has been rewritten
      in Lattice's form and the scheme marker cleared.
- [ ] `tests/federation`: two Lattice servers, a user imported under a name the peer knows, and an
      assertion that the peer re-queries and ends up holding the imported keys. This is the one test that
      covers the failure mode in the second half of "The two places…".
- [ ] The Complement suite is *not* the test for this: it would need a Synapse to import from, and no
      upstream test does. Document the manual run instead, next to the fixture.

## Non-goals

- Room history beyond the window M12 carries. A homeserver's full history is not an attribute of a user,
  and the state a room needs to authorise sending is imported (M10); the last few months of timeline
  arrived as M12 because the operator asked what "everything up to X weeks" would cost and the answer was
  29 MB for ninety days. Anything older stays a question for peers, which is what backfill is for.
- Media re-uploaded through the client API. Importing the bytes under their existing ids (M11) is what
  makes this a copy rather than a rewrite: the domain does not change, so the ids keep naming the same
  content. Remote caches stay with the old server — they were never this server's content to serve.
- The private halves of anything. An Olm account's identity key and the cross-signing private keys live
  in client storage and in SSSS ciphertext; no database has them and no importer can move them. What
  Lattice can do is carry the SSSS rows and the backup so the client's own recovery flow still works, and
  say so.
- Making third-party identifiers exist, or building the verification flows around them.
- A Synapse admin-API transport (an HTTP import from a running Synapse). If it is ever built it reuses
  everything from M2 onwards; the database is the only source in this plan because it is the only one that
  needs nothing running on the other side.
- Bridges of any kind (MSC3861, ghost users, relaying through the old server).

## Open, needing the operator

Two of the six questions this plan opened with are answered by the measurement above: the source is SQLite,
so SQLite is the only source and no new dependency enters; and with no new dependency there is no reason for
a separate binary, so the command ships in `internal/cli` with the other operator commands. What is left, in
the order that unblocks work:

1. **Domain: takeover or new identity?** — **answered by the operator on 2026-12-04: takeover**, and the
   feature is built generic over any Synapse SQLite database rather than over this one, usable as
   setup-time initialisation (a `-db` path that does not exist yet is created). The text below is kept
   because it is the reason the crypto sections are gated on a domain match in code.

   The source serves `matrix.enimatek.nl`, this Lattice serves
   `lattice.cybertim.net`, and the two answers order the steps differently. *Takeover* means Lattice runs
   with `-server-name matrix.enimatek.nl`, the Synapse stops, the delegation for that domain is repointed,
   MXIDs stay as they are — and then M4 (device and cross-signing keys) and the crypto half of M5 (SSSS
   secrets, key backup) are the point of the whole feature, with the outbound device-list position starting
   above the **1211** this source published. *New identity* means `@weena:lattice.cybertim.net` succeeding
   `@weena:matrix.enimatek.nl`, and then signed material cannot come at all: device keys and cross-signing
   keys sign `user_id`, and a key backup's `auth_data.signatures` were made by the old user's master key, so
   importing them hands a client a device it can never verify and a backup it will refuse. What survives a
   domain change is the password hash, the profile, push rules and pushers, `user_filters`, and the
   account-data types that are only references (`m.direct`, the ignore list, client settings) — a smaller
   feature, but a real one. M1, M2, M3 and the non-crypto half of M5 are the same work either way, so M1 can
   start before this is answered; M4 cannot.
2. ~~Password default~~ — built as `verbatim`, with `reset:<password>` and `lock` alongside it.
   The source configures no pepper, so the argument for forcing resets was never strong.
2b. ~~Existing account~~ — built as: skipped and named, unless `-force`. The key-diff printing the
   question mentioned waits for M4, because there is nothing to diff until keys are written.
3. Should an import into an account that already exists be refused outright, or is `-force` with a printed
   key diff enough?
4. How far into receipts and notification counters should v1 go, given that rooms may not exist here yet —
   this Lattice shares rooms with that Synapse, so some of them do already.
5. Whole-server batch (`-all`) in v1, or deliberately per-account so the blast radius of a mistake is one
   person? Six accounts is small enough that `-user` six times is honest.
