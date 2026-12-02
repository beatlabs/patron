package cache

import (
	"context"
	"sync"

	patronmetric "github.com/beatlabs/patron/observability/metric"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const (
	packageName          = "cache"
	cacheStatusAttribute = "cache.status"
)

var (
	cacheHitAttribute   = attribute.String(cacheStatusAttribute, "hit")
	cacheMissAttribute  = attribute.String(cacheStatusAttribute, "miss")
	cacheEvictAttribute = attribute.String(cacheStatusAttribute, "evict")
	cacheCounter        metric.Int64Counter
	cacheOnce           = sync.OnceFunc(func() {
		cacheCounter = patronmetric.Int64Counter(packageName, "cache.counter", "Number of cache calls.", "1")
	})
)

// SetupMetricsOnce initializes the cache counter.
func SetupMetricsOnce() {
	cacheOnce()
}

// UseCaseAttribute returns an attribute.KeyValue with the use case.
func UseCaseAttribute(useCase string) attribute.KeyValue {
	return attribute.String("cache.use_case", useCase)
}

func observe(ctx context.Context, status attribute.KeyValue, attrs ...attribute.KeyValue) {
	cacheOnce()
	attrs = append(attrs, status)
	cacheCounter.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// ObserveHit increments the cache hit counter.
func ObserveHit(ctx context.Context, attrs ...attribute.KeyValue) {
	observe(ctx, cacheHitAttribute, attrs...)
}

// ObserveMiss increments the cache miss counter.
func ObserveMiss(ctx context.Context, attrs ...attribute.KeyValue) {
	observe(ctx, cacheMissAttribute, attrs...)
}

// ObserveEviction increments the cache eviction counter.
func ObserveEviction(ctx context.Context, attrs ...attribute.KeyValue) {
	observe(ctx, cacheEvictAttribute, attrs...)
}
