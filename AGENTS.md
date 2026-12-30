# Instructions for agents

## Project

Squelch is a fork of AdGuard Home, a DNS server that blocks unwanted names. It
runs a house: when it stops, the house has no internet. Read these before a
change:

- `FORK.md`: the rules of the fork, each change compared with upstream, and how
  each of our features behaves.
- `VISION.md`: what belongs in this fork and what does not.

## Branches

- `home` is the main branch. It is an upstream release tag plus our changes.
- `master` mirrors upstream `master`. It is the default branch on GitHub, but it
  is not the base for our work.
- Start each work branch from `home`. Open each pull request against `home` of
  `vinayshivaram30/squelch`, never against `AdguardTeam/AdGuardHome`. With the
  GitHub CLI, always pass `--repo vinayshivaram30/squelch --base home`.

## Commands

The Go version is in `go.mod`.

```sh
go build ./...
go test ./internal/homelab/...   # our packages
go test ./internal/...           # all, before a pull request
```

The end-to-end tests need Docker, `curl`, `dig`, `jq` and `openssl`:

```sh
VERSION=v1.0.3-home.N sh ./scripts/homelab/build-image.sh
sh ./scripts/homelab/e2e.sh homelab/squelch:1.0.3-home.N
```

Use the same image name with `e2e-sync.sh`, `e2e-pause.sh` and `e2e-stall.sh`.
If there is no Docker on the machine, say in the pull request that the
end-to-end tests did not run. Do not write that they passed.

## Code map

- `internal/homelab/`: all our Go code. `metrics`, `confsync`, `clientpause`,
  and `localapi`, which calls the HTTP API inside the process.
- `internal/home/home.go` and `internal/home/dns.go`: the few lines that connect
  our packages to upstream.
- `scripts/homelab/` and `docker/homelab.Dockerfile`: our image and its tests.
- All other files belong to upstream.

## Invariants

- Each feature of ours is off unless its `DNSHOME_...` variable is set. With no
  variable set, the program behaves the same as upstream.
- Edits to upstream files stay at a few lines. Put the code in
  `internal/homelab/`.
- `home` takes upstream release tags only, never a beta or upstream `master`.
- Do not rename the module path, the `DNSHOME_...` settings or the `dnshome_...`
  metrics.
- Tokens, passwords, client addresses and names from the query log do not go
  into logs, metrics, tests, commits or pull requests. This repository is public.

## Conventions

- One change for each pull request, with a test. A change of behaviour has an
  end-to-end test.
- Update the table and the section in `FORK.md` in the same pull request.
- Do not edit `CHANGELOG.md`. It belongs to upstream.
- Commit messages: `homelab: ` and what changes, in small letters. Do not add an
  agent as co-author.

## Follow an upstream release

1. Look at the newest release (not a pre-release) of `AdguardTeam/AdGuardHome`.
   If `home` contains its tag, stop: there is nothing to do.
2. Make the branch `upstream/vX.Y.Z` from `home` and merge the tag into it. Use
   a merge, not a rebase.
3. Solve conflicts so that upstream's code stays and our connecting lines are
   put back. If a conflict needs more than that, stop and ask.
4. Run all Go tests. Compare our calls to the HTTP API with the changes in
   `openapi/CHANGELOG.md`.
5. Update the base version in `FORK.md`.
6. Open the pull request. List the security fixes, the conflicts and how they
   were solved, each API change that touches our packages, and the tests that
   did not run.

An agent stops at the pull request. The owner merges, builds the image and
updates the DNS servers.

## Maintaining this file

Keep it short. Add only what almost every session needs. Point to the source in
place of a copy.
