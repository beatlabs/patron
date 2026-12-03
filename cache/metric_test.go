package cache

import (
	"context"
	"sync"
	"testing"

	patronmetric "github.com/beatlabs/patron/observability/metric"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	metricsdk "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestUseCaseAttribute(t *testing.T) {
	assert.Equal(t, attribute.String("cache.use_case", "test"), UseCaseAttribute("test"))
}

func TestObserveWithoutSetup(t *testing.T) {
	prevCounter := cacheCounter
	prevOnce := cacheOnce
	cacheCounter = nil
	cacheOnce = sync.OnceFunc(func() {
		cacheCounter = patronmetric.Int64Counter(packageName, "cache.counter", "Number of cache calls.", "1")
	})
	t.Cleanup(func() {
		if prevCounter != nil {
			cacheCounter = prevCounter
			cacheOnce = prevOnce
		}
	})

	assert.NotPanics(t, func() {
		ObserveHit(context.Background(), attribute.String("test", "test"))
		ObserveMiss(context.Background(), attribute.String("test", "test"))
		ObserveEviction(context.Background(), attribute.String("test", "test"))
	})
	assert.NotNil(t, cacheCounter)
}

func TestSetupAndUseMetrics(t *testing.T) {
	SetupMetricsOnce()

	read := metricsdk.NewManualReader()
	provider := metricsdk.NewMeterProvider(metricsdk.WithReader(read))
	defer func() {
		err := provider.Shutdown(context.Background())
		if err != nil {
			t.Fatal(err)
		}
	}()

	otel.SetMeterProvider(provider)

	assert.NotNil(t, cacheCounter)

	ObserveHit(context.Background(), attribute.String("test", "test"))

	collectedMetrics := &metricdata.ResourceMetrics{}
	require.NoError(t, read.Collect(context.Background(), collectedMetrics))

	assert.Len(t, collectedMetrics.ScopeMetrics, 1)

	ObserveMiss(context.Background(), attribute.String("test", "test"))

	collectedMetrics = &metricdata.ResourceMetrics{}
	require.NoError(t, read.Collect(context.Background(), collectedMetrics))

	assert.Len(t, collectedMetrics.ScopeMetrics, 1)

	ObserveEviction(context.Background(), attribute.String("test", "test"))

	collectedMetrics = &metricdata.ResourceMetrics{}
	require.NoError(t, read.Collect(context.Background(), collectedMetrics))

	assert.Len(t, collectedMetrics.ScopeMetrics, 1)
}

func TestPrecomputedObserversEmitIdenticalAttributes(t *testing.T) {
	prevCounter := cacheCounter
	prevOnce := cacheOnce
	prevProvider := otel.GetMeterProvider()

	reader := metricsdk.NewManualReader()
	provider := metricsdk.NewMeterProvider(metricsdk.WithReader(reader))
	t.Cleanup(func() {
		_ = provider.Shutdown(context.Background())
		otel.SetMeterProvider(prevProvider)
		cacheCounter = prevCounter
		cacheOnce = prevOnce
	})

	otel.SetMeterProvider(provider)
	cacheCounter = nil
	cacheOnce = sync.OnceFunc(func() {
		cacheCounter = patronmetric.Int64Counter(packageName, "cache.counter", "Number of cache calls.", "1")
	})

	ctx := context.Background()
	typeAttr := attribute.String("cache.type", "lru")
	useCaseAttr := UseCaseAttribute("users")

	// Emit via legacy functions and via precomputed observers; both must aggregate into the same data points.
	ObserveHit(ctx, typeAttr, useCaseAttr)
	NewHitObserver(typeAttr, useCaseAttr).Observe(ctx)

	ObserveMiss(ctx, typeAttr, useCaseAttr)
	NewMissObserver(typeAttr, useCaseAttr).Observe(ctx)

	ObserveEviction(ctx, typeAttr, useCaseAttr)
	NewEvictionObserver(typeAttr, useCaseAttr).Observe(ctx)

	rm := &metricdata.ResourceMetrics{}
	require.NoError(t, reader.Collect(ctx, rm))
	require.Len(t, rm.ScopeMetrics, 1)
	require.Len(t, rm.ScopeMetrics[0].Metrics, 1)

	sum, ok := rm.ScopeMetrics[0].Metrics[0].Data.(metricdata.Sum[int64])
	require.True(t, ok)
	require.Len(t, sum.DataPoints, 3)

	got := make(map[string]int64, 3)
	for _, dp := range sum.DataPoints {
		statusVal, exists := dp.Attributes.Value(cacheStatusAttribute)
		require.True(t, exists)
		typeVal, exists := dp.Attributes.Value("cache.type")
		require.True(t, exists)
		assert.Equal(t, "lru", typeVal.AsString())
		ucVal, exists := dp.Attributes.Value("cache.use_case")
		require.True(t, exists)
		assert.Equal(t, "users", ucVal.AsString())
		got[statusVal.AsString()] = dp.Value
	}

	assert.Equal(t, map[string]int64{
		"hit":   2,
		"miss":  2,
		"evict": 2,
	}, got)
}
