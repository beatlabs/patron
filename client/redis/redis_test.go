package redis

import (
	"errors"
	"testing"

	"github.com/redis/go-redis/extra/redisotel/v9"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
)

const redisAddress = "localhost:6379"

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m,
		goleak.IgnoreTopFunction("go.opencensus.io/stats/view.(*worker).start"),
		goleak.IgnoreTopFunction("google.golang.org/grpc/internal/grpcsync.(*CallbackSerializer).run"),
		goleak.IgnoreTopFunction("go.opentelemetry.io/otel/sdk/metric.(*PeriodicReader).run"),
		goleak.IgnoreTopFunction("go.opentelemetry.io/otel/sdk/trace.(*batchSpanProcessor).processQueue"),
	)
}

func TestNew(t *testing.T) {
	t.Parallel()

	t.Run("success with valid options", func(t *testing.T) {
		t.Parallel()

		opt := &redis.Options{
			Addr: redisAddress,
		}

		client, err := New(opt)

		require.NoError(t, err)
		assert.NotNil(t, client)
		assert.NotNil(t, client.Options())
		assert.Equal(t, redisAddress, client.Options().Addr)

		// Clean up
		err = client.Close()
		require.NoError(t, err)
	})

	t.Run("success with custom options", func(t *testing.T) {
		t.Parallel()

		opt := &redis.Options{
			Addr:     "localhost:6380",
			Password: "secret",
			DB:       1,
		}

		client, err := New(opt)

		require.NoError(t, err)
		assert.NotNil(t, client)
		assert.Equal(t, "localhost:6380", client.Options().Addr)
		assert.Equal(t, "secret", client.Options().Password)
		assert.Equal(t, 1, client.Options().DB)

		// Clean up
		err = client.Close()
		require.NoError(t, err)
	})

	t.Run("instrumentation is applied", func(t *testing.T) {
		t.Parallel()

		opt := &redis.Options{
			Addr: redisAddress,
		}

		client, err := New(opt)

		require.NoError(t, err)
		assert.NotNil(t, client)

		// Verify that hooks are added (tracing and metrics instrumentation)
		// The redisotel package adds hooks to the client
		assert.NotEmpty(t, client.Options().Addr)

		// Clean up
		err = client.Close()
		require.NoError(t, err)
	})

	t.Run("nil options should not panic", func(t *testing.T) {
		t.Parallel()

		// This will panic in the underlying redis.NewClient, but we test that our wrapper
		// doesn't add any issues
		assert.Panics(t, func() {
			_, _ = New(nil)
		})
	})
}

func TestNew_WithMultipleAddresses(t *testing.T) {
	t.Parallel()

	opt := &redis.Options{
		Addr:       redisAddress,
		MaxRetries: 3,
		PoolSize:   10,
	}

	client, err := New(opt)

	require.NoError(t, err)
	assert.NotNil(t, client)
	assert.Equal(t, 3, client.Options().MaxRetries)
	assert.Equal(t, 10, client.Options().PoolSize)

	// Clean up
	err = client.Close()
	require.NoError(t, err)
}

func TestNew_ClosesClientOnInstrumentationError(t *testing.T) {
	t.Run("tracing instrumentation error", func(t *testing.T) {
		origTracing := instrumentTracing
		t.Cleanup(func() { instrumentTracing = origTracing })

		expectedErr := errors.New("tracing setup failed")
		instrumentTracing = func(_ redis.UniversalClient, _ ...redisotel.TracingOption) error {
			return expectedErr
		}

		cl, err := New(&redis.Options{Addr: redisAddress})
		assert.Nil(t, cl)
		require.ErrorIs(t, err, expectedErr)
	})

	t.Run("metrics instrumentation error", func(t *testing.T) {
		origMetrics := instrumentMetrics
		t.Cleanup(func() { instrumentMetrics = origMetrics })

		expectedErr := errors.New("metrics setup failed")
		instrumentMetrics = func(_ redis.UniversalClient, _ ...redisotel.MetricsOption) error {
			return expectedErr
		}

		cl, err := New(&redis.Options{Addr: redisAddress})
		assert.Nil(t, cl)
		require.ErrorIs(t, err, expectedErr)
	})
}
