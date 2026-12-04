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
| `pushers` (pushkey, kind, app_id, data, lang, access_token) | push endpoints | `persist.Pusher` | yes | Synapse's `access_token` is a foreign key into `access_tokens`; Lattice names the device instead, so resolve it to the device that token belonged to. A pusher whose token is not among the imported ones is reported, not attached to a device at random |
| `access_tokens`, `refresh_tokens` | live sessions | `persist.Session` | opt-in | off by default: importing a token mints a working session for whoever holds the old string. With `-sessions`, `NextBatchToken` is set from the *target's* current position — a Synapse `since` value means nothing here |
| `user_threepids` (medium, address, validated_at) | email / phone numbers | **nowhere** | no | Lattice keeps no contact addresses on purpose (`internal/service/threepid.go`), and inventing that feature is not a side effect of a migration. Report the count per medium, never the addresses — they are someone's PII |
| `receipts_linearized`, `receipts_graph` | read position | `persist.Receipt`, `persist.ReadMarker` | optional | only for rooms this server already has; the scope is (room, user, type, thread_id) since the MSC4102 work, so a threaded receipt must not overwrite the unthreaded one |
| `event_push_actions`, `event_push_summary` | unread counts | `persist.Notification` | optional | the summary is derived, so import the actions and let Lattice recount |
| `local_media_repository` + files | uploads | — | no | MXC ids are per-server: the media would have to be re-uploaded and every event that references it rewritten, which is a room-history migration wearing a user's clothes |
| `rooms`, `events`, `room_memberships`, `state_*` | the server's history | — | no | see Non-goals |

## The command

It belongs in `internal/cli`, next to `add-user`, `remove-user` and `users`, with the behaviour that
package already has: the same flags and `LATTICE_*` variables as the server, and a database opened the way
the server opens it (pure-Go SQLite, WAL, busy timeout) so the command works against a running homeserver
without stopping it.

```
lattice import-synapse -source /dump/synapse.db -user @tim:example.org
lattice import-synapse -source "host=db user=synapse dbname=synapse sslmode=require" -all -dry-run
```

| flag | meaning |
|---|---|
| `-source` | path to a SQLite file, or a PostgreSQL DSN. Opened read-only, always |
| `-user` / `-all` | repeatable MXID list, or every local account. At least one is required |
| `-dry-run` | read the source, print the report, write nothing. This is the flag an operator runs first and the one a runbook quotes |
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

**Where the Postgres driver comes from** is the one new dependency this needs. SQLite is free — the
pure-Go driver is already in the tree (`ncruces/go-sqlite3`). For Postgres the recommendation is
`github.com/lib/pq`: pure Go, no CGO, maintenance-mode but stable, and everything this command does to a
source is `SELECT`. Behind a small `synapseSource` interface (`open`, `tableExists`, `rows…`) with two
implementations, so swapping to `jackc/pgx` later is one file rather than a rewrite. The cost is real and
should be said out loud: the server binary carries a Postgres client that only an operator command uses.
The alternative is a separate binary (`cmd/lattice-import`) linking the same packages — see Open.

**Probe, do not recite.** Synapse's tables move between versions, and this table was checked against the
schema rather than against memory: the device-key table is `e2e_device_keys_json` (the older name
`e2e_device_keys`, which turns up in old code and older blog posts, appears nowhere in schema 72), and a
table of client-reported inbound sessions named `device_inbound_session_ids` — which one would happily
have written into this plan from memory — appears in neither schema 72 nor `devices.py` nor
`registration.py`. Whatever a `develop` HEAD adds next spring is likewise not in this table. The importer therefore asks the source
which of its expected tables exist and reports the rest, instead of failing on a missing table or
trusting a list written down in a document. This table is the intent; the source's own catalog is the
truth.

## The steps

Work them in the order **M1, M2, M3, M4, M5, M6, M7, M8**. The order is not taste: M3 touches the login
path and M4 touches what the network believes about this server, so each gets its own step and its own
tests before anything is allowed to depend on it. M9 is a stretch.

### M1. A command that reads a Synapse database and writes nothing

- [ ] `internal/cli/import_synapse.go`: the flag set (`-source`, `-user`, `-all`, `-dry-run`, `-json`),
      registered in `commands()` and therefore in `IsCommand`, so `lattice import-synapse` is an operator
      command and not a server flag.
- [ ] `internal/synapseimport/source.go`: the `synapseSource` interface, a SQLite implementation using
      the driver already in the tree, and a Postgres one behind `lib/pq`. Both opened read-only, with a
      test that a write attempt through the returned handle fails.
- [ ] Catalog probe: which of the expected tables and columns exist, printed per source. This is also
      the artifact that tells us which Synapse versions we can actually serve — run it against a real dump
      and paste the output into the docs.
- [ ] `-dry-run` report: the users found, the count of rows per section per user, and what would be
      dropped with the reason. Exit 0, write nothing.
- [ ] Exit criteria: run against a dump of a real Synapse (a single-user lab one is enough) and have the
      counts agree with `psql`/`sqlite3` queries an operator can run themselves.

### M2. The account and the profile

- [ ] `users` → `persist.User`: localpart, admin flag, guest flag, deactivated flag, creation timestamp.
      Refuse an MXID whose domain is not this server's `-server-name`.
- [ ] `profiles` → `persist.ProfileField` (displayname, avatar_url).
- [ ] Reuse the validation `add-user` already applies to a localpart, rather than accepting anything the
      source happens to contain — a Synapse with a weird legacy localpart should produce a report line, not
      an account this server cannot address.
- [ ] `-dry-run` gains a per-user block; `-user` accepts a localpart and a full MXID alike.
- [ ] Exit criteria: `lattice users` shows the imported account with the same flags and the same creation
      date as the source; the sections not yet implemented report as "not imported in this version" rather
      than silently.

### M3. The password they already type

The only step that touches the login path, so it is deliberately alone.

- [ ] A scheme marker on `persist.User` — `PasswordScheme string` with values `lattice` (default, and
      what an empty column means for every existing row) and `synapse` — added to `models()` so
      AutoMigrate adds the column. Do not encode the scheme in `PasswordHash`: a bcrypt string is fixed
      width and a prefix on it would break every other reader of that column.
- [ ] `internal/service/account.go`: at login, when the scheme is `synapse`, check
      `bcrypt.CompareHashAndPassword(hash, NFKC(password) + pepper)` with the 72-byte truncation, matching
      Synapse byte for byte. Pin the behaviour with a hash made by real bcrypt at cost 12 over a known
      pepper, and one vector containing a character where NFKC changes the bytes (`é` as e + combining
      acute, which normalises to the precomposed form) so the normalisation is tested and not assumed.
- [ ] On the first successful login, re-hash in Lattice's own form (`bcrypt.DefaultCost`, no pepper) and
      clear the scheme. The migration then drains itself account by account, and the deployment keeps the
      pepper only until the last imported account has signed in. `-verify` should be able to say how many
      are still on `synapse`.
- [ ] `-password=verbatim|reset|lock`: verbatim is the default; `reset` sets a given password in Lattice's
      form (for an operator who does not want to carry a pepper); `lock` imports the account with no usable
      password and a clear message telling the person to use "forgot password" — better than a login that
      fails forever with a message that says "wrong password".
- [ ] The `Locked` flag already on `persist.User` is what `lock` uses; do not invent a second state.
- [ ] Exit criteria: an imported account logs in with the source password (pepper set), a *second* login
      succeeds after the pepper flag is removed — proving the rewrite happened — and `-verify` reports the
      count of still-un-migrated hashes.

### M4. Devices, keys, and the network finding out

- [ ] `devices` → `persist.Device`, `e2e_device_keys_json` → `persist.DeviceKey`, one-time keys and
      fallback keys → `persist.OneTimeKey` (skipping claimed and used rows), all keyed by the same device
      ids. Key JSON copied verbatim; nothing here is re-signed, because the private halves never left the
      client.
- [ ] Cross-signing: `e2e_cross_signing_keys` → `persist.CrossSigningKey`, then merge
      `e2e_cross_signing_signatures` into the key objects as `signatures.<signer>.<key_id>`. A signature
      whose target is not in the import is reported and dropped. Assert afterwards that every imported key
      object verifies against its own self-signature where it carries one — a cheap check that catches a
      mangling of the JSON encoding, which is the way this silently breaks.
- [ ] Stream positions from Lattice's counter (`db.LatestStreamPos()` plus an increment per row), never
      from the source. For the same-domain case: read the source's `device_lists_stream` maximum and make
      sure this server's outbound device-list position for that user starts above it, so peers that cached
      the Synapse positions do not file the update as stale.
- [ ] Notify: queue the `m.device_list_update` EDUs through the existing path (`DeviceStreamRepo`,
      `queueEDUForDestinations`, `internal/service/fedsend.go:517`) unless `-no-notify`. Report
      destinations queued, not destinations reached — today's log on this very server shows a peer
      answering `M_UNKNOWN: Error handing EDU of type m.device_list_update`.
- [ ] Exit criteria: `/keys/query` on the imported user answers the exact key JSON of the source (byte
      compare in a test), a second Lattice in a test federation re-queries and holds the imported keys,
      and the cross-signing chain master→self-signing→device still verifies client-side (Element, manual,
      documented with a screenshot in the runbook).

### M5. Account data, secrets, and the key backup

- [ ] `account_data` → global `persist.AccountData`, `room_account_data` → per-room rows, contents copied
      unchanged. Positions from Lattice's counter, order from the source's `stream_id` where two rows of
      the same type need one.
- [ ] Key backup: `e2e_room_keys_versions` → `persist.KeyBackupVersion`, `e2e_room_keys` →
      `persist.BackupRoomKey` for the versions that were not deleted.
- [ ] Import the SSSS and cross-signing *account data* (`m.secret_storage.key.*`,
      `m.cross_signing.master|self_signing|user_signing`, `m.megolm_backup.v1`) with the same care as the
      keys: they are encrypted, Lattice stores them without reading them, and they are the only route by
      which a client can get its cross-signing private key back after the move. A runbook line should say
      plainly that a user without their recovery key or their original device loses the ability to sign,
      whatever this command does.
- [ ] Bump whatever makes `/sync` resend (`AccountData.StreamPos` handling is already per-change; check
      that a client syncing from an old token sees the imported rows rather than missing them).
- [ ] Exit criteria: `/sync` on the imported account shows the ignored-user list, the `m.direct` map and
      the secret-storage key ids of the source; `/room_keys/version` and `/room_keys/keys` return the
      imported backup with the same session ids and counts as the source.

### M6. Push: rules and pushers

- [ ] `push_rules` + `push_rules_enable` → `persist.PushRule` (keeping `Positions` for order and `Default`
      for what came from the source's default set), only rows that differ from Lattice's own defaults;
      bump `User.PushRulesVersion` so clients resync.
- [ ] `pushers` → `persist.Pusher`, resolving Synapse's `access_token` foreign key to the device that
      token belonged to. A pusher whose token is absent is reported rather than attached to a device at
      random. `deleted_pushers` is ignored: it is a tombstone, not a wish.
- [ ] Exit criteria: `/pushrules` and `/pushers` answer the imported set, and a message to the imported
      user reaches the push gateway URL from the source — provable against a local sink, which is what the
      push tests in `tests/compat` already do.

### M7. Sessions, if the operator asks

- [ ] `-sessions`: `access_tokens` + `refresh_tokens` → `persist.Session`, with `NextBatchToken` taken
      from the target's current position, `ValidUntilTS` carried over where the source had one, and
      `SoftLogout` false.
- [ ] Say what it means in the report and in the docs: every token imported is a session that works
      immediately on this server for whoever holds it. Default off, and a warning printed when the flag is
      used with `-all`.
- [ ] Exit criteria: an old client (Element on a desktop with the session still in it) talks to Lattice
      without asking to log in, `/versions` and `/sync` work, and *revoking* on the new server
      (`/logout`, `remove-user`) does what it says.

### M8. `-verify`, the runbook, and the honest limits

- [ ] `lattice import-synapse -verify -user …`: read both sides and diff. Key objects by hash, backup
      session ids and counts, account data types, pusher pushkeys, device ids, plus the count of hashes
      still on the `synapse` scheme. Exit non-zero on any difference, so a migration script can gate on it.
- [ ] `docs/MIGRATE.md`: the runbook. Restore-a-copy instructions for Postgres and SQLite, one account
      first, `-dry-run` first, the pepper handling and how long it has to stay, the cutover order (stop
      the old server *before* the import that notifies peers — one domain is served by one homeserver at
      a time, and a peer that can reach both will believe whichever answers last), rollback (the target
      rows this command wrote are identifiable: record the run and its user list in the report).
- [ ] The limits, in the docs and not only in this file: history does not come with the user; media ids
      change; the private Olm account and the private cross-signing keys are not in any database and no
      tool can move them; email addresses are dropped; a peer that refuses `m.device_list_update` keeps
      its stale cache until it decides otherwise.
- [ ] Exit criteria: a second operator follows `docs/MIGRATE.md` against a lab Synapse without asking
      questions that are not answered in it, and `-verify` is clean.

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

- Room history, state, and events. A homeserver's history is not an attribute of a user; rooms arrive
  over federation once the account exists, which is a deployment story, not an import one.
- Media. Re-uploading changes MXC ids, which means rewriting events.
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

1. Sources: is PostgreSQL required from the first version, or is SQLite (free in the tree) enough to start
   and Postgres added in M1b? Almost every production Synapse is Postgres, so the honest answer is probably
   "required", which is why the dependency question below matters.
2. Does `lib/pq` in the server binary bother you, or should the importer be its own binary
   (`cmd/lattice-import`) that links `internal/synapseimport` and `internal/persist`? The command surface
   stays the same either way; only the shipped artefact differs.
3. Password default: `verbatim` with the pepper flag in the deployment, or `lock` and force a reset? The
   first is kinder and keeps a working password; the second never puts a pepper in a server's environment.
4. Should a same-domain import be refused outright when the target account already exists, or is `-force`
   with a printed key diff enough?
5. How far into receipts and notification counters should v1 go, given that rooms may not exist here yet?
6. Whole-server batch (`-all`): wanted for v1, or does v1 stay deliberately per-account so the blast
   radius of a mistake is one person?
