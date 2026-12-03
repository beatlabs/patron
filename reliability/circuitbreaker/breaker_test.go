package circuitbreaker

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	internaltest "github.com/beatlabs/patron/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	circuitBreakerName = "test"
	closedTestCase     = "closed"
	openTestCase       = "open"
	halfOpenTestCase   = "half open"
)

func TestNew(t *testing.T) {
	t.Parallel()

	validSetting := Setting{RetrySuccessThreshold: uint(1), MaxRetryExecutionThreshold: 1}
	invalidSetting := Setting{RetrySuccessThreshold: 2, MaxRetryExecutionThreshold: 1}
	type args struct {
		name string
		s    Setting
	}
	tests := map[string]struct {
		args    args
		wantErr bool
	}{
		"success":          {args: args{name: circuitBreakerName, s: validSetting}, wantErr: false},
		"missing name":     {args: args{name: "", s: validSetting}, wantErr: true},
		"invalid settings": {args: args{name: circuitBreakerName, s: invalidSetting}, wantErr: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := New(tt.args.name, tt.args.s)
			if tt.wantErr {
				require.Error(t, err)
				assert.Nil(t, got)
			} else {
				require.NoError(t, err)
				assert.NotNil(t, got)
			}
		})
	}
}

func TestCircuitBreaker_isHalfOpen(t *testing.T) {
	t.Parallel()

	type fields struct {
		status    status
		nextRetry int64
	}
	tests := map[string]struct {
		fields fields
		want   bool
	}{
		closedTestCase:   {fields: fields{status: closed, nextRetry: tsFuture}, want: false},
		openTestCase:     {fields: fields{status: opened, nextRetry: time.Now().Add(1 * time.Hour).UnixNano()}, want: false},
		halfOpenTestCase: {fields: fields{status: opened, nextRetry: time.Now().Add(-1 * time.Minute).UnixNano()}, want: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cb := &CircuitBreaker{
				status:    tt.fields.status,
				nextRetry: tt.fields.nextRetry,
			}
			assert.Equal(t, tt.want, cb.isHalfOpen())
		})
	}
}

func TestCircuitBreaker_isOpen(t *testing.T) {
	t.Parallel()

	type fields struct {
		status    status
		nextRetry int64
	}
	tests := map[string]struct {
		fields fields
		want   bool
	}{
		closedTestCase:   {fields: fields{status: closed, nextRetry: tsFuture}, want: false},
		halfOpenTestCase: {fields: fields{status: opened, nextRetry: time.Now().Add(-1 * time.Minute).UnixNano()}, want: false},
		openTestCase:     {fields: fields{status: opened, nextRetry: time.Now().Add(1 * time.Hour).UnixNano()}, want: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cb := &CircuitBreaker{
				status:    tt.fields.status,
				nextRetry: tt.fields.nextRetry,
			}
			assert.Equal(t, tt.want, cb.isOpen())
		})
	}
}

func TestCircuitBreaker_isClosed(t *testing.T) {
	t.Parallel()

	type fields struct {
		status    status
		nextRetry int64
	}
	tests := map[string]struct {
		fields fields
		want   bool
	}{
		closedTestCase:   {fields: fields{status: closed, nextRetry: tsFuture}, want: true},
		halfOpenTestCase: {fields: fields{status: opened, nextRetry: time.Now().Add(-1 * time.Minute).UnixNano()}, want: false},
		openTestCase:     {fields: fields{status: opened, nextRetry: time.Now().Add(1 * time.Hour).UnixNano()}, want: false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cb := &CircuitBreaker{
				status:    tt.fields.status,
				nextRetry: tt.fields.nextRetry,
			}
			assert.Equal(t, tt.want, cb.isClosed())
		})
	}
}

func TestCircuitBreaker_Close_Open_HalfOpen_Open_HalfOpen_Close(t *testing.T) {
	retryTimeout := 5 * time.Millisecond
	waitRetryTimeout := 7 * time.Millisecond

	set := Setting{FailureThreshold: uint(1), RetryTimeout: retryTimeout, RetrySuccessThreshold: 2, MaxRetryExecutionThreshold: 2}
	cb, err := New(circuitBreakerName, set)
	require.NoError(t, err)
	_, err = cb.Execute(context.Background(), testSuccessAction)
	require.NoError(t, err)
	assert.Equal(t, uint(0), cb.failures)
	assert.Equal(t, uint(0), cb.executions)
	assert.Equal(t, uint(0), cb.retries)
	assert.True(t, cb.isClosed())
	assert.Equal(t, tsFuture, cb.nextRetry)
	// will transition to open
	_, err = cb.Execute(context.Background(), testFailureAction)
	require.EqualError(t, err, "test error")
	assert.Equal(t, uint(0), cb.failures)
	assert.Equal(t, uint(0), cb.executions)
	assert.Equal(t, uint(0), cb.retries)
	assert.True(t, cb.isOpen())
	assert.Less(t, cb.nextRetry, tsFuture)
	// open, returns err immediately
	_, err = cb.Execute(context.Background(), testSuccessAction)
	require.EqualError(t, err, "circuit is open")
	assert.Equal(t, uint(0), cb.failures)
	assert.Equal(t, uint(0), cb.executions)
	assert.Equal(t, uint(0), cb.retries)
	assert.True(t, cb.isOpen())
	assert.Less(t, cb.nextRetry, tsFuture)
	// should be half open now and will stay in there
	time.Sleep(waitRetryTimeout)
	_, err = cb.Execute(context.Background(), testFailureAction)
	require.EqualError(t, err, "test error")
	assert.Equal(t, uint(1), cb.failures)
	assert.Equal(t, uint(1), cb.executions)
	assert.Equal(t, uint(0), cb.retries)
	assert.True(t, cb.isHalfOpen())
	assert.Less(t, cb.nextRetry, tsFuture)
	// should be half open now and will transition to open
	_, err = cb.Execute(context.Background(), testFailureAction)
	require.EqualError(t, err, "test error")
	assert.Equal(t, uint(0), cb.failures)
	assert.Equal(t, uint(0), cb.executions)
	assert.Equal(t, uint(0), cb.retries)
	assert.True(t, cb.isOpen())
	assert.Less(t, cb.nextRetry, tsFuture)
	// should be half open now and will transition to close
	time.Sleep(waitRetryTimeout)
	_, err = cb.Execute(context.Background(), testSuccessAction)
	require.NoError(t, err)
	assert.Equal(t, uint(0), cb.failures)
	assert.Equal(t, uint(1), cb.executions)
	assert.Equal(t, uint(1), cb.retries)
	assert.True(t, cb.isHalfOpen())
	assert.Less(t, cb.nextRetry, tsFuture)
	_, err = cb.Execute(context.Background(), testSuccessAction)
	require.NoError(t, err)
	assert.Equal(t, uint(0), cb.failures)
	assert.Equal(t, uint(0), cb.executions)
	assert.Equal(t, uint(0), cb.retries)
	assert.True(t, cb.isClosed())
	assert.Equal(t, tsFuture, cb.nextRetry)
}

func TestCircuitBreaker_ConcurrentHalfOpenFailuresIgnoreStaleCallers(t *testing.T) {
	t.Parallel()

	cb, err := New(circuitBreakerName, Setting{
		FailureThreshold:           10,
		RetryTimeout:               time.Second,
		RetrySuccessThreshold:      2,
		MaxRetryExecutionThreshold: 2,
	})
	require.NoError(t, err)

	for range 50 {
		cb.status = opened
		cb.failures = 0
		cb.executions = 0
		cb.retries = 0
		cb.nextRetry = time.Now().Add(-time.Second).UnixNano()

		start := make(chan struct{})
		var wg sync.WaitGroup
		for range 3 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				cb.incFailure(context.Background())
			}()
		}

		close(start)
		wg.Wait()

		assert.Equal(t, opened, cb.status)
		assert.Equal(t, uint(0), cb.failures)
		assert.Equal(t, uint(0), cb.executions)
		assert.Equal(t, uint(0), cb.retries)
		assert.Greater(t, cb.nextRetry, time.Now().UnixNano())
	}
}

func TestCircuitBreaker_ConcurrentHalfOpenSuccessesIgnoreStaleCallers(t *testing.T) {
	t.Parallel()

	cb, err := New(circuitBreakerName, Setting{
		FailureThreshold:           1,
		RetryTimeout:               time.Second,
		RetrySuccessThreshold:      2,
		MaxRetryExecutionThreshold: 3,
	})
	require.NoError(t, err)

	for range 50 {
		cb.status = opened
		cb.failures = 0
		cb.executions = 0
		cb.retries = 0
		cb.nextRetry = time.Now().Add(-time.Second).UnixNano()

		start := make(chan struct{})
		var wg sync.WaitGroup
		for range 3 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				cb.incSuccess(context.Background())
			}()
		}

		close(start)
		wg.Wait()

		assert.Equal(t, closed, cb.status)
		assert.Equal(t, uint(0), cb.failures)
		assert.Equal(t, uint(0), cb.executions)
		assert.Equal(t, uint(0), cb.retries)
		assert.Equal(t, tsFuture, cb.nextRetry)
	}
}

func TestCircuitBreaker_Execute_OpenCircuitEmitsMetric(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	shutdownMetrics, collectMetrics := internaltest.SetupMetrics(ctx, t)
	t.Cleanup(shutdownMetrics)

	cb, err := New(circuitBreakerName, Setting{
		FailureThreshold:           1,
		RetryTimeout:               time.Second,
		RetrySuccessThreshold:      1,
		MaxRetryExecutionThreshold: 1,
	})
	require.NoError(t, err)

	cb.status = opened
	cb.nextRetry = time.Now().Add(time.Second).UnixNano()

	actionCalled := false
	_, err = cb.Execute(ctx, func() (any, error) {
		actionCalled = true
		return "unexpected", nil
	})

	require.ErrorIs(t, err, errOpen)
	assert.False(t, actionCalled)

	collectedMetrics := collectMetrics(1)
	allMetrics := internaltest.AllMetrics(collectedMetrics)
	internaltest.AssertMetric(t, allMetrics, "circuit-breaker.status")
}

func TestCircuitBreaker_ClosedDoesNotOpenPrematurely(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		setting Setting
	}{
		"failure threshold greater than max retry": {
			setting: Setting{
				FailureThreshold:           5,
				RetryTimeout:               time.Second,
				RetrySuccessThreshold:      2,
				MaxRetryExecutionThreshold: 2,
			},
		},
		"zero max retry threshold": {
			setting: Setting{
				FailureThreshold:           3,
				RetryTimeout:               time.Second,
				RetrySuccessThreshold:      0,
				MaxRetryExecutionThreshold: 0,
			},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cb, err := New(circuitBreakerName, tt.setting)
			require.NoError(t, err)

			for i := uint(1); i < tt.setting.FailureThreshold; i++ {
				_, err = cb.Execute(context.Background(), testFailureAction)
				require.EqualError(t, err, "test error")
				assert.True(t, cb.isClosed())
				assert.Equal(t, i, cb.failures)
				assert.Equal(t, uint(0), cb.executions)
			}

			_, err = cb.Execute(context.Background(), testFailureAction)
			require.EqualError(t, err, "test error")
			assert.True(t, cb.isOpen())
			assert.Equal(t, uint(0), cb.failures)
			assert.Equal(t, uint(0), cb.executions)
		})
	}
}

func TestCircuitBreaker_HalfOpenSuccessReopensAtMaxRetryThreshold(t *testing.T) {
	t.Parallel()

	cb, err := New(circuitBreakerName, Setting{
		FailureThreshold:           1,
		RetryTimeout:               time.Second,
		RetrySuccessThreshold:      2,
		MaxRetryExecutionThreshold: 2,
	})
	require.NoError(t, err)

	cb.status = opened
	cb.nextRetry = time.Now().Add(-time.Second).UnixNano()

	// 1st half-open execution fails: executions=1, retries=0 -> remains half-open.
	_, err = cb.Execute(context.Background(), testFailureAction)
	require.EqualError(t, err, "test error")
	assert.True(t, cb.isHalfOpen())
	assert.Equal(t, uint(1), cb.executions)
	assert.Equal(t, uint(0), cb.retries)

	// 2nd half-open execution succeeds: executions=2 >= MaxRetryExecutionThreshold,
	// retries=1 < RetrySuccessThreshold -> must re-open.
	_, err = cb.Execute(context.Background(), testSuccessAction)
	require.NoError(t, err)
	assert.True(t, cb.isOpen())
	assert.Equal(t, uint(0), cb.executions)
	assert.Equal(t, uint(0), cb.retries)

	// Subsequent execution is rejected immediately.
	called := false
	_, err = cb.Execute(context.Background(), func() (any, error) {
		called = true
		return circuitBreakerName, nil
	})
	require.ErrorIs(t, err, errOpen)
	assert.False(t, called)
}

func TestCircuitBreaker_HalfOpenCapsConcurrentProbes(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		maxProbes uint
		callers   uint
	}{
		"single probe": {maxProbes: 1, callers: 50},
		"two probes":   {maxProbes: 2, callers: 50},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cb, err := New(circuitBreakerName, Setting{
				FailureThreshold:           1,
				RetryTimeout:               time.Second,
				RetrySuccessThreshold:      tt.maxProbes,
				MaxRetryExecutionThreshold: tt.maxProbes,
			})
			require.NoError(t, err)

			cb.status = opened
			cb.nextRetry = time.Now().Add(-time.Second).UnixNano()

			start := make(chan struct{})
			entered := make(chan struct{}, tt.callers)
			rejected := make(chan struct{}, tt.callers)
			release := make(chan struct{})

			var (
				wg            sync.WaitGroup
				releaseOnce   sync.Once
				active        atomic.Uint64
				maxConcurrent atomic.Uint64
				invocations   atomic.Uint64
			)
			unblock := func() {
				releaseOnce.Do(func() {
					close(release)
				})
			}
			defer func() {
				unblock()
				wg.Wait()
			}()

			for range tt.callers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					_, execErr := cb.Execute(context.Background(), func() (any, error) {
						invocations.Add(1)
						cur := active.Add(1)
						for {
							prev := maxConcurrent.Load()
							if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
								break
							}
						}
						entered <- struct{}{}
						<-release
						active.Add(^uint64(0))
						return circuitBreakerName, nil
					})
					if errors.Is(execErr, errOpen) {
						rejected <- struct{}{}
					}
				}()
			}

			close(start)

			timeout := time.NewTimer(5 * time.Second)
			defer timeout.Stop()

			// Wait for the allowed probes to enter and all excess callers to be rejected.
			for range tt.maxProbes {
				select {
				case <-entered:
				case <-timeout.C:
					require.FailNow(t, "timed out waiting for allowed half-open probes to enter")
				}
			}
			for range tt.callers - tt.maxProbes {
				select {
				case <-rejected:
				case <-timeout.C:
					require.FailNow(t, "timed out waiting for excess half-open callers to be rejected")
				}
			}

			unblock()
			wg.Wait()

			assert.Equal(t, uint64(tt.maxProbes), invocations.Load())
			assert.Equal(t, uint64(tt.maxProbes), maxConcurrent.Load())
			assert.True(t, cb.isClosed())
			assert.Equal(t, uint(0), cb.inFlight)
		})
	}
}

func TestCircuitBreaker_ZeroSettingRecovers(t *testing.T) {
	t.Parallel()

	cb, err := New(circuitBreakerName, Setting{})
	require.NoError(t, err)

	_, err = cb.Execute(context.Background(), testFailureAction)
	require.EqualError(t, err, "test error")
	assert.Equal(t, opened, cb.status)

	_, err = cb.Execute(context.Background(), testSuccessAction)
	require.NoError(t, err)
	assert.True(t, cb.isClosed())
	assert.Equal(t, uint(0), cb.inFlight)
}

func TestCircuitBreaker_StaleClosedSuccessDoesNotCloseHalfOpen(t *testing.T) {
	t.Parallel()

	cb, err := New(circuitBreakerName, Setting{
		FailureThreshold:           1,
		RetryTimeout:               10 * time.Millisecond,
		RetrySuccessThreshold:      1,
		MaxRetryExecutionThreshold: 1,
	})
	require.NoError(t, err)

	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)

	go func() {
		_, execErr := cb.Execute(context.Background(), func() (any, error) {
			close(entered)
			<-release
			return circuitBreakerName, nil
		})
		done <- execErr
	}()

	<-entered

	// Open the breaker while the slow closed-state call is still in flight.
	_, err = cb.Execute(context.Background(), testFailureAction)
	require.EqualError(t, err, "test error")
	assert.True(t, cb.isOpen())

	// Wait until the breaker transitions into half-open.
	require.Eventually(t, cb.isHalfOpen, time.Second, time.Millisecond)

	// Completing the stale closed-state success must not close the half-open breaker.
	close(release)
	require.NoError(t, <-done)

	assert.True(t, cb.isHalfOpen())
	assert.Equal(t, uint(0), cb.retries)
	assert.Equal(t, uint(0), cb.executions)

	// A genuine half-open recovery probe closes the breaker.
	_, err = cb.Execute(context.Background(), testSuccessAction)
	require.NoError(t, err)
	assert.True(t, cb.isClosed())
}

func TestCircuitBreaker_HalfOpenPanicChargesAttemptBudget(t *testing.T) {
	t.Parallel()

	t.Run("single attempt budget reopens", func(t *testing.T) {
		t.Parallel()

		cb, err := New(circuitBreakerName, Setting{
			FailureThreshold:           1,
			RetryTimeout:               time.Second,
			RetrySuccessThreshold:      1,
			MaxRetryExecutionThreshold: 1,
		})
		require.NoError(t, err)

		cb.status = opened
		cb.nextRetry = time.Now().Add(-time.Second).UnixNano()

		assert.Panics(t, func() {
			_, _ = cb.Execute(context.Background(), func() (any, error) {
				panic("boom")
			})
		})

		assert.Equal(t, uint(0), cb.inFlight)
		assert.True(t, cb.isOpen())

		called := false
		_, err = cb.Execute(context.Background(), func() (any, error) {
			called = true
			return circuitBreakerName, nil
		})
		require.ErrorIs(t, err, errOpen)
		assert.False(t, called)
	})

	t.Run("multi attempt budget consumes one attempt", func(t *testing.T) {
		t.Parallel()

		cb, err := New(circuitBreakerName, Setting{
			FailureThreshold:           1,
			RetryTimeout:               time.Second,
			RetrySuccessThreshold:      1,
			MaxRetryExecutionThreshold: 2,
		})
		require.NoError(t, err)

		cb.status = opened
		cb.nextRetry = time.Now().Add(-time.Second).UnixNano()

		assert.Panics(t, func() {
			_, _ = cb.Execute(context.Background(), func() (any, error) {
				panic("boom")
			})
		})

		assert.Equal(t, uint(0), cb.inFlight)
		assert.Equal(t, uint(1), cb.executions)
		assert.Equal(t, uint(1), cb.failures)
		assert.True(t, cb.isHalfOpen())

		_, err = cb.Execute(context.Background(), testSuccessAction)
		require.NoError(t, err)
		assert.True(t, cb.isClosed())
	})
}

func BenchmarkCircuitBreaker_Execute(b *testing.B) {
	set := Setting{
		FailureThreshold:           uint(1),
		RetryTimeout:               1 * time.Second,
		RetrySuccessThreshold:      uint(1),
		MaxRetryExecutionThreshold: 1,
	}
	cb, _ := New(circuitBreakerName, set)

	for b.Loop() {
		cb.Execute(context.Background(), testFailureAction) // nolint:errcheck
	}
}

func BenchmarkCircuitBreaker_ExecuteClosed(b *testing.B) {
	set := Setting{
		FailureThreshold:           uint(5),
		RetryTimeout:               1 * time.Second,
		RetrySuccessThreshold:      uint(1),
		MaxRetryExecutionThreshold: 1,
	}
	cb, err := New(circuitBreakerName, set)
	if err != nil {
		b.Fatalf("failed to create circuit breaker: %v", err)
	}
	ctx := context.Background()

	b.ReportAllocs()
	for b.Loop() {
		if _, err := cb.Execute(ctx, testSuccessAction); err != nil {
			b.Fatalf("unexpected execute error: %v", err)
		}
	}
}

func BenchmarkCircuitBreaker_ExecuteClosedParallel(b *testing.B) {
	set := Setting{
		FailureThreshold:           uint(5),
		RetryTimeout:               1 * time.Second,
		RetrySuccessThreshold:      uint(1),
		MaxRetryExecutionThreshold: 1,
	}
	cb, err := New(circuitBreakerName, set)
	if err != nil {
		b.Fatalf("failed to create circuit breaker: %v", err)
	}
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, err := cb.Execute(ctx, testSuccessAction); err != nil {
				b.Errorf("unexpected execute error: %v", err)
				return
			}
		}
	})
}

func testSuccessAction() (any, error) {
	return circuitBreakerName, nil
}

func testFailureAction() (any, error) {
	return "", errors.New("test error")
}
