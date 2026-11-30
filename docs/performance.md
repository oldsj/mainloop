# Development performance

Status: no measurements for the current stack yet. Python-era measurements are in git history before `e776537`.

## Open items

- Wall time of `go test -race ./...` and `golangci-lint run ./...` in `server/`, on the dev host and in the CI job.
- Wall time of the `web/` type check, lint, Vitest run and Vite build.

## Runtime

No runtime measurements: sleep and wake latency, actors per worker and per-agent resource use have not been measured on the current kagent and Substrate versions.
