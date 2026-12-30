# About this fork

Name of this fork: **Squelch**. In a radio, the squelch circuit mutes the noise
and lets the signal through. The image is `homelab/squelch`. The program inside
still has the upstream name and the upstream module path, so that a new
upstream release merges without conflicts. The names of our settings
(`DNSHOME_...`) and of our metrics (`dnshome_...`) do not change.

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
| Synchronization of settings between servers, see below | New package `internal/homelab/confsync`. Connecting lines: 6 in `internal/home/home.go`. | None unless `DNSHOME_SYNC_ROLE` is set. |
| Pause of the blocking for one client, see below | New packages `internal/homelab/clientpause` and `internal/homelab/localapi`. Connecting lines: 5 in `internal/home/home.go`. | None unless `DNSHOME_CONTROL_ADDR` is set. |
| Test for an upstream server that stops to answer, see below | `scripts/homelab/e2e-stall.sh` | None. Test only. |
| Metrics page, see below | New package `internal/homelab/metrics`. Connecting lines: 4 in `internal/home/dns.go`, 4 in `internal/home/home.go`. | None unless `DNSHOME_METRICS_ADDR` is set. |
| Instructions for agents and the vision of the fork | `AGENTS.md`, `CLAUDE.md`, `VISION.md` | None. Text only. |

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

### Synchronization of settings

Package `internal/homelab/confsync` keeps the settings of several servers the
same. One server is the main server: the settings are changed there. Each other
server is a follower: it fetches the settings from the main server at a fixed
interval and applies the differences to itself.

Both sides use the HTTP API of the server, the one that the admin page uses,
but they call it inside the process. So a setting from the main server goes
through the same checks as a setting that a user changes in the admin page, and
no admin password leaves a machine.

It is off by default. Settings, as environment variables:

| Variable | Main server | Follower |
|----------|-------------|----------|
| `DNSHOME_SYNC_ROLE` | `main` | `follower` |
| `DNSHOME_SYNC_TOKEN_FILE` | Path of a file with the shared token, at least 32 characters | The same token |
| `DNSHOME_SYNC_ADDR` | Address to listen on, for example `0.0.0.0:9618` | Not used |
| `DNSHOME_SYNC_MAIN_URL` | Not used | For example `http://beacon:9618` |
| `DNSHOME_SYNC_INTERVAL` | Not used | `5s` to `1h`, default `15s` |

Make a token with `openssl rand -hex 32`. Give the file the mode 600.

What is synchronized:

- custom filtering rules;
- blocklists and allowlists (address, name, on/off), the main switch of the
  filtering, and the update interval of the lists;
- blocked services and their schedule;
- safe search;
- browsing security and parental control;
- DNS rewrites and their main switch;
- access lists (allowed clients, disallowed clients, blocked hosts);
- persistent clients, which hold the settings of single devices;
- DNS settings: upstream, bootstrap and fallback servers, upstream mode, rate
  limit, cache, blocking mode, DNSSEC, EDNS client subnet, the switch for
  IPv6, and the servers for private reverse DNS;
- protection: on, off, and pause with a timer;
- settings of the query log and of the statistics: on/off, retention time,
  ignored names, and anonymized client addresses.

Notes on the DNS settings and the protection:

- The path of a file with upstream servers (`upstream_dns_file`) is not
  synchronized. A follower removes it from each bundle before it applies the
  DNS settings, so a main server cannot make a follower read a file.
- A follower restarts its DNS service for a moment when a DNS setting changes
  that needs a restart. This is the same as a change on the dashboard.
- A pause of the protection reaches a follower in at most one interval. It
  ends at the same clock time on all servers, and each server sets the
  protection to on by itself at the end. Keep the clocks of the servers
  correct.
- The addresses of the blocking mode "custom IP" and the custom address for
  EDNS client subnet are only synchronized while their mode is on. The server
  keeps the old values when the mode is off. They have no effect then, and
  they can be different on each server.

Notes on the lists:

- A follower downloads each filter list itself. If it cannot download a list,
  it reports an error for the section and tries again in the next round. The
  other lists are not affected.
- A filter list whose address is a path of a file is not synchronized, because
  the file only exists on one machine. It is left as it is on each server.
- A client that has changed is removed and added again on the follower, and all
  removals come before all additions. So two clients can exchange an address.

Never synchronized: listen addresses and ports, users and passwords, TLS
settings and certificates, DHCP, the file with upstream servers, the data of
the query log and of the statistics, language and theme.

Rules of behaviour:

- A follower's settings in the synchronized sections cannot be changed by hand.
  A change is put back at the next round.
- When the main server is off, a follower keeps its settings and continues to
  answer DNS.
- A follower only applies a bundle from a main server with the same major and
  minor version and the same bundle format. During an update of the servers one
  at a time, a follower waits. The bundle format is now version 3.
- The roles never change by themselves. To replace a main server, change the
  role of one follower and the URL of the others.
- A follower waits until its first-run setup is done. The synchronization never
  does the setup and never creates a user.

Security: the bundle holds the rules and the client addresses of the access
lists, so the main server only sends it to a request with the token. The port
gives read access only. Version 1 uses plain HTTP, so publish the port only on
a network that encrypts the traffic between the machines, for example a
WireGuard or Tailscale network.

Metrics, on the metrics page: `dnshome_sync_role`, and on a follower
`dnshome_sync_in_sync`, `dnshome_sync_last_success_timestamp_seconds`,
`dnshome_sync_rounds_total{result}`, `dnshome_sync_section_errors_total{section}`,
and on the main server `dnshome_sync_bundle_requests_total{result}`.

Test: `scripts/homelab/e2e-sync.sh IMAGE`.

### Pause of the blocking for one client

Upstream can pause the protection with a timer for all clients only. This fork
can pause it for one persistent client, for example: no blocking for the TV for
10 minutes.

The fork does not change the code that filters. At the start of a pause it
keeps a copy of the settings of the client and sets the switches of the client
to off, through the HTTP API of the server, inside the process. At the end it
puts the copy back. The synchronization carries both changes to the followers.

Off by default. Settings, on the main server only:

| Variable | Value |
|---|---|
| `DNSHOME_CONTROL_ADDR` | Address to listen on, for example `0.0.0.0:9619` |
| `DNSHOME_CONTROL_TOKEN_FILE` | Path of a file with a token of 32 or more characters. Not the token of the synchronization. |
| `DNSHOME_CONTROL_STATE_FILE` | Absolute path of the file that keeps the running pauses, in a folder that stays after a restart |

Calls, each with the header `Authorization: Bearer <token>`:

| Call | Meaning |
|---|---|
| `POST /control/v1/clients/{name}/pause` with `{"minutes": 10}` | Start a pause, or set a new end for a running pause. 1 to 240 minutes. |
| `DELETE /control/v1/clients/{name}/pause` | End the pause now |
| `GET /control/v1/pauses` | List of the running pauses with their ends |

`{name}` is the name of a persistent client that exists. The calls do not make
clients.

Rules of behaviour:

- During a pause the client has no blocklists, no custom rules, no blocked
  services, no safe search, no browsing security and no parental control. The
  server also does not use the DNS rewrites for the client.
- The pause is written to the state file before the client is changed. After a
  restart, a pause that is over is ended at once, and a pause that still runs
  continues. A client does not stay without blocking because of a restart.
- If the settings cannot be put back, the server tries again every 15 seconds
  and counts the error.
- A change of the settings of the client on the dashboard during a pause is
  lost at the end of the pause: the settings from before the pause come back.
- If the client gets a new name during a pause, the settings go back to the
  client with the same identifiers. If the client is removed, the pause is
  dropped.
- The server must see the device as itself. A device that asks through another
  resolver, for example the relay of a router, cannot be paused alone.
- A follower refuses to start the control port.

Security: a call with the token can switch the blocking of a client off for up
to 4 hours. It cannot read or change other settings. The port uses plain HTTP,
so publish it only on a network that encrypts the traffic between the
machines.

Metrics: `dnshome_clientpause_active`, `dnshome_clientpause_started_total`,
`dnshome_clientpause_ended_total`, `dnshome_clientpause_restore_errors_total`.

Test: `scripts/homelab/e2e-pause.sh IMAGE`.

### Test for an upstream server that stops to answer

No change to the program.  `scripts/homelab/e2e-stall.sh IMAGE` starts one
server with two helper DNS servers as its upstreams and freezes one helper,
so that nothing comes back from it and no error comes back either.

What the test shows:

- Upstream mode `load_balance` (the default): the requests that the server
  gives to the silent upstream wait for the upstream timeout, two times
  (10 s each), before the other upstream answers them.  Seen in the house on
  26 Dec 2026: bursts of answers that took up to 20 s.
- Upstream mode `parallel`: no request waits, whichever upstream is silent.
- Both upstreams silent: no answer in either mode.

For this reason the house servers use the mode `parallel` with two
providers.

Note on the API: `POST /control/dns_config` with `upstream_mode` alone saves
the mode and shows it, but the running DNS service keeps the old mode until
its next restart.  A request that also has `upstream_dns` (as the dashboard
and our synchronization send it) restarts the service, and the mode is used
at once.  Upstream code, not changed by us.

## Planned changes

Gaps confirmed in the source at `v1.0.3`:

1. Settings loaded from a file in git, read-only at run time.
