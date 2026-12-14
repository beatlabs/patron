# Cache backends

- Implement [Cache or TTLCache](cache.go) in `cache/<name>`. Operations take
  context first and string keys. Keep a miss distinct from an error in `Get`.
  Expiring backends add `SetTTL`.
- [LRU](lru/lru.go) is generic. Use string keys and `any` values for interface
  compatibility. Preserve `NewWithEvict` callbacks.
- Use [shared metrics](metric.go) for hits, misses and applicable evictions by
  backend and use case.
- Cover Redis and other external backends with integration tests.
  [Redis Purge](redis/redis.go) flushes the entire DB. Follow the root Valkey
  isolation rules.
