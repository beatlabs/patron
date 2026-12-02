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
