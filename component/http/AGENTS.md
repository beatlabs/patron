# HTTP server

- Use `NewRoute` with ServeMux patterns such as `GET /api/users`. Collect
  construction errors with `Routes.Append` and `Result`. Use
  [route options](route_option.go) for auth, rate limits and GET-only caching
  (`cache.TTLCache`).
- Preserve the [router](router/router.go) chain. `middleware.Chain` runs
  requests left to right. Application routes get recovery, optional app headers,
  observability, logging/tracing and compression before router middleware, then
  route middleware. In middleware, preserve the wrapped response writer.
- `GET /alive` and `GET /ready` are automatic. The router does not install
  `/metrics`. Profiling is opt-in. Standard routes skip application middleware,
  so protect profiling explicitly through
  [profiling options](router/router_option.go). `WithProfiling` appends
  middleware, `WithProfilingMiddlewares` replaces it and `WithExpVarProfiling`
  enables profiling without adding protection.
- Pass auth or equivalent protection to [LoggingRoutes](observability.go).
  `POST /debug/log/{level}` changes the running service's log level.
- Check [component defaults](component.go) for `PATRON_HTTP_DEFAULT_PORT`
  (50000), `PATRON_HTTP_READ_TIMEOUT` and `PATRON_HTTP_WRITE_TIMEOUT`. The
  router parses `PATRON_HTTP_STATUS_ERROR_LOGGING`.
