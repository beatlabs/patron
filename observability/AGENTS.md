# Observability

- Preserve OTLP transport security. Reserve
  `OTEL_EXPORTER_OTLP_INSECURE=true` for local tests and examples.
- Keep service attributes schemaless when merging with the default resource.
  This avoids schema URL conflicts on OTel upgrades.
- [Service construction](../service.go) calls `observability.Setup` once per
  service. Preserve deferred `Provider.Shutdown(ctx)` in `Service.Run` so
  tracing and metrics flush on exit.
- Reuse
  [ComponentAttribute, ClientAttribute and StatusAttribute](observability.go)
  for consistent telemetry. `StatusAttribute(err)` maps errors to
  `FailedAttribute` and nil to `SucceededAttribute`.
- Use [log.WithContext and log.FromContext](log/log.go) for request logging.
  Preserve service, version and host fields. Service setup reads
  `PATRON_LOG_LEVEL`. Use `log.SetLevel` for runtime changes.
