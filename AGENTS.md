# Instructions for this workspace

This directory is a jailed workspace: an assistant works in it on behalf of
people in a chat room, from a process that is confined to it.

Write the instructions for that room here. Anything in a parent directory
would apply to every project on this machine, and this file applies here only.

Lattice runs in podman on the deployment host (`operator@host.example.org`). This repository is public, so
its documents name things by role and use the reserved `example.org` domains - the map, and what deliberately
stays unredacted, is `docs/REDACTION.md`. The real host, paths, unit names and secrets live outside this repo,
on that machine: `~/iac/` (inventory), `~/.config/*.env` (secrets, mode 600), `~/switch/` (scripts and back-ups,
incl. a full copy of the last state before the redaction).

One homeserver runs there: **`matrix.example.org`**, which took over from Synapse on 2026-12-06 and carries
the household's accounts, rooms, content and history. Read `docs/SWITCHOVER.md` before touching it, and never
flip anything there without an explicit go-ahead. The project's own instance, `lab.example.org`, was
decommissioned on 2026-12-07 - its data was test data, and its last state is archived under `~/switch`.
Tests that need two homeservers do not need a second one on this box: `tests/federation` runs in-process and
the Complement suites stand up their own containers in CI.

The deployment inventory is `~/iac/docker-compose.yaml` on that box, not this repository: it holds caddy,
livekit, livekit-redis and the commented blocks of what the switch retired (synapse, synapse-livekit,
livekit-eturnal, stopped but present for the rollback window). `matrix.example.org` itself is still started by
its quadlet unit `~/.config/containers/systemd/lattice-homeserver.container`; the compose file carries the same
service commented, with the steps to move it. Data lives in `~/iac/lattice-homeserver` (a plain directory, not a
podman volume), secrets in `~/.config/lattice-homeserver.env` (mode 600), never in git. Caddy is the only way in:
`matrix.example.org` to `127.0.0.1:8010`, behind the podman NAT.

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
