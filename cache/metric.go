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

// Observer increments the cache counter with a precomputed attribute set.
type Observer struct {
	opts []metric.AddOption
}

// Observe increments the cache counter by 1 using the precomputed attributes.
func (o Observer) Observe(ctx context.Context) {
	cacheOnce()
	cacheCounter.Add(ctx, 1, o.opts...)
}

func newObserver(status attribute.KeyValue, attrs ...attribute.KeyValue) Observer {
	all := make([]attribute.KeyValue, 0, len(attrs)+1)
	all = append(all, attrs...)
	all = append(all, status)
	return Observer{
		opts: []metric.AddOption{metric.WithAttributeSet(attribute.NewSet(all...))},
	}
}

// NewHitObserver returns an Observer with precomputed hit attributes.
func NewHitObserver(attrs ...attribute.KeyValue) Observer {
	return newObserver(cacheHitAttribute, attrs...)
}

// NewMissObserver returns an Observer with precomputed miss attributes.
func NewMissObserver(attrs ...attribute.KeyValue) Observer {
	return newObserver(cacheMissAttribute, attrs...)
}

// NewEvictionObserver returns an Observer with precomputed eviction attributes.
func NewEvictionObserver(attrs ...attribute.KeyValue) Observer {
	return newObserver(cacheEvictAttribute, attrs...)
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
