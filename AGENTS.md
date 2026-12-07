# Instructions for this workspace

This directory is a jailed workspace: an assistant works in it on behalf of
people in a chat room, from a process that is confined to it.

Write the instructions for that room here. Anything in a parent directory
would apply to every project on this machine, and this file applies here only.

Lattice runs in podman on enimatek@vaulteq.com (see `/home/enimatek/projects/lattice` on that server for details).

Two instances run there from one image. **`matrix.enimatek.nl` is the live one** - it took over from
Synapse on 2026-12-06 and carries the household's accounts, rooms, content and history; read
`docs/SWITCHOVER.md` before touching it, and never flip anything there without an explicit go-ahead.
`lattice.cybertim.net` is the project's own instance and a federation peer for tests.

The deployment inventory is `~/iac/docker-compose.yaml` on that box, not this repository: it holds
caddy, livekit, livekit-redis, both Lattice instances and - stopped, present for the rollback window -
synapse, synapse-livekit and livekit-eturnal. Data lives in plain directories next to it
(`~/iac/lattice`, `~/iac/lattice-enimatek`), secrets in `~/.config/lattice.env` and
`~/.config/lattice-enimatek.env` (mode 600), never in git. Caddy is the only way in:
`lattice.cybertim.net` to `127.0.0.1:8009` (host network) and `matrix.enimatek.nl` to
`127.0.0.1:8010` (podman NAT). `lattice-enimatek` still has a quadlet unit; `lattice`'s is gone and
its service is in the compose file, which is the shape everything is converging on.
You are allowed to push any change and wait for the `.github/workflows/image.yml` to finish and reload lattice on lattice.cybertim.net which is same as vaulteq.com server but passed through caddy reverse proxy.

Start every session by reading three files: `README.md` (what exists today, measured),
`docs/PLAN.md` (the direction per domain, and what is deliberately not carried) and
`docs/TODO.md` (the open items, one line each, with what will prove each one). The numbers
at the top of `docs/TODO.md` say what is on main and what is live.

`docs/FINDINGS.md` is the append-only evidence log — the verified gotchas and the rules they
left behind. `docs/LEGACY.md` is the ledger of every non-specification dialect this server
reads, each with its exit. `docs/COMPLEMENT.md` explains why the upstream suite is not in
CI and how to run it by hand. `docs/ARCHIVE-2026-12.md` is the frozen working history —
day-by-day handovers and release notes up to v0.2.43 — read it for the story, never as a
task list.
