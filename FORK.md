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
| Metrics page, see below | New package `internal/homelab/metrics`. Connecting lines: 4 in `internal/home/dns.go`, 4 in `internal/home/home.go`. | None unless `DNSHOME_METRICS_ADDR` is set. |

### Metrics page

Package `internal/homelab/metrics` counts the processed DNS requests and shows
the numbers in the Prometheus text format.

It is off by default. To turn it on, set an address to listen on:

```sh
DNSHOME_METRICS_ADDR=0.0.0.0:9617
```

The page is then at `http://HOST:9617/metrics`. It has a listener of its own, so
it does not use the port or the sign-in of the admin page.

The page has no authentication. For that reason it shows numbers only: no client
address, no domain name, and only the scheme and the host of an upstream, never
the path of its URL. Limit the access to the port with the network settings of
the host.

| Metric | Type | Meaning |
|--------|------|---------|
| `dnshome_build_info` | gauge | Version, channel and Go version, as labels |
| `dnshome_start_time_seconds` | gauge | Time at which the counters started |
| `dnshome_dns_queries_total{result}` | counter | Requests by result: `allowed`, `blocked`, `blocked_safebrowsing`, `rewritten_safesearch`, `blocked_parental` |
| `dnshome_dns_cache_hits_total` | counter | Answers from the cache of the server |
| `dnshome_dns_processing_seconds` | histogram | Time to process a request |
| `dnshome_upstream_queries_total{upstream}` | counter | Lookups sent to an upstream |
| `dnshome_upstream_errors_total{upstream}` | counter | Lookups at an upstream that failed |
| `dnshome_upstream_query_seconds{upstream}` | summary | Time of the successful lookups at an upstream |

The counters start at zero when the process starts. They count the entries that
the statistics module receives, so a request for an ignored domain or from an
ignored client is not counted. The setting that turns the statistics off does
not turn the counters off.

If the listener cannot start, for example because the port is in use, the error
is logged and the DNS server continues without the page.

## Planned changes

Gaps confirmed in the source at `v1.0.3`:

1. Built-in sync of settings between instances (one main instance, followers).
2. Pause of protection with a timer for one client (upstream has it only for
   all clients).
3. Settings loaded from a file in git, read-only at run time.
