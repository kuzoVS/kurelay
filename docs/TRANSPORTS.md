# FRP transport notes

KuzRelay 1.0 uses FRP exclusively. Reverse SSH is no longer generated or configured.

## Connection model

Every route runs an isolated FRP server/client pair with `transport.tcpMux = false`. This avoids
placing every proxied connection into one outer TCP stream. The tradeoff is more sockets and
handshakes, which is appropriate for long-lived Xray connections and makes failure isolation
clearer.

## Security model

- Each route receives an independent random FRP token.
- Xray-facing listeners use allocated addresses inside `127.0.0.0/8` by default.
- FRP control ports are public but require their route token.
- Enrollment uses one-time tokens over HTTPS with certificate pinning.
- Generated systemd services use `NoNewPrivileges`, `PrivateTmp`, `ProtectHome`, and
  `ProtectSystem=strict`.

FRP transport TLS is enabled and enforced without requiring a domain or SNI. The application
payload may already be protected by REALITY/TLS, but FRP TLS additionally prevents passive
observation of the route token and control protocol.

## Scaling

`LimitNOFILE=1048576` is applied to FRP services, but host kernel limits, conntrack, CPU, memory,
provider limits, and packet loss still determine practical capacity. Load-test p95/p99 latency,
reconnect behavior, and concurrent sockets before placing thousands of users on one route.

Multiple shards remove a single-process failure domain. Multiple physical entry and exit nodes
are still preferable around 10,000 active connections.

Official FRP documentation:

- https://gofrp.org/en/docs/overview/
- https://gofrp.org/en/docs/features/common/network/network/
- https://gofrp.org/en/docs/features/common/load-balancer/
