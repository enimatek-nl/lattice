# Switching `matrix.example.org` from Synapse to Lattice

A runbook for replacing the Synapse (and the `jwt.example.org` JWT service beside it) on
`host.example.org` with a second Lattice instance answering the same domain, keeping the accounts
`@operator`, `@family-a`, `@family-c`, `@family-b`, `@bot-a` - same user ids, same passwords, same devices,
same keys, same rooms - and rolling back with one line of Caddy if anything is wrong.

The same steps exist as files - quadlet unit, env shape, the new well-known, the account list and the
three scripts - in [`deploy/switchover/`](../deploy/switchover/README.md); this document is why they
run in that order.

It is written against measurements taken on the host on 2026-12-06, so the numbers below are the
thing you are switching, not an idea of it. Read section 1 and 6 before anything else: 6 is the list
of questions only you can answer, and the answers change the commands.

## 1. What was measured

| | value | how |
| --- | --- | --- |
| Synapse | `ghcr.io/element-hq/synapse:latest`, container `synapse`, host network, `network_mode: "host"` | `podman ps`, `~/iac/docker-compose.yaml:146` |
| domain → server | Caddy `matrix.example.org` → `reverse_proxy /_matrix/* 127.0.0.1:8008` | `~/iac/caddy/Caddyfile:92` |
| federation pointer | `{"m.server": "matrix.example.org:443"}` - federation rides the same HTTPS name, port 8448 is unused | `~/iac/caddy/well-known-server.json` |
| client pointer | `{"m.homeserver": {"base_url": "https://matrix.example.org"}}` plus `org.matrix.msc4143.rtc_foci` naming `livekit_service_url: https://jwt.example.org` - served from a **file**, so it will still say that after the switch unless the `handle` blocks are taken out | `~/iac/caddy/well-known-client.json`, Caddyfile lines 97-114 |
| well-known, after the switch | Lattice answers both paths itself. Measured on `lab.example.org`: client `m.homeserver.base_url` from `-base-url` plus `org.matrix.msc4143.rtc_foci` with `m.livekit` **and** `livekit`; server `{"m.server": "<server_name>:443"}`; both with `Access-Control-Allow-Origin: *`, which a browser needs to read the client one at all | `curl -i https://lab.example.org/.well-known/matrix/{client,server}` |
| JWT service | `synapse-livekit` (`lk-jwt-service`) on `127.0.0.1:6880`, `LIVEKIT_URL=https://sfu.example.org` | compose line 161 |
| database | SQLite: `/srv/matrix/synapse/db/homeserver.db`, 264 MB | `du` |
| media | `/srv/matrix/synapse/media_store`, **4.5 GB** | `du` |
| local accounts | 6: `@operator`, `@family-b`, `@family-a`, `@family-c`, `@bot-a`, `@bot-b` - none deactivated, `appservice_id` null on all | `select name,is_guest,deactivated from users` |
| rooms | 36 rooms, 260 current state events, 29 joined local memberships | same database |
| devices | 59 device rows, 20 device-key objects, cross-signing rows present | same database |
| registration | `enable_registration: false`, a `registration_shared_secret` exists | `homeserver.yaml:22` |
| password pepper | **none configured** - there is no `password_config` block, so the stored bcrypt hashes are over `NFKC(password)` with no pepper | `homeserver.yaml` |
| appservices | none declared, so no bridges to lose | `homeserver.yaml` |
| Lattice today | container `lattice`, quadlet `lattice.container`, host network, `LATTICE_ADDR=:8009`, volume `lattice-data`, `EnvironmentFile=~/.config/lattice.env` | `~/.config/containers/systemd/lattice.container` |
| free space | `/srv/matrix-data` 3.4 TB free, `/` 191 GB free | `df` |
| exposure | firewalld is **inactive** and Caddy runs in **host** network mode; `ss -lntp` shows Synapse on `0.0.0.0:8008` and the lab.example.org instance on `*:8009`, both reachable beside the proxy. The new instance is therefore behind the podman NAT with one published address, `127.0.0.1:8010`, served by `rootlessport` - Caddy reaches it, nobody else does, and no firewall rule is involved (operator rule 2026-12-06: no host networking, firewalld stays as it is, Caddy is the way in) | `ss -lntp`, `podman inspect caddy` |
| this box's own names from a NAT'd container | `ens18` holds the public address as a **/32**, so a NAT'd container dialling `matrix.example.org`, `lab.example.org` or `sfu.example.org` has its packet leave and never come back (refused in 1-2 ms on both `podman` and `pasta`). At `ens19`'s `192.0.2.10` the same names answer 200 and `/_matrix/federation/v1/version` replies - so the unit carries three `AddHost=` lines pointing them at the LAN address, and `net-check.sh` is the command that says whether they still hold | throwaway `curlimages/curl` containers, both network drivers |

`lab.example.org` is untouched by all of this: a second Lattice instance means a second
container, a second port, a second data volume. Both already federate with each other, which is the
evidence that the two can live side by side.

## 2. What the people on that server notice

Comes over, verified by `lattice import-synapse`:

* the user id, the password they already type, the bcrypt cost it was stored at;
* device ids and key material, cross-signing keys (public parts and signatures), one-time key pool,
  fallback keys, the server-side key backup, the SSSS secrets, account data (ignore list, room tags,
  direct chats), push rules and pushers, saved filters, room memberships and each room's current state;
* with `-sessions`, the access tokens too, so a client that is open when you flip stays signed in.

Does **not** come, and this is what to tell them:

* **message history**: the importer copies memberships and state, not the timeline. Scrolling back in
  a room fetches what peers still hold (late-joiner backfill, v0.2.43) - so history is only there
  while a peer in the room still has it. Rooms where Synapse was the only holder lose their past, and
  Synapse stops being a peer the moment you stop it.
* **media**: the 4.5 GB `media_store` stays behind. Old `mxc://matrix.example.org/...` links - images,
  files, avatars - stop resolving. There is no importer for media (the ids in the URLs would have to
  be re-issued), so this is a decision, not an oversight: see Q4 below.
* **third-party IDs** (email, phone) and any identity-server binding; **room history of other
  servers** was never theirs to give.
* a **new device cannot decrypt old E2EE history** unless it can restore the key backup or the person
  has their recovery key. Cross-signing private keys never live in a database, so the server cannot
  hand them over; the recovery key still works, and the key backup comes with the account.
* `@bot-b`: see Q1.

## 3. Phase A - prepare, while Synapse serves everything (about an hour, nothing user-visible)

Work in a directory on the host, e.g. `~/switch`. Nothing in this phase can break the live server:
the source is opened read-only, and the new instance has its own database that nothing points at.

**A1 - a consistent copy of the source.** A live WAL database is not a snapshot; `cp` can catch it
mid-checkpoint.

```bash
mkdir -p ~/switch
podman exec synapse true    # only to prove the container is up
python3 -c 'import sqlite3 as s; \
  a=s.connect("file:/srv/matrix/synapse/db/homeserver.db?mode=ro",uri=True); \
  b=s.connect("/home/operator/switch/homeserver.copy.db"); a.backup(b); b.close(); a.close()'
```

**A2 - the second instance, as a quadlet unit.** Install the two reviewed files rather than
retyping an inline unit, so what runs is what was read:

```bash
cp deploy/switchover/lattice-homeserver.container ~/.config/containers/systemd/
cp deploy/switchover/lattice-homeserver.env.example ~/.config/lattice-homeserver.env
chmod 600 ~/.config/lattice-homeserver.env      # then fill in: two fresh secrets + the LiveKit secret
systemctl --user daemon-reload
systemctl --user start lattice-homeserver.service
curl -s http://127.0.0.1:8010/                # server_name must say matrix.example.org
```

What lives where, so private strings never enter the repository:

| file | keys |
| --- | --- |
| `lattice-homeserver.container` | `Network=podman` (NAT) with `PublishPort=127.0.0.1:8010:8008`, `LATTICE_ADDR=:8008` inside, and the three `AddHost` lines for this box's own names at `192.0.2.10`, `LATTICE_SERVER_NAME=matrix.example.org`, `LATTICE_BASE_URL=https://matrix.example.org`, `LATTICE_FEDERATION=1`, `LATTICE_FEDERATION_ADVERTISE=matrix.example.org`, `LATTICE_DISABLEREGISTRATION=1`, the image, `/import` read-only, and the data as a plain directory
`/home/operator/iac/lattice-homeserver:/data:z` with `User=1000:1000` plus
`PodmanArgs=--userns=keep-id:uid=1000,gid=1000` |
| `~/.config/lattice-homeserver.env` (600) | `LATTICE_JWT_SECRET`, `LATTICE_REGISTRATION_SECRET`, `LATTICE_LIVEKIT_URL/KEY/SECRET`, and `LATTICE_SYNAPSE_PEPPER=` for as long as imported hashes stand (phase D) |

Media needs no line: `-media` defaults to on and its store lives beside the database in `/data`;
`LATTICE_MAX_UPLOAD_SIZE` is only worth setting to change the cap. Flag names as in
`cmd/server/main.go` (`base-url`, `disable-registration`, `registration-secret`, `max-upload-size`,
`synapse-pepper`, `livekit-url/key/secret`), read from the environment as `LATTICE_<THAT_WITH_UNDERSCORES>`,
the spelling `~/.config/lattice.env` already uses.

`net-check.sh` in the same directory answers, in one run, whether the arrangement still holds: a
loopback-only listener, the instance answering through it, and the proxy reachable from inside a NAT'd
container - plus the control case that shows why the `AddHost` lines are there.

The operator's inventory file, `host.example.org:~/iac/docker-compose.yaml` (a git repository), carries the
same story in comments: `STAYS` over caddy, livekit and livekit-redis, `RETIRED BY THE SWITCH - DO NOT
DELETE YET` over synapse, synapse-livekit and livekit-eturnal, and the compose form of `lattice-homeserver`
at the bottom **commented out** - the quadlet unit owns the container today, and a container name cannot
have two owners, because the next `podman-compose up` would recreate the systemd-managed one. Comments
only, verified: `git diff --stat` is 113 insertions and no deletions, `podman-compose config` reads it,
and the file's backup sits beside it as `docker-compose.yaml.bak-<timestamp>`.

Two things in the unit are deliberate and should not be "tidied":

Two things in it are deliberate and should not be "tidied":

* `Network=host`, for the reason written in `lattice.container`: in a container network namespace
  this machine's own public names resolve back to the container and federation pushes never leave.
* the pepper as an **empty** value. Synapse has no `password_config` block, so its hashes are over
  `NFKC(password)` with no pepper. If `homeserver.yaml` ever grows a pepper, that is the value that
  goes here - check before the first login, because a wrong pepper means "wrong password", not an error.

```bash
systemctl --user daemon-reload
systemctl --user start lattice-homeserver.service
curl -s http://127.0.0.1:8010/ | head -3      # server_name must say matrix.example.org
```

**A3 - the report, writing nothing.**

```bash
podman exec lattice-homeserver lattice import-synapse \
  -source /import/homeserver.copy.db -db /data/lattice.db \
  -user operator -user family-a -user max -user family-b -user bot-a \
  -server-name matrix.example.org -dry-run -json | tee ~/switch/report.dry.json
```

Read the drop report before writing: it names every field it will leave behind and why. `-user`
takes a bare localpart, so the five named accounts only - `@bot-b` is out per Q1.

**A4 - the write, into the shadow database.**

```bash
podman exec lattice-homeserver lattice import-synapse \
  -source /import/homeserver.copy.db -db /data/lattice.db \
  -user operator -user family-a -user max -user family-b -user bot-a \
  -server-name matrix.example.org -password verbatim -yes
```

`-sessions` is **not** here: a carried token is a live session for whoever holds the string, so it is
taken during the switch (phase B) as late as possible, and only if Q2 says yes.

**A5 - `-verify`, the exit code is the answer.**

```bash
podman exec lattice-homeserver lattice import-synapse \
  -source /import/homeserver.copy.db -db /data/lattice.db \
  -user operator -user family-a -max -family-b -bot-a \
  -server-name matrix.example.org -verify -json | tee ~/switch/report.verify.json
echo "verify exit: $?"
```

Twelve questions per account, per section: identity, devices, key objects (present, byte-equal,
self-verifying), cross-signing, backup, account data, SSSS, push, filters, rooms. Non-zero means
something did not land; read `differences`, do not shrug at it.

**A6 - prove it answers as that domain**, from the host:

```bash
curl -s http://127.0.0.1:8010/_matrix/client/versions | tr , '\n' | grep -c msc   # 1.11 today
curl -s -X POST http://127.0.0.1:8010/_matrix/client/v3/login -H 'Content-Type: application/json' \
  -d '{"type":"m.login.password","identifier":{"type":"m.id.user","user":"operator"},"password":"<the real one>"}'
```

A login that returns a token is the whole password story proven: same MXID, same password, and the
first success rewrites the hash so the pepper rule stops mattering. Then, with that token:
`/sync` (rooms the import says they are in must be there), `/keys/query` for their own user (key JSON
byte-equal to what Synapse answers), `/rooms/{id}/state/m.room.member/{their mxid}` (`join`).

**A7 - the browser rehearsal (optional, 15 minutes, worth it).** Caddy cannot answer
`matrix.example.org` twice, so give the shadow instance a temporary name of its own and log in to
Element against it by hand - that is the closest thing to seeing the switch before it happens:

```
matrix-test.operator.nl { reverse_proxy 127.0.0.1:8010 }
```

(`_matrix` paths included, so no path prefix; Element's "Edit homeserver" points at
`https://matrix-test.operator.nl`.) Remove the block after the rehearsal.

## 4. Phase B - the switch (aim: under five minutes with nothing written on either side)

The order is what makes rollback trivial: **freeze the source, take the delta, point the name, watch.**

```bash
# 1. freeze: no new writes to import, and no two servers answering one domain
podman stop synapse-livekit
podman stop synapse
podman ps --filter name=synapse --format '{{.Names}} {{.Status}}'    # both must be gone
```

```bash
# 2. a fresh copy - with Synapse stopped, this is a clean snapshot including -wal
rm -f ~/switch/homeserver.copy.db*
cp /srv/matrix/synapse/db/homeserver.db ~/switch/homeserver.copy.db
cp /srv/matrix/synapse/db/homeserver.db-wal ~/switch/homeserver.copy.db-wal 2>/dev/null || true
podman exec lattice-homeserver chown -R 1000:1000 /import 2>/dev/null || true
```

```bash
# 3. the delta, idempotent: existing accounts are updated with -force
podman exec lattice-homeserver lattice import-synapse \
  -source /import/homeserver.copy.db -db /data/lattice.db \
  -user operator -user family-a -user max -user family-b -user bot-a \
  -server-name matrix.example.org -password verbatim -sessions -force -yes
```

`@bot-b` is not in the list (Q1: it does not move); `-sessions` is (Q2: open clients stay signed in).

```bash
# 4. same server still running the old signing keys - never start two servers with the same name.
#    Lattice keeps its own signing key in its data volume, which is correct and expected:
#    from now on matrix.example.org signs with a Lattice key, and peers fetch it the normal way.
systemctl --user restart lattice-homeserver.service
curl -s http://127.0.0.1:8010 | python3 -c 'import sys,json; d=json.load(sys.stdin); print(d)'
```

**5 - flip Caddy.** Two edits to `~/iac/caddy/Caddyfile`, both inside the `matrix.example.org` block, and
`deploy/switchover/phase-b.sh --flip` does exactly these with a timestamped backup first.

*5a - the port:*

```
matrix.example.org {
	root * /www/matrix.example.org
	file_server
	reverse_proxy /_matrix/* 127.0.0.1:8010      # was 127.0.0.1:8008
	...
}
```

*5b - the well-known: delete, do not rewrite.* Lattice answers `/.well-known/matrix/client` and
`/.well-known/matrix/server` itself, built from its own `-base-url` and LiveKit settings, so these two
blocks in the site have to go:

```
	handle /.well-known/matrix/client { root * /static; try_files /client =404; file_server; ... }
	handle /.well-known/matrix/server { root * /static; try_files /server =404; file_server; ... }
```

Nothing is written into `~/iac/caddy/well-known-client.json` to replace them - a file left beside a
homeserver answers **for** it, and this one currently advertises `livekit_service_url:
https://jwt.example.org`, which after the switch would send every client to a service nobody
runs. `phase-b.sh` removes the blocks with brace counting and prints how many went; `/static/server`
does not matter, because Lattice's answer for the federation pointer is `matrix.example.org:443`, the
same thing the file says today.

What Lattice then answers, which is the point of the change - both transport spellings, no service URL:

```json
{ "m.homeserver": { "base_url": "https://matrix.example.org" },
  "org.matrix.msc4143.rtc_foci": [
    { "type": "m.livekit", "url": "wss://sfu.example.org", "server_name": "matrix.example.org" },
    { "type": "livekit",   "url": "wss://sfu.example.org", "server_name": "matrix.example.org" } ] }
```

Both spellings because element-call asks for `["m.livekit","livekit"]` while an older build asks for
`["livekit"]` alone and throws `MatrixRTCTransportMissingError` on an answer it cannot use (the
`MISSING_MATRIX_RTC_TRANSPORT` screen on lab.example.org before v0.2.45). `livekit_service_url` is
never published: it names a standalone JWT service, and the point of the switch is that there is one
issuer - `docs/LEGACY.md` row L7.

```bash
podman exec caddy caddy reload --config /etc/caddy/Caddyfile
curl -s https://matrix.example.org/_matrix/client/versions | head -c 120   # 200 from Lattice
```

**6 - read it back like a user, not like a log:**

```bash
curl -s https://matrix.example.org/.well-known/matrix/client
curl -s https://matrix.example.org | python3 -c 'import sys,json;print(json.load(sys.stdin))'
podman logs --since 2m lattice-homeserver > /tmp/eni.log 2>&1; tail -20 /tmp/eni.log
```

Then the five people open their clients. Expected and normal: E2EE re-establishing itself, a prompt to
confirm a new session or to enter the recovery key once, and empty scrollback in rooms whose history
nobody else holds. **Stay in this window before sending anything** - it is what keeps rollback cheap.

## 5. Rollback

**5.1 - inside the window, nothing written yet (the good case).** Three commands, and the
half-minute of downtime is the only cost:

```bash
podman stop lattice-homeserver
sed -i 's#reverse_proxy /_matrix/\* 127.0.0.1:8010#reverse_proxy /_matrix/* 127.0.0.1:8008#' ~/iac/caddy/Caddyfile
# Synapse needs its well-known back, and it came from those two static handle blocks: restore
# ~/switch/Caddyfile.bak.<stamp> (rollback.sh does that) rather than editing the port alone, or
# Synapse answers without the .well-known it and the JWT service depend on.
podman exec caddy caddy reload --config /etc/caddy/Caddyfile
podman start synapse synapse-livekit
curl -s https://matrix.example.org/_matrix/client/versions | head -c 80    # Synapse answers again
```

Nothing was written by Lattice, Synapse's database and volume are untouched, its signing key is
unchanged, and peers never saw a second identity. The shadow database and `~/switch` can stay for the
next attempt.

**5.2 - after Lattice wrote: honest version.** There is no "export to Synapse". Events Lattice sent
are on the peers and unknown to Synapse; the rooms keep working because peers keep sending new events,
but Synapse's own view of those rooms has holes, and the imported accounts' device keys on peers are
the ones Lattice published. Expect unreadable messages in the affected rooms. So:

* rollback stays **possible** the whole time, but after the first message it is a repair job, not a flip;
* keep `lattice-homeserver`, its volume and `~/switch/*.json` until you are sure - deleting them turns a
  bad day into a lost account;
* the rule that keeps 5.2 rare: **the switch is not done until the five accounts have synced, and you
  do not send anything you would hate to lose for the first thirty minutes.**

**5.3 - the pieces you never touch during a rollback**: `livekit` and `livekit-redis` (the two
services Lattice does not replace) and Synapse's `/data` volumes. `livekit-eturnal` was stopped on
2026-12-07 (§5.4) and the lab instance was decommissioned (§11.7), so neither is in a rollback path.

### 5.4 - `livekit-eturnal`: keep for the window, then it is yours to delete

Measured on 2026-12-06, because "is it still needed" deserves a measurement and not an opinion:

* `eturnal` is a TURN server, and the only thing that ever hands a client its address is Synapse:
  `homeserver.yaml` has `turn_uris: ["turns:turn.example.org?transport=udp",
  "turns:turn.example.org?transport=tcp"]`, `turn_shared_secret`, `turn_user_lifetime: 1h` - that is
  the **legacy 1:1 call** (`m.call` ICE) path, which reaches the client through
  `GET /_matrix/client/v3/voip/turnServer`.
* MatrixRTC does not go through it. LiveKit relays its own media and has its own TURN, which on this
  box is `turn: enabled: false` in `~/iac/livekit/livekit.yaml`. Nothing in the MatrixRTC path asks a
  TURN server this way at all.
* Lattice answers `/_matrix/client/v3/voip/turnServer` with empty `uris` on purpose ("Lattice runs no
  TURN server, so clients are told to place calls without relays rather than shown an error they
  cannot act on" - `internal/api/thirdparty.go`), and Lattice does not speak legacy 1:1 calls in the
  first place. So after the switch, nothing on this host asks for eturnal.
* What the measurement adds is that it is already half-dead: `turns:` means TURN-over-TLS and its
  default port is 5349, and `ss -lntp` shows **no listener on 5349**. eturnal listens on 3478
  (udp, tcp and TLS with Caddy's ACME certificate for `turn.example.org`, which verifies). A client
  honouring the URI it was given never reached the relay.

**Done on 2026-12-07.** The window passed with real traffic through the new server, and the operator
asked why it was still up - so it was measured again before stopping: **0 TURN allocations in the
container's entire log**, and Synapse has been inactive since the flip, which is the only thing that
ever handed out those credentials. `podman stop livekit-eturnal`, and the service block in
`~/iac/docker-compose.yaml` now says STOPPED with this reasoning and the one command to bring it back
(`podman start -a livekit-eturnal`). Nothing to delete was deleted: the `turn.example.org` site in
Caddy stays until the Synapse directory goes, because deleting it costs a proxy restart and buys a
hostname that already answers nothing.

The rule that comes out of it: keep the container through a rollback window only when something can
still ask it. What to remove afterwards: `livekit-eturnal` from
`~/iac/docker-compose.yaml`, the `turn_uris`/`turn_shared_secret` lines with Synapse, and the
`turn.example.org { abort }` line in Caddy.

Do not "fix" legacy TURN by opening 5349. If relays turn out to matter, the modern path is the one
that needs them - LiveKit's own `turn:` block, whose enabling is written up as an RTC item in
[RTC-PLAN.md](RTC-PLAN.md).

## 6. Questions - three answered on 2026-12-06, three left

* **Q1 - ANSWERED: `@bot-b` does not move.** `deploy/switchover/accounts.txt` holds the five. The
  consequence, said once rather than discovered later: while Synapse is stopped `@bot-b` simply is
  not there, and it returns on a rollback because its account never left the source database. Rooms
  imported for the five still carry its `m.room.member` row as part of the room's state - that is what
  was true at import time - but nothing can speak as it here, so a room that depends on it should have
  it re-invited elsewhere or run somewhere that holds the account.
* **Q2 - ANSWERED: `-sessions` yes.** Every access token in the source becomes a live session on
  Lattice, so a client open when the name flips stays signed in. That is what makes the switch quiet,
  and the price is a set of credentials now valid here. Each person can see and end their own sessions
  in Element (Settings &rarr; Security &rarr; Sessions); an operator-side view of the sessions this
  server holds is not built yet, so do not assume you can audit the carried tokens from the host -
  TODO carries it as "an operator view of sessions", worth building before a takeover like this.
* **Rollback holes - ANSWERED: accepted.** The operator decided (2026-12-06) that the holes described
  in 5.2 are an acceptable price for rolling back late. That is a judgement about the window, not a
  licence in it: the flip still happens with Synapse frozen, and the advice still stands that nothing
  you would hate to lose goes out in the first thirty minutes.

Still open; both change commands, neither changes the shape of the plan:

* **Q3 - how long Synapse stays stopped-but-present.** Suggested seven days: long enough for "did
  something break in a room I only visit on Mondays?", short enough that nobody forgets it is there.
* **Q4 - the 4.5 GB of media.** Suggested: leave `media_store` where it is, accept that old `mxc://`
  links stop loading, and queue the feature that would read a Synapse media store through - Lattice
  has no media importer because the ids inside those URLs would have to be re-issued.
* **Q5 - which Lattice tag goes in.** v0.2.46 is live for `lab.example.org`; the seat fix needs
  **v0.2.47**. Do the switch on a released tag and write the number here when it is picked.

The original wording of the answered ones stays, because the reasoning is what a reader needs if an
answer ever changes:

* **Q1 - `@bot-b`: in or out?** It is an ordinary account (`appservice_id` null), so it imports like
  the rest - but if something drives it with an access token, it only works after the switch with
  `-sessions`, and Lattice has no application-service support, so a bridge-style bot is out of scope.
* **Q2 - `-sessions`, yes or no?** Yes: nobody logs in again anywhere, at the cost that every Synapse
  token becomes a live session on Lattice. No: everyone signs in once with their existing password
  (recommended if you want a known-clean session list - and you can then delete the sessions you do
  not recognise).
* **Q3 - how long does Synapse stay stopped-but-present?** It answers nothing while stopped, and its
  data is not touched. A week is comfortable; keep the container and the volumes until then, and keep
  `media_store` as long as you might want the follow-up in Q4.
* **Q4 - the 4.5 GB of media.** Options, in ascending cost: accept broken old media; copy
  `media_store` aside so nothing is lost while a read-through importer is built (a Lattice feature it
  does not have yet, and the only honest way to keep old `mxc://` URLs working); or leave Synapse
  running as a media-only server, which means it keeps answering federation too, so **no**.
* **Q5 - which Lattice release goes in.** v0.2.46 is live for lab.example.org; the seat fix
  (docs/FINDINGS.md, "kicking a seat another service signed") needs v0.2.47. Do the switch on a
  released tag and name it in the notes.
* **Q6 - `set-admin` after the switch**, for whichever account should hold administration:
  `podman exec lattice-homeserver lattice set-admin operator`, then that account logs in again (the flag
  lives in the access token).

## 7. Aftercare (the part people forget, and that decides whether this was quiet)

* `-verify` once a week until every imported account has signed in at least once - each first login
  rewrites its own hash - and then delete `LATTICE_SYNAPSE_PEPPER` from the environment file.
* `podman logs --since 1h lattice-homeserver | grep -iE "federation|refus|removed"` once a day for the
  first week: peers are where a takeover shows up first. `GET /_lattice/federation/queue` (admin) says
  whether anything is stuck behind a peer.
* `GET /_lattice/legacy` (admin) says whether any client is still living on the legacy call dialect;
  `docs/LEGACY.md` says what each row means and how it goes away.
* Retire the JWT service for real once no call needs it: remove `jwt.example.org` from Caddy,
  remove `synapse-livekit` from `~/iac/docker-compose.yaml`. One SFU, one issuer - Lattice only removes
  a participant whose token it signed, so a second issuer in the same SFU room is enforcement nobody
  is doing (docs/FINDINGS.md, 2026-12-06).
* When you are done with Synapse: keep a cold copy of `homeserver.db` and `media_store` for as long as
  the accounts matter, then remove the compose services. Do not remove them in the same session as the
  switch.

## 8. Known gaps that will be visible, stated before the switch rather than after

| what | why | what to say |
| --- | --- | --- |
| scrollback is empty in some rooms | timeline is not imported; backfill asks peers, and a peer that is gone has nothing | "history comes back from servers that still hold it" |
| old images and files stop loading | 4.5 GB media store stays behind | Q4 |
| a client asks to confirm a session, or wants the recovery key | cross-signing private keys are not on a server, and E2EE re-establishes per device | "that is the encryption, not the migration" |
| `/versions` stops at v1.11 while Synapse answered v1.17 | Lattice implements less | only matters to a client that needs a newer feature; each missing one is a TODO item |
| no bridges | no application-service support in Lattice | nothing to lose here: `homeserver.yaml` declares none |
| ignored users still show up in search and `/messages` | `m.ignored_user_list` is honoured in `/sync` only | queue item in docs/TODO.md |

## 9. Phase A as it actually ran (2026-12-06)

Prepared on the host, **without touching the live domain**: Synapse still answers
`matrix.example.org`, and nothing points at the new instance yet.

| | value |
| --- | --- |
| instance | `lattice-homeserver.service`, container `lattice-homeserver`, `Lattice/0.2.46`, `Network=podman` with `PublishPort=127.0.0.1:8010:8008`, data in `~/iac/lattice-homeserver` (owned by the operator, `lattice.db` 0600) |
| inventory | `~/iac/docker-compose.yaml` marks `STAYS` / `RETIRED BY THE SWITCH` per service and carries the compose form of `lattice-homeserver` commented out; `.gitignore` got `lattice-homeserver/**` so the database and media store can never be committed; the volume `lattice-homeserver-data` is **removed**, its content copied to `~/iac/lattice-homeserver` and tarred to `~/switch/lattice-homeserver-data-20261206-1605.tar.gz` |
| identity | signs federation as `matrix.example.org` with its **own** key `ed25519:3F8d50EQ`; Synapse still answers the name with `a_tPNY`, and that is fine until the flip - a peer only ever believes the key the name publishes |
| well-known it serves | `{"m.homeserver":{"base_url":"https://matrix.example.org"}}` plus `rtc_foci` under both spellings, on loopback |
| source copy | 271 MB, schema 95, taken with the online backup over `mode=ro`, then `PRAGMA journal_mode=delete` |
| imported | 5 accounts (`operator` admin, `family-a`, `max`, `family-b`, `bot-a`), bcrypt cost 12 hashes kept, 53 devices, 19 device-key objects, 1055 one-time keys, 19 fallback keys, 30 cross-signing rows, 3111 key-backup sessions, 70 account-data rows, 124 room-state events, 51 receipts, 7 pushers/rules sets, 7 filters |
| SSSS | master, self-signing, user-signing and `m.megolm_backup.v1` secret names carried for the four accounts that hold them |
| `-verify` | **70 questions, 0 not ok, `ok: true`** |
| stream seed | positions for imported rows start at **1235**, above the source's published device-list position 1234 - a peer caches a lower one as stale and never asks again |
| not carried | access tokens: `-sessions` is deliberately a phase B step, so nobody holds a live credential yet |
| left behind, as reported | device user agents and hidden flags, `deleted_pushers`, `push_rules_stream`, `user_ips` (125 rows), the timeline, the 4.5 GB of media, and every private Olm/cross-signing key (those live in clients and in SSSS ciphertext) |

The run also taught the scripts three things, now in them:

* **the copy has to leave WAL mode.** Synapse's database is WAL, `backup()` copies the header that
  says so, and a WAL database cannot be opened read-only without its `-shm` - which the read-only
  mount forbids. The symptom was `unable to open database file` for a file that `head` could read.
* **SELinux labels are not inherited by new files.** The host is Enforcing; the mount carries `,z` and
  the scripts `chcon -t container_file_t` the fresh copy, or the container cannot read what the host
  just wrote.
* **a leftover `-wal`/`-shm` from a previous copy must go with it**, or SQLite refuses the pair.

What the run printed that the operator should read before the flip: the announce step is still not
built, so **peers and other devices learn the imported keys only when one of those devices uploads a
key** (docs/IMPORT-PLAN numbers it), and the imported hashes stay in Synapse's form until each account
signs in once, which is why `LATTICE_SYNAPSE_PEPPER=` - empty, as this source has no `password_config` -
stays in the env file until then.

## 10. The instance is behind the NAT, not on host networking (2026-12-06)

The first preparation run used `Network=host` with `LATTICE_ADDR=127.0.0.1:8010`. The operator's rule
is different and better: **no host networking, Caddy is the way in, firewalld stays untouched** - so
the container now runs on the podman NAT and publishes `127.0.0.1:8010`, which is what a host-network
Caddy proxies to. Measured after the change, in this order:

| what | result |
| --- | --- |
| listener | `127.0.0.1:8010` only, held by `rootlessport` |
| answers through it | `/_matrix/client/versions` (`Lattice/0.2.46`) and the well-known with both `rtc_foci` |
| `https://example.com` from the NAT | 200 - outbound works, and peers authenticate requests by TLS and signatures, so masquerade costs federation nothing |
| the box's own names from the NAT | **refused in 1-2 ms** on `podman` and on `pasta`: `ens18` carries the public address as a **/32**, so the packet leaves and never returns |
| the same names at `ens19`'s `192.0.2.10` | 200, and `/_matrix/federation/v1/version` answered - Caddy selects the site by SNI, so the LAN address with the right name is enough |

Hence three `AddHost=` lines in the unit (`matrix.example.org`, `lab.example.org`,
`sfu.example.org` → `192.0.2.10`), confirmed on the running container through
`.HostConfig.ExtraHosts`. They are what lets the instance reach the proxy for federation with a peer
on this machine, for its own well-known and key checks at startup, and for the LiveKit API. **If ens19
changes, they change** - `net-check.sh` says so in one run.

After the move: `-verify` again on the imported volume - **70 questions, 0 not ok, verdict `true`** -
so the data is intact and the network change cost nothing but three lines.

## 13. Federation broke an hour after the flip: the well-known must name its port (2026-12-06)

Messages between matrix.example.org and lab.example.org arrived sporadically, and the operator's
question — hairpinning? — was wrong. The instance published `{"m.server":"matrix.example.org"}`, so peers
dialled `matrix.example.org:8448`, were refused, and (the key endpoint being behind that same wrong port)
answered every request with `matrix.example.org signed with ed25519:3F8d50EQ, which it does not publish`.
Details and the two port rules in [FINDINGS.md](FINDINGS.md).

The setting, in the quadlet unit:

```
Environment=LATTICE_FEDERATION_ADVERTISE=matrix.example.org:443
```

Then restart **both** instances: a peer caches a resolution for an hour, so a restart is what makes the
repair visible rather than something that "will fix itself eventually". Checks afterwards:

```bash
curl -s https://matrix.example.org/.well-known/matrix/server | grep -o ':443' || echo "NO PORT"
podman logs --since 5m lattice | grep -c "8448\|does not publish"        # must be 0
podman logs --since 5m lattice | grep "matrix.example.org delivered" | tail -2
```

Since v0.2.48 Lattice always publishes a port and reads a port-less delegation as 443, so a
`-federation-advertise`-less deployment no longer has this failure — but naming it stays explicit.

## 11. The data is a directory in the inventory, not a podman volume (2026-12-06)

`lattice-homeserver-data` is gone; the instance reads and writes `~/iac/lattice-homeserver`, the way every
other service in that tree does it. Ordered as it happened, because two of the steps are not obvious:

1. **stop the instance**, then tar the volume from a throwaway container
   (`podman run --rm -v lattice-homeserver-data:/v:ro alpine tar -C /v -czf - .`) - a rootless volume's
   mountpoint is not readable by the host account, so `cp` on the host is not a path;
2. `cp -a` into the new directory **inherits the volume root's ownership and mode** (`10001`, `750`) -
   which left the directory unreadable to the operator and made `git status` complain
   `could not open directory 'lattice-homeserver/': Permission denied`. The owner fixes the mode
   (`--user 10001` container: `chmod 777`), the files are then re-extracted from the tar as the
   operator (non-root extraction ignores stored ownership);
3. the unit runs `User=1000:1000` with `PodmanArgs=--userns=keep-id:uid=1000,gid=1000` - the same pair
   synapse and caddy carry - so the uid means the same person inside and outside the container. The
   image's own user `10001` is unassigned on this host, which is why the first attempt produced files
   nobody could read;
4. `.gitignore` gains `lattice-homeserver/**`. The directory holds password hashes, key material and
   tokens: it is data, never inventory. Tracked inventory stays the container unit and the 0600 env file.

Read back afterwards: container `active`, process owner `operator`, `/data` writable by that uid,
`/_matrix/client/versions` answering through `127.0.0.1:8010`, no permission errors in the log, and
`-verify` again **70 questions, 0 not ok, verdict `true`**. `podman-compose config` still reads the
inventory file and nothing was restarted to find this out.


**From 0.2.48 the directory holds two things, not one.** Content bytes are files under
`/data/media` (`-media-path` defaults there) rather than rows inside `lattice.db`, so a backup that
copies only the database now loses pictures it used to keep. Nothing needs configuring - `/data` is
already the mount - but the backup *check* changes: after a restore, `GET /_lattice/media` must show
`storage.file` at the number you had, and `missing_now` must be 0. What that looks like once it has run
was measured here on 2026-12-07, twice: before the content import `/data/media` held 8 files and 924 kB
and the database vacuumed from 11.0 MB to 10.1 MB; after `-media recent -history-since 90d` the same
directory holds **619 files and 250.6 MB**, `freelist_count` is 0, and sample downloads are byte-equal
against the `sha256` the row carries. `lattice media-unspool -report` answers "0 piece(s)" on both
instances, which is the sentence that means nothing is left inside the database.

The read-only mount of the old server's `media_store` is **commented out again** in the unit after that
run: a container should not carry a mount pointing at a store that will be deleted with Synapse, and the
line above it says what to uncomment if another `-media` run is ever wanted. An import is told the same place by
the same default, so `-media-path` is passed on neither side; if a future unit moves the directory out
of `/data`, the flag has to name it in the unit **and** in the import command, or the media ids arrive
pointing at a directory nobody reads.

## 12. Phase B ran: matrix.example.org answers from Lattice (2026-12-06, from 15:24 UTC)

The operator gave the word from a terminal on the box, so nothing depended on Matrix for the rollback
path. What happened, in order:

| step | what it did | what was read back |
| --- | --- | --- |
| freeze | `podman stop synapse-livekit synapse` | `synapse` Exited(0), `synapse-livekit` Exited(137) |
| snapshot | database + WAL off the stopped server into `~/switch/homeserver.copy.db`, checkpointed to one file | 272 MB, opened `mode=ro` afterwards |
| delta | `import-synapse -password verbatim -sessions -force -yes` for @operator @family-a @family-c @family-b @bot-a | per account: identity, password, devices, keys, account data and secrets, push, rooms and state, filters, **live tokens** |
| check before the flip | carried token against `127.0.0.1:8010` | `whoami` right user; `/sync` joined = Synapse's own count (13 / 5 / 2 / 3 / 5) |
| flip | `flip-caddy.sh --yes`: port to 8010, the two static `handle /.well-known/matrix/*` blocks out, both paths proxied, Caddy restarted | see below |

**Read back over the public name** — `/_matrix/client/versions` → `Lattice/0.2.46`;
`/.well-known/matrix/client` → `m.homeserver` + `org.matrix.msc4143.rtc_foci` under both `m.livekit` and
`livekit`, and **no `livekit_service_url`**; `/.well-known/matrix/server` → `{"m.server":"matrix.example.org"}`;
`/_matrix/key/v2/server` → `matrix.example.org` with `ed25519:3F8d50EQ`. All five accounts authenticate
with the token their client already had and see the same number of rooms as before.

**Federation, both directions, measured after the flip**

| direction | how it was proved |
| --- | --- |
| out | `@operator` sent a message and a redaction into `!<room-id>:peer.example.org` — both returned event ids and the log shows **no** retry, backoff or refusal for that peer |
| in | a throwaway `@switchprobe1206:lab.example.org` created a room and invited `@operator:matrix.example.org`; the instance logged `federation: lab.example.org delivered 1 event(s) in 1 room(s)` and the invite appeared in `@operator`'s `/sync` on the new server. The probe account was removed afterwards (`lattice remove-user`); the invite it left can be declined |

**What the flip cost, and what it did not carry**

* Downtime was the window between `podman stop synapse` and Caddy pointing at 8010 — longer than planned
  because of the two Caddy surprises below, both fixed inside the window.
* Old media is not carried (4.5 GB): images and files from before the switch do not open.
* No scrollback before a member's own join in rooms whose history was never on this server; backfill asks
  peers for the past, so foreign rooms improve as peers answer.
* `@bot-b` is absent (operator's choice) and comes back on a rollback.
* One imported pusher was dropped by its own gateway: `push: forgot 1 pusher(s): the push gateway refused
  the pushkey with a 400: tweaks is of invalid type`.

**Three things that went wrong and are now pinned in the scripts** (docs/FINDINGS.md has the rules)

1. My own substitution used the literal line as a sed pattern, where `*` is a quantifier: it matched
   nothing, exited 0, and the flip "succeeded" while Caddy still dialled `127.0.0.1:8008` (502 for every
   client). `flip-caddy.sh` now escapes the star **and asserts afterwards that the wanted line is in the
   file** — a flip that changed nothing must not look like a flip that worked.
2. `caddy reload` on this box answers the admin API and does **not** apply the file: the running config
   kept the old upstream until `podman restart`. So the reload is attempted and the restart is trusted,
   with `-t 3` because this container ignores SIGTERM for its full ten-second grace period.
3. `reverse_proxy /_matrix/* /.well-known/matrix/* upstream` is read as one matcher plus **two upstreams**
   (`dial .well-known: unknown network .well-known`), and with the static `handle` blocks gone the site's
   own `file_server` answered the well-known with 404. Correct shape: one rule per path, both to 8010.

**The first thing the switch revealed** was not federation or keys, it was the position clients carry.
Element Web on matrix.example.org showed `M_UNKNOWN_POS` for `s83141_1201662_…` and never recovered, and
@bot-a's pi-courier stopped responding: an imported account keeps the position the old server gave it,
and matrix-js-sdk has no handling of that error on v2 `/sync` (docs/LEGACY.md row L8 holds the
measurement). Fixed in v0.2.47 and read back on that release: the same request answers **200 with 13
joined rooms and 1 invite**, the `next_batch` it mints is honoured, and the instance log shows the live
clients being carried over on their own:

```
lattice: a batch token from another server arrived (s83143_1201664_…): answering as a first sync
         instead of M_UNKNOWN_POS, because matrix-js-sdk keeps sending it - counted as ledger row L8
```

A `/messages` page for an imported room is empty until something new is said in it: the import carries
state, not the timeline, so there is nothing local to page through (the empty page is the known limit,
not the fallback misbehaving - `TestAMessagesWindowFromACarriedTokenStartsAtTheNewest` pins the
fallback in a room that does hold events).

**Rollback state**: `~/switch/` holds `Caddyfile.bak.20261206T152502Z` (the whole original file: 8008
**and** the two handle blocks) plus the later partial ones, `homeserver.copy.db`, the phase reports and
`lattice-homeserver-data-20261206-1605.tar.gz`. `rollback.sh` now picks the newest backup that still
contains both halves, so it cannot restore Synapse without a well-known. The rule stands: rollback after
Lattice has written is a repair, and the operator accepts the holes that leaves.

### 11.5 The old instance folded into the inventory (2026-12-07)

`lab.example.org` ran from `~/.config/containers/systemd/lattice.container` (29 nov) with its data in
a podman volume named `lattice-data`, while everything else on the box - including the instance that now
carries the household - is described in `~/iac/docker-compose.yaml`. One machine, two ways to describe it,
one of them easy to forget. It now reads the same way as the rest:

| | before | after |
|---|---|---|
| description | quadlet unit, mode 600, outside the inventory | `lattice:` service in `~/iac/docker-compose.yaml` |
| data | podman volume `lattice-data` | `~/iac/lattice:/data:z`, a directory like `./synapse` and `./lattice-homeserver` |
| identity | image uid 10001, unassigned here | `user: "1000:1000"` + `userns_mode: "keep-id:uid=1000,gid=1000"`, the pair synapse and lattice-homeserver carry |
| boot | systemd generated the unit | `podman-restart.service` enabled (`Linger=yes`) |
| leftovers | `lattice.container`, two `.bak` unit files, the volume | moved to `~/switch/backups/`, volume removed after the copy was read back |

The order that made it safe: tar the volume, **stop the server**, copy, compare the row counts and
`integrity_check`, only then describe the service and take the container over, and delete the volume last
(`podman volume rm lattice-data`, after the domain answered again). Verification after the takeover:
`Lattice/0.2.54` over https on both domains, zero error lines in the first minute, 50 of 50 content files
present under their rows, and a download per instance byte-equal against the `sha256` its row carries.

`lattice-homeserver` deliberately keeps its quadlet unit for now. It is the live homeserver, and the
compose block for it is already written and commented with the five steps to move it - which is a step for
a moment when a restart is cheap, not for the tail of a cleanup day.

### 11.7 The project's own instance retired (2026-12-07)

Four hours after the previous section, the operator said the word: `matrix.example.org` is to be the only
homeserver this box answers, and `lab.example.org` held test data only. So the fold became a retirement.

| what | how it went |
|---|---|
| data | `tar czf ~/switch/lattice-decommission-<ts>.tar.gz` (53 files in, 53 counted back), then `rm -rf ~/iac/lattice` |
| container | `systemctl --user stop lattice.service`, `podman rm -f lattice` |
| Caddy | the 8-line `lab.example.org { … }` site counted out by brace depth, kept in `~/switch/backups/lab.example.org.caddy-block.txt`, `caddy validate` before `podman restart -t 3 caddy` |
| inventory | the `lattice:` service block replaced by a note saying what happened and that a return is a new service, not a rollback |
| secrets | `~/.config/lattice.env` removed - checked first that the LiveKit key id it carried (`APIredacted00001`) is the one `livekit.yaml` trusts and that `~/.config/lattice-homeserver.env` holds it too |

Read back after the removal: `Lattice/0.2.54` on `/_matrix/client/versions` and a working
`/_matrix/federation/v1/version` for `matrix.example.org`, its well-known still naming both transport
spellings, the RTC token route answering 401 to an unauthenticated caller, zero error lines around the Caddy
restart, and `https://lab.example.org/` answering nothing at all (`000` - Caddy has no site for that
name now). Two things were left on purpose: the DNS record for the old name, which lives with another
provider, and the `AddHost=lab.example.org` line in the live unit - harmless in `/etc/hosts`, and it goes
when the unit is next edited rather than costing the household's server a restart of its own.

What this costs, said plainly: rooms and accounts that lived only there are gone, peers keep their own copies
of the shared rooms, and a `@…:lab.example.org` identity can no longer sign in or be spoken to. What it
does not cost: two-Lattice federation as coverage, because `tests/federation` runs two homeservers in one
process and the Complement federation suite builds its own containers in CI.

---

## 14. Where the definition lives now (2026-12-07)

The table in §1 is a measurement of the moment the plan was written, and two of its rows are now
history: the `lattice.container` quadlet unit named there belonged to the project's own instance,
which was decommissioned, and the instance that answers `matrix.example.org` — this runbook's own
result — has moved out of `~/.config/containers/systemd/` as well.

**One owner, named in the machine's inventory.** The homeserver is a service in
`~/iac/docker-compose.yaml` like every other container on that box, and `podman-compose` is how it is
started, restarted and read:

```
podman-compose up -d <instance>          # after a `podman pull` of :latest
podman-compose restart <instance>        # 11 s measured, no manual rm
```

The quadlet unit is not deleted; its last state is under `~/switch/backups/` beside the earlier
versions of the compose file. The reasons, all measured on the day of the move:

* **a container name cannot have two owners** — with a unit and a compose block both naming it, the
  next `podman-compose up` recreates (in effect deletes) the container systemd was supervising;
* **`restart: unless-stopped` only means something with `podman-restart.service` enabled**, and that
  unit is enabled (`Linger=yes`), which is what carries the homeserver across a reboot now that
  systemd's `Restart=always` is gone with the unit;
* **the block was written from `podman inspect`, not from memory** — the published loopback port, both
  binds, the uid pair, the three `extra_hosts` lines and every `LATTICE_*` name the running process
  carried, including `LATTICE_FEDERATION_ADVERTISE=…:443` (§4's port lesson) rather than the
  port-less spelling an older draft of the block still had.

`deploy/switchover/<instance>.container` stays in this repository as the artifact phase A was built
from, marked as such; it is not what runs. `net-check.sh` with real names after the move: the domain
200, the SFU 200, the decommissioned test name no answer (its Caddy site is gone, so the
`extra_hosts` line is inert and can leave with its DNS record — it no longer waits for a restart that
costs the household something, because the move already was that restart).

What is deliberately **not** cleaned up in the inventory, with sizes in TODO OPS-4: the old server's
config directory and its signing keys, its media store, and the two Caddy sites that pointed at the
retired JWT service and TURN daemon. Deleting data is a decision, not a housekeeping step.
