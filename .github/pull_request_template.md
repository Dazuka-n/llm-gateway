## What

<!-- one paragraph: what changes and why -->

## Checklist

- [ ] `make test` passes (`go test -race ./...`), new behaviour has table-driven tests
- [ ] `make lint` clean (gofmt, goimports, golangci-lint)
- [ ] Integration tests updated if Redis/Postgres/upstream behaviour changed (`make test-integration`)
- [ ] `codebase-guide.md` updated if a package, interface or hot-path changed
- [ ] New or changed design decision has an ADR in `docs/adr/` (or "n/a")
- [ ] Env vars / headers / metrics added are in `.env.example`, `infra/grafana/dashboards`, and the README
- [ ] Load numbers: unchanged (no hot-path change) / re-run `make load` and updated the README table
- [ ] Conventional Commit title (`feat(ratelimit): ...`, `fix(stream): ...`)
