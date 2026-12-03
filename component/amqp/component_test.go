package amqp

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testURL   = "url"
	testQueue = "queue"
)

func TestNew(t *testing.T) {
	t.Parallel()
	proc := func(_ context.Context, b Batch) {
		_, _ = b.ACK()
	}

	type args struct {
		url   string
		queue string
		proc  ProcessorFunc
		oo    []OptionFunc
	}
	tests := map[string]struct {
		args        args
		expectedErr string
	}{
		"success": {
			args: args{
				url:   testURL,
				queue: testQueue,
				proc:  proc,
				oo:    []OptionFunc{WithBatching(5, 5*time.Millisecond)},
			},
		},
		"missing url": {
			args: args{
				url:   "",
				queue: testQueue,
				proc:  proc,
				oo:    []OptionFunc{WithBatching(5, 5*time.Millisecond)},
			},
			expectedErr: "url is empty",
		},
		"missing queue": {
			args: args{
				url:   testURL,
				queue: "",
				proc:  proc,
				oo:    []OptionFunc{WithBatching(5, 5*time.Millisecond)},
			},
			expectedErr: "queue is empty",
		},
		"missing process function": {
			args: args{
				url:   testURL,
				queue: testQueue,
				proc:  nil,
				oo:    []OptionFunc{WithBatching(5, 5*time.Millisecond)},
			},
			expectedErr: "process function is nil",
		},
		"batching option fails": {
			args: args{
				url:   testURL,
				queue: testQueue,
				proc:  proc,
				oo:    []OptionFunc{WithBatching(0, 5*time.Millisecond)},
			},
			expectedErr: "count should be larger than 1 message",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := New(tt.args.url, tt.args.queue, tt.args.proc, tt.args.oo...)

			if tt.expectedErr != "" {
				require.EqualError(t, err, tt.expectedErr)
				assert.Nil(t, got)
			} else {
				require.NoError(t, err)
				assert.NotNil(t, got)
			}
		})
	}
}

func TestLogStatsError(t *testing.T) {
	errOutput := captureAMQPLogOutput(t, func() {
		logStatsError(errors.New("stats failed"))
	})

	assert.Contains(t, errOutput, "failed to report amqp stats")
	assert.NotContains(t, errOutput, "%v")
	assert.Contains(t, errOutput, "stats failed")
}

func TestRun_WithRetryZero(t *testing.T) {
	t.Parallel()

	t.Run("subscribe error returns error after single attempt", func(t *testing.T) {
		t.Parallel()

		subscribeErr := errors.New("dial failed")
		var attempts atomic.Int32

		cmp, err := New(testURL, testQueue, func(_ context.Context, _ Batch) {}, WithRetry(0, time.Second))
		require.NoError(t, err)
		cmp.subscribeFn = func() (subscription, error) {
			attempts.Add(1)
			return subscription{}, subscribeErr
		}

		err = cmp.Run(context.Background())
		require.ErrorIs(t, err, subscribeErr)
		assert.Equal(t, int32(1), attempts.Load())
	})

	t.Run("processLoop error returns error after single attempt", func(t *testing.T) {
		t.Parallel()

		var attempts atomic.Int32
		cmp, err := New(testURL, testQueue, func(_ context.Context, _ Batch) {}, WithRetry(0, time.Second))
		require.NoError(t, err)
		cmp.subscribeFn = func() (subscription, error) {
			attempts.Add(1)
			ch := make(chan amqp.Delivery)
			close(ch)
			return subscription{deliveries: ch}, nil
		}

		err = cmp.Run(context.Background())
		require.EqualError(t, err, "subscription channel closed")
		assert.Equal(t, int32(1), attempts.Load())
	})
}

func TestRun_ReturnsSubscribeErrorWhenRetriesExhausted(t *testing.T) {
	t.Parallel()

	subscribeErr := errors.New("dial failed")
	var attempts atomic.Int32

	cmp, err := New(testURL, testQueue, func(_ context.Context, _ Batch) {}, WithRetry(2, time.Millisecond))
	require.NoError(t, err)
	cmp.subscribeFn = func() (subscription, error) {
		attempts.Add(1)
		return subscription{}, subscribeErr
	}

	err = cmp.Run(context.Background())
	require.ErrorIs(t, err, subscribeErr)
	assert.Equal(t, int32(3), attempts.Load())
}

func TestRun_RetrySleepRespectsContext(t *testing.T) {
	t.Parallel()

	t.Run("cancel during subscribe retry sleep", func(t *testing.T) {
		t.Parallel()

		var attempts atomic.Int32
		cmp, err := New(testURL, testQueue, func(_ context.Context, _ Batch) {}, WithRetry(5, 10*time.Second))
		require.NoError(t, err)
		cmp.subscribeFn = func() (subscription, error) {
			attempts.Add(1)
			return subscription{}, errors.New("dial failed")
		}

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()

		start := time.Now()
		err = cmp.Run(ctx)
		require.NoError(t, err)
		assert.Less(t, time.Since(start), time.Second)
		assert.Equal(t, int32(1), attempts.Load())
	})

	t.Run("cancel during processLoop retry sleep", func(t *testing.T) {
		t.Parallel()

		var attempts atomic.Int32
		cmp, err := New(testURL, testQueue, func(_ context.Context, _ Batch) {}, WithRetry(5, 10*time.Second))
		require.NoError(t, err)
		cmp.subscribeFn = func() (subscription, error) {
			attempts.Add(1)
			ch := make(chan amqp.Delivery)
			close(ch)
			return subscription{deliveries: ch}, nil
		}

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()

		start := time.Now()
		err = cmp.Run(ctx)
		require.NoError(t, err)
		assert.Less(t, time.Since(start), time.Second)
		assert.Equal(t, int32(1), attempts.Load())
	})
}

func TestProcessLoop_EmptyBatchTimeoutDoesNotCallProc(t *testing.T) {
	t.Parallel()

	var procCalls atomic.Int32
	cmp, err := New(testURL, testQueue, func(_ context.Context, _ Batch) {
		procCalls.Add(1)
	}, WithBatching(5, 10*time.Millisecond), WithStatsInterval(time.Hour))
	require.NoError(t, err)

	deliveries := make(chan amqp.Delivery)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	err = cmp.processLoop(ctx, subscription{deliveries: deliveries})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Zero(t, procCalls.Load())
}

func TestProcessLoop_FlushesBufferedMessagesAndEndsSpansOnExit(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		closeDeliveries bool
	}{
		"context cancellation": {closeDeliveries: false},
		"channel closed":       {closeDeliveries: true},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var flushedMessages []Message
			cmp, err := New(testURL, testQueue, func(_ context.Context, b Batch) {
				// Intentionally do not ACK/NACK to verify processLoop ends spans on exit.
				flushedMessages = append(flushedMessages, b.Messages()...)
			}, WithBatching(5, time.Hour), WithStatsInterval(time.Hour))
			require.NoError(t, err)

			deliveries := make(chan amqp.Delivery, 1)
			deliveries <- amqp.Delivery{MessageId: "buffered-1", Body: []byte("hello")}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			if tt.closeDeliveries {
				close(deliveries)
			} else {
				go func() {
					time.Sleep(20 * time.Millisecond)
					cancel()
				}()
			}

			err = cmp.processLoop(ctx, subscription{deliveries: deliveries})
			require.Error(t, err)
			require.Len(t, flushedMessages, 1)
			assert.Equal(t, "buffered-1", flushedMessages[0].ID())
			assert.False(t, flushedMessages[0].Span().IsRecording())
		})
	}
}

func captureAMQPLogOutput(t *testing.T, fn func()) string {
	t.Helper()

	originalLogger := slog.Default()
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	defer func() {
		slog.SetDefault(originalLogger)
	}()

	slog.SetDefault(logger)
	fn()

	return buf.String()
}
