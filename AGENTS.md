# Instructions for this workspace

This directory is a jailed workspace: an assistant works in it on behalf of
people in a chat room, from a process that is confined to it.

Write the instructions for that room here. Anything in a parent directory
would apply to every project on this machine, and this file applies here only.

Lattice runs in podman on enimatek@vaulteq.com (see `/home/enimatek/projects/lattice` on that server for details).
You are allowed to push any change and wait for the `.github/workflows/image.yml` to finish and reload lattice on lattice.cybertim.net which is same as vaulteq.com server but passed through caddy reverse proxy.

Start every session by reading `docs/TODO.md`: its first section is the current handover (what is on
main, what is live, what is next and exactly where). `docs/FINDINGS.md` holds the verified gotchas and
the house rules; `docs/COMPLEMENT.md` explains why the upstream suite is not in CI and how to run it
by hand.
