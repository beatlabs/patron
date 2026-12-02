// Package circuitbreaker provides a circuit breaker pattern implementation.
package circuitbreaker

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"

	patronmetric "github.com/beatlabs/patron/observability/metric"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// OpenError definition for the open state.
type OpenError struct{}

func (oe OpenError) Error() string {
	return "circuit is open"
}

type status int

const (
	packageName     = "circuit-breaker"
	statusAttribute = "status"

	closed status = iota
	opened
)

var (
	tsFuture      = int64(math.MaxInt64)
	errOpen       = new(OpenError)
	openedAttr    = attribute.Int64(statusAttribute, int64(opened))
	closedAttr    = attribute.Int64(statusAttribute, int64(closed))
	statusCounter metric.Int64Counter
)

func init() {
	statusCounter = patronmetric.Int64Counter(packageName, "circuit-breaker.status", "Circuit breaker status counter.", "1")
}

func breakerCounterInc(ctx context.Context, name string, st status) {
	stateAttr := closedAttr
	switch st {
	case opened:
		stateAttr = openedAttr
	case closed:
		stateAttr = closedAttr
	}
	statusCounter.Add(ctx, 1, metric.WithAttributes(stateAttr, attribute.String("name", name)))
}

// Setting definition.
type Setting struct {
	// FailureThreshold for the circuit to open.
	FailureThreshold uint
	// RetryTimeout after which we set the state to half-open and allow a retry.
	RetryTimeout time.Duration
	// RetrySuccessThreshold which returns the state to open.
	RetrySuccessThreshold uint
	// MaxRetryExecutionThreshold which defines how many tries are allowed when the status is half-open.
	MaxRetryExecutionThreshold uint
}

// Action function to execute in circuit breaker.
type Action func() (any, error)

// CircuitBreaker implementation.
type CircuitBreaker struct {
	name string
	set  Setting
	sync.RWMutex
	status     status
	executions uint
	failures   uint
	retries    uint
	inFlight   uint
	generation uint64
	nextRetry  int64
}

// New returns a new instance.
func New(name string, s Setting) (*CircuitBreaker, error) {
	if name == "" {
		return nil, errors.New("name is required")
	}

	if s.MaxRetryExecutionThreshold < s.RetrySuccessThreshold {
		return nil, errors.New("max retry has to be greater than the retry threshold")
	}

	return &CircuitBreaker{
		name:      name,
		set:       s,
		status:    closed,
		nextRetry: tsFuture,
	}, nil
}

func (cb *CircuitBreaker) isHalfOpen() bool {
	cb.RLock()
	defer cb.RUnlock()
	if cb.status == opened && cb.nextRetry <= time.Now().UnixNano() {
		return true
	}
	return false
}

func (cb *CircuitBreaker) isOpen() bool {
	cb.RLock()
	defer cb.RUnlock()
	if cb.status == opened && cb.nextRetry > time.Now().UnixNano() {
		return true
	}
	return false
}

func (cb *CircuitBreaker) isClosed() bool {
	cb.RLock()
	defer cb.RUnlock()
	return cb.status == closed
}

func (cb *CircuitBreaker) allow() (bool, bool, uint64) {
	cb.RLock()
	if cb.status == closed {
		cb.RUnlock()
		return true, false, 0
	}
	if cb.nextRetry > time.Now().UnixNano() {
		cb.RUnlock()
		return false, false, 0
	}
	cb.RUnlock()

	cb.Lock()
	defer cb.Unlock()
	if cb.status == closed {
		return true, false, 0
	}
	if cb.nextRetry > time.Now().UnixNano() {
		return false, false, 0
	}
	if cb.executions+cb.inFlight >= cb.set.MaxRetryExecutionThreshold {
		return false, false, 0
	}
	cb.inFlight++
	return true, true, cb.generation
}

func (cb *CircuitBreaker) releaseHalfOpen(gen uint64) {
	cb.Lock()
	defer cb.Unlock()
	if cb.generation == gen && cb.inFlight > 0 {
		cb.inFlight--
	}
}

// Execute the provided action.
func (cb *CircuitBreaker) Execute(ctx context.Context, act Action) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	allowed, halfOpen, gen := cb.allow()
	if !allowed {
		breakerCounterInc(ctx, cb.name, opened)
		return nil, errOpen
	}

	if halfOpen {
		completed := false
		defer func() {
			if !completed {
				cb.releaseHalfOpen(gen)
			}
		}()

		resp, err := act()
		completed = true
		if err != nil {
			cb.incFailureHalfOpen(ctx, gen)
			return nil, err
		}
		cb.incSuccessHalfOpen(ctx, gen)

		return resp, err
	}

	resp, err := act()
	if err != nil {
		cb.incFailure(ctx)
		return nil, err
	}
	cb.incSuccess(ctx)

	return resp, err
}

func (cb *CircuitBreaker) incFailure(ctx context.Context) {
	cb.Lock()
	defer cb.Unlock()
	cb.incFailureLocked(ctx)
}

func (cb *CircuitBreaker) incFailureHalfOpen(ctx context.Context, gen uint64) {
	cb.Lock()
	defer cb.Unlock()
	if cb.generation != gen {
		return
	}
	if cb.inFlight > 0 {
		cb.inFlight--
	}
	cb.incFailureLocked(ctx)
}

func (cb *CircuitBreaker) incFailureLocked(ctx context.Context) {
	now := time.Now().UnixNano()

	// allow only closed and half open to transition to open
	if cb.status == opened && cb.nextRetry > now {
		return
	}

	if cb.status == closed {
		cb.failures++
		if cb.failures >= cb.set.FailureThreshold {
			cb.transitionToOpen(ctx)
		}
		return
	}

	cb.failures++
	cb.executions++

	if cb.executions >= cb.set.MaxRetryExecutionThreshold {
		cb.transitionToOpen(ctx)
	}
}

func (cb *CircuitBreaker) incSuccess(ctx context.Context) {
	cb.Lock()
	defer cb.Unlock()
	cb.incSuccessLocked(ctx)
}

func (cb *CircuitBreaker) incSuccessHalfOpen(ctx context.Context, gen uint64) {
	cb.Lock()
	defer cb.Unlock()
	if cb.generation != gen {
		return
	}
	if cb.inFlight > 0 {
		cb.inFlight--
	}
	cb.incSuccessLocked(ctx)
}

func (cb *CircuitBreaker) incSuccessLocked(ctx context.Context) {
	now := time.Now().UnixNano()

	// allow only half open in order to transition to closed
	if cb.status != opened || cb.nextRetry > now {
		return
	}

	cb.retries++
	cb.executions++

	if cb.retries >= cb.set.RetrySuccessThreshold {
		cb.transitionToClose(ctx)
		return
	}

	if cb.executions >= cb.set.MaxRetryExecutionThreshold {
		cb.transitionToOpen(ctx)
	}
}

func (cb *CircuitBreaker) transitionToOpen(ctx context.Context) {
	cb.status = opened
	cb.failures = 0
	cb.executions = 0
	cb.retries = 0
	cb.inFlight = 0
	cb.generation++
	cb.nextRetry = time.Now().Add(cb.set.RetryTimeout).UnixNano()
	breakerCounterInc(ctx, cb.name, cb.status)
}

func (cb *CircuitBreaker) transitionToClose(ctx context.Context) {
	cb.status = closed
	cb.failures = 0
	cb.executions = 0
	cb.retries = 0
	cb.inFlight = 0
	cb.generation++
	cb.nextRetry = tsFuture
	breakerCounterInc(ctx, cb.name, cb.status)
}
