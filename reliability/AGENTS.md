# Reliability

- [CircuitBreaker.Execute](circuitbreaker/breaker.go) takes context and an
  action. Match `*OpenError` with `errors.As`. An open circuit or exhausted
  half-open probe budget rejects the call without invoking the action.
- Preserve `FailureThreshold`, `RetryTimeout`, `RetrySuccessThreshold` and
  `MaxRetryExecutionThreshold` semantics. Keep the effective half-open budget at
  least one, ignore stale probe completions and retain OTel state counters. HTTP
  opts in via [WithCircuitBreaker](../client/http/option.go).
- [Retry](retry/retry.go) requires more than one total attempt. Delay only
  between failures with attempts remaining. Return the first success or the last
  error.
