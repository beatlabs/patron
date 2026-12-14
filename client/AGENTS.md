# Client wrappers

- For new wrappers use `client/<name>`,
  `New(required, opts...) (*Client, error)` and `OptionFunc` in `option.go`.
  Preserve SDK-specific APIs. SQS and SNS use AWS SDK v2 `NewFromConfig` with
  `aws.Config`.
- Reuse SDK instrumentation where available. For custom spans use
  [tracing](../observability/trace/) and `observability.ClientAttribute`.
  Propagate [correlation IDs](../correlation/)
  from context via `correlation.HeaderID` (`X-Correlation-Id`) on HTTP, AMQP,
  Kafka and MQTT. Put high-throughput metrics in `metric.go`.
- Pass franz-go options via [WithKafkaOptions](kafka/option.go). Preserve sync
  and async send and producer cleanup.
- HTTP circuit breaking is opt-in via [WithCircuitBreaker](http/option.go).
  Check [breaker behavior](../reliability/AGENTS.md) when changing that
  integration.
