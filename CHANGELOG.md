# Changelog

## 1.4.0 - 2026-08-27

- Added TCP keepalive on balancer client/backend sockets and FRP control/work connections.
- Added FRP TCP health checks for local Xray backends.
- Added an exponential backend circuit breaker with immediate connection failover.
- Replaced per-connection success logs with one-minute traffic and failure counters.
- Rate-limited repeated dial and copy errors to protect journald under outages.
- Reduced FRP and systemd recovery delay and raised the service task ceiling.
- Added `kuzrelay refresh [--restart]` to migrate existing managed configs and units.

## 1.3.1 - 2026-08-27

- Replaced Remnawave-triggered balancer restarts with in-process SIGHUP reloads.
- Existing proxied TCP sessions now survive priority and weight updates.
- Manual `balance-weight` updates use the same connection-preserving reload path.

## 1.3.0 - 2026-08-24

- Added latency-first Remnawave auto-selection with parallel ICMP probes.
- Added strict priority routing: the lowest-latency node is filled to its configured online-user capacity before moving to the next node.
- Kept lower-priority active nodes as connection failover targets.
- Added a 5 ms ordering hysteresis and stable fallback ordering when ICMP is unavailable.
- Added `--selection capacity` to retain capacity-weighted round-robin behavior.

## 1.2.1 - 2026-08-11

- Raised the FRP server work-connection pool limit for high-concurrency relays.
- Added a 128-connection warm pool per route to absorb connection bursts.

## 1.2.0 - 2026-08-09

- Added optional per-route PROXY Protocol v2 support for preserving client source addresses.
- Added `--proxy-protocol` to `api-token`, `join`, direct `add`, and balancer workflows.

## 1.1.1 - 2026-08-01

- Updated the Go module, installer, updater, badges and documentation after the repository was renamed to `kuzoVS/kuzrelay`.

## 1.1.0 - 2026-08-01

- Added connection-level round-robin and smooth weighted round-robin balancers.
- Added per-backend weights, zero-weight maintenance mode and connection failover.
- Added read-only Remnawave node synchronization with DNS/IP matching.
- Added Caddy custom-path authentication through `X-Api-Key`.
- Added capacity-based dynamic weights and offline-node exclusion.
- Added manual and optional weekly checksum-verified self-updates.

## 1.0.0 - 2026-08-01

- Initial KuzRelay release.
- Native Go CLI and enrollment API.
- Isolated FRP server/client pair per route.
- Public listeners for Realm-style mappings.
- Loopback allocation for Xray bridge topologies.
- One-time enrollment tokens with route-name and public-port claims.
- HTTPS certificate pinning.
- FRP TLS enforcement and disabled TCP multiplexing.
- Hardened persistent systemd services.
- amd64 and arm64 build targets.
