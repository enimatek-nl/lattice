# Switching `matrix.enimatek.nl` over: the files

The plan and the reasoning are in [../../docs/SWITCHOVER.md](../../docs/SWITCHOVER.md). This
directory holds the same steps as reviewable artifacts, so that the thing you run on the host is
the thing that was read here.

| file | what it is |
| --- | --- |
| `accounts.txt` | the accounts that move. `@tokbot` is out by operator decision (2026-12-06) |
| `lattice-enimatek.container` | the quadlet unit for the second instance: host network, `:8010`, its own volume, `/import` read-only. No secrets in it |
| `lattice-enimatek.env.example` | the shape of `~/.config/lattice-enimatek.env` (mode 600): JWT secret, registration secret, LiveKit key and secret, and the empty pepper this source needs |
| *(no well-known file)* | Lattice answers `/.well-known/matrix/client` and `/.well-known/matrix/server` itself - measured on `lattice.cybertim.net`: `m.homeserver` from `-base-url`, `org.matrix.msc4143.rtc_foci` naming the SFU under both spellings, `m.server` as `<server_name>:443`, with the CORS header a browser needs. So `phase-b.sh --flip` **removes** Caddy's static `handle` blocks for those two paths instead of replacing the JSON: a file left in place answers for a homeserver that is no longer there, and that is how a stale `livekit_service_url` keeps clients knocking on a retired JWT service |
| `phase-a.sh` | copy the source read-only, dry-run, `-write` on the second run, `-verify`. Cannot affect the live server |
| `phase-b.sh` | freeze Synapse, fresh copy, delta import with `-sessions -force`, restart, then call `flip-caddy.sh` (timestamped backups into `~/switch`) |
| `flip-caddy.sh` | the flip alone, rerunnable: port `8008` → `8010`, the static well-known out, **one proxy rule per path** (`/_matrix/*` and `/.well-known/matrix/*`), restart Caddy, read the public name back. Without `--yes` it only shows what it would do |
| `rollback.sh` | the name back to Synapse: restore the two Caddy files from those backups, reload, start Synapse |

Order on the host, as the user that owns the podman units:

```bash
./phase-a.sh                      # read the report
./phase-a.sh --write              # writes into the shadow database, then verifies
./phase-b.sh --yes-i-am-ready     # freezes and imports; Caddy untouched, so still reversible by doing nothing
./phase-b.sh --yes-i-am-ready --flip
./rollback.sh                     # if anything is wrong
```

What these scripts will not do: delete anything, or touch `livekit`, `livekit-redis`,
`livekit-eturnal` or Synapse's volumes. (They also used to leave a second instance alone - the one
serving `lattice.cybertim.net`, decommissioned 2026-12-07, which makes this file's `AddHost` lines
history rather than a live dependency.)
