# Security Policy

## Supported versions

Security fixes are provided for the latest published release.

## Reporting a vulnerability

Do not open a public issue containing credentials, tokens, private IP topology, certificates, or production logs.

Use GitHub private vulnerability reporting for `kuzoVS/kuzrelay` when available. Include:

- affected version and architecture;
- a minimal reproduction;
- security impact;
- whether the issue is exploitable remotely;
- suggested mitigation, if known.

## Security boundaries

KuzRelay manages FRP routes as root because it writes systemd units and binds public ports. Treat the RU enrollment API as administrative infrastructure.

Recommended deployment:

- restrict `8787/tcp` to administrative/EU addresses and close it after enrollment;
- restrict FRP control range to known EU egress addresses where possible;
- keep public client ports separate from control ports;
- never publish `/etc/kuzrelay` or command output containing join tokens;
- never publish `/etc/kuzrelay/remnawave.json`; it contains the panel API token and optional Caddy API key;
- use unique route names and tokens;
- keep RU/EU hosts and FRP updated;
- review `kuzrelay entry-list` periodically for stale routes.

KuzRelay does not authenticate VPN users and does not replace Xray protocol security.
