# Contributing

## Development

Requirements: Go 1.23+.

```bash
go test ./...
go vet ./...
```

Build Linux artifacts:

```bash
make build
```

## Pull requests

- Keep changes scoped and backwards-aware.
- Add tests for allocation, token claims, generated FRP config, and API behavior.
- Do not weaken certificate pinning, token isolation, file permissions, or systemd hardening.
- Document user-visible CLI or configuration changes.
- Do not include production credentials, IP inventories, or generated secret configs.

## Design principles

- No SSH dependency.
- One static KuzRelay binary.
- No external Go runtime dependencies unless clearly justified.
- Route isolation over hidden global state.
- Explicit errors instead of silently taking over occupied ports.
- Existing Xray, RemnaNode and unrelated systemd services must remain untouched.
