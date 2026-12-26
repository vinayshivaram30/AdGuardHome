# About this fork

This repository is a fork of [AdGuard Home](https://github.com/AdguardTeam/AdGuardHome).
The licence is GPL-3.0, the same as upstream. See `LICENSE.txt`.

This fork is not affiliated with AdGuard and is not endorsed by AdGuard.
The code on the `home` branch is modified. This file is the notice of
modification that the licence requires. All changes are listed below.

## Branches

| Branch   | Content                                                    |
|----------|------------------------------------------------------------|
| `master` | Mirror of upstream `master`. No commits of our own.        |
| `home`   | An upstream release tag plus our changes. Base: `v1.0.3`.  |

## Rules

1. `home` is based on upstream release tags only, never on the upstream
   development tip.
2. Our code goes into our own files and packages where possible. Edits to
   upstream files stay as small as possible. Upstream is rewriting its internals
   (`internal/next`), so large edits to upstream files will conflict.
3. Each change is made on a branch and merged by pull request. Tests must pass.
   A change runs on the trial instance before it runs on a DNS server that the
   house depends on.
4. For each upstream release: merge the tag into `home`, run the tests, deploy
   to the trial instance, then to the DNS servers one at a time.
5. Upstream security fixes are merged within 7 days.

## Changes compared with upstream

| Change | Files | Effect on the program |
|--------|-------|-----------------------|
| Our own image build and its end-to-end test | `docker/homelab.Dockerfile`, `docker/homelab.Dockerfile.dockerignore`, `scripts/homelab/build-image.sh`, `scripts/homelab/e2e.sh` | None. Build and test only. The image runs with `--no-check-update`, because the built-in updater installs upstream's binary. |

## Planned changes

Gaps confirmed in the source at `v1.0.3`:

1. Built-in sync of settings between instances (one main instance, followers).
2. A `/metrics` endpoint for monitoring.
3. Pause of protection with a timer for one client (upstream has it only for
   all clients).
4. Settings loaded from a file in git, read-only at run time.
