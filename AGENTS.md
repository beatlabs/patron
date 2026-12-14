# Patron

Patron is a Go microservice framework with vendored dependencies. `Service`
owns lifecycle and observability. Components implement
`Run(context.Context) error`. Clients wrap external services.

Apply this guide and the nearest package guide for each touched path. Read
missing guides on demand under [cache](cache/AGENTS.md), [client](client/AGENTS.md),
[component/http](component/http/AGENTS.md),
[observability](observability/AGENTS.md) or
[reliability](reliability/AGENTS.md).

## Scope and delivery

- Proceed with authorized local edits and checks. Preserve unrelated work and
  keep secrets out of code, logs and commits. Ask before destructive actions or
  external changes outside the request.
- For parallel work use Worktrunk (`wt list`, `wt switch --create <branch>` or
  `wt switch <branch>`). Stay here if requested or relevant edits already exist.
  Use `wt merge` and `wt remove` only for authorized integration and cleanup.
- Use `gh` for GitHub. Read `gh issue view <number>` before fixing an issue.
  Follow the [issue](.github/ISSUE_TEMPLATE.md) and
  [PR](.github/PULL_REQUEST_TEMPLATE.md) templates. Reference the issue, include
  `Closes #<number>` when resolved and describe verification.
- Before committing or pushing run `git status --short` and check staged scope.
  [Sign off every commit](docs/SIGNYOURWORK.md) with `git commit -s`. CI must
  pass.

## Implementation

- Use functional options (`New(required, opts...)`, `OptionFunc`). Avoid
  builders and mutable globals. Put `context.Context` first for blocking or
  request-scoped work. Bound waits, manage goroutines and close resources.
- Return errors instead of panicking in library code. Handle every error, wrap
  with `%w`, combine with `errors.Join` and match with `errors.Is` or
  `errors.As`.
- Keep Go doc and [API docs](docs/api/) current for exports, defaults,
  environment, routes, middleware, observability and setup. Update
  [examples](examples/) when recommended usage changes. Record old behavior, new
  behavior and migration in [BREAKING.md](BREAKING.md), including breaking
  security defaults.
- On OTel upgrades align any explicit semconv imports and run
  `go mod tidy && go mod vendor`.

## Verification

- Use [go.mod](go.mod) for Go and [CI](.github/workflows/ci.yml) for the
  golangci-lint pin. See `make help` and [.golangci.yml](.golangci.yml) for
  targets and lint settings.
- Verify affected behavior locally, fix regressions and repeat affected checks.
  For a focused run use `go test -race ./path/to/pkg -run '^TestName$'`. Follow
  existing testify and goleak patterns. Review the diff and report results and
  gaps.
- **Before pushing** run `make test` and `make lint`. Both invoke the required
  `make fmtcheck` prerequisite. Reuse passing checks only for unchanged inputs
  and target state.
- For changes to integration-backed packages, infrastructure clients or
  components, examples/e2e, Docker/dependencies or public runtime behavior, also
  run `make deps-start` then `make testint` before pushing. Run `make deps-stop`
  during cleanup even after failures, **only when no sibling run uses the shared
  Compose stack**. Concurrent suites are supported. Report exact Docker or
  service failures and mark verification incomplete.
- CI exercises examples separately from `make testint`. To check example
  behavior with dependencies up, run `make example-service` and then
  `make example-client` in another terminal. Stop the service afterward.
- Use `//go:build integration` in `integration_test.go` or
  `*_integration_test.go`. Add `-tags=integration` for focused integration runs.
  Use UUID suffixes for topics, queues, tables, keys and client IDs, with
  `t.Cleanup` for deletion. Bind loopback servers on `:0`. Randomize Valkey DBs
  in `1..63` for `FlushDB` or `Purge`, keeping DB 0 non-destructive. Wait for
  Kafka topic metadata under KRaft.
- CI runs `make bench-smoke` for one iteration. For comparisons use
  `make bench BENCH_COUNT=10` outputs with `benchstat`. Match names,
  `BENCH_PKG`, `BENCH_FILTER` and `BENCH_TIME` across runs.

## Context-mode

When context-mode is available, follow these rules using installed equivalents.

- Limit shell output to 20 lines. Direct reads are for edits. Batch commands
  and search their output with `ctx_batch` or `ctx_batch_execute`. Analyze files
  and large results with `ctx_execute` or `ctx_execute_file`. Use `ctx_index`
  with descriptive labels and `ctx_search` for follow-ups.
- No shell curl, wget, inline HTTP or direct URL tools. Use
  `ctx_fetch_and_index` then search, or fetch in sandboxed `ctx_execute`.
  Protect private URLs and data.
- For `ctx stats`, `ctx doctor` or `ctx upgrade`, call the corresponding MCP
  tool. Show stats verbatim. Report doctor as a checklist. Follow returned
  commands within authorization.
- Keep replies under 500 words. Save requested artifacts in the agreed scope
  and return paths with one-line descriptions.
