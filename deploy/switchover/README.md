# Switching `matrix.enimatek.nl` over: the files

The plan and the reasoning are in [../../docs/SWITCHOVER.md](../../docs/SWITCHOVER.md). This
directory holds the same steps as reviewable artifacts, so that the thing you run on the host is
the thing that was read here.

| file | what it is |
| --- | --- |
| `accounts.txt` | the accounts that move. `@tokbot` is out by operator decision (2026-12-06) |
| `lattice-enimatek.container` | the quadlet unit for the second instance: host network, `:8010`, its own volume, `/import` read-only. No secrets in it |
| `lattice-enimatek.env.example` | the shape of `~/.config/lattice-enimatek.env` (mode 600): JWT secret, registration secret, LiveKit key and secret, and the empty pepper this source needs |
| `well-known-client.json` | the client well-known after the switch: same `m.homeserver`, and `org.matrix.msc4143.rtc_foci` naming the SFU twice (`m.livekit` and `livekit`) with no `livekit_service_url`, because there is no second issuer any more |
| `phase-a.sh` | copy the source read-only, dry-run, `-write` on the second run, `-verify`. Cannot affect the live server |
| `phase-b.sh` | freeze Synapse, fresh copy, delta import with `-sessions -force`, restart; `--flip` also edits and reloads Caddy (with timestamped backups into `~/switch`) |
| `rollback.sh` | the name back to Synapse: restore the two Caddy files from those backups, reload, start Synapse |

Order on the host, as the user that owns the podman units:

```bash
./phase-a.sh                      # read the report
./phase-a.sh --write              # writes into the shadow database, then verifies
./phase-b.sh --yes-i-am-ready     # freezes and imports; Caddy untouched, so still reversible by doing nothing
./phase-b.sh --yes-i-am-ready --flip
./rollback.sh                     # if anything is wrong
```

What these scripts will not do: delete anything, touch `livekit`, `livekit-redis`,
`livekit-eturnal`, Synapse's volumes, or the `lattice` instance that serves
`lattice.cybertim.net`.
