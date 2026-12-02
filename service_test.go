package patron

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/beatlabs/patron/observability"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
)

const (
	serviceTestSuccess = "success"
	serviceName        = "name"
	testServiceName    = "test-service"
)

type testRunComponent struct {
	ran atomic.Bool
	err error
}

func (c *testRunComponent) Run(_ context.Context) error {
	c.ran.Store(true)
	return c.err
}

type componentFunc func(ctx context.Context) error

func (f componentFunc) Run(ctx context.Context) error {
	return f(ctx)
}

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m,
		goleak.IgnoreTopFunction("go.opencensus.io/stats/view.(*worker).start"),
		goleak.IgnoreTopFunction("google.golang.org/grpc/internal/grpcsync.(*CallbackSerializer).run"),
		goleak.IgnoreTopFunction("go.opentelemetry.io/otel/sdk/metric.(*PeriodicReader).run"),
		goleak.IgnoreTopFunction("go.opentelemetry.io/otel/sdk/trace.(*batchSpanProcessor).processQueue"),
	)
}

func TestNew(t *testing.T) {
	httpBuilderAllErrors := "attributes are empty\nprovided WithSIGHUP handler was nil"

	tests := map[string]struct {
		name          string
		fields        []slog.Attr
		sighupHandler func()

		uncompressedPaths []string
		wantErr           string
	}{
		serviceTestSuccess: {
			name:              serviceName,
			fields:            []slog.Attr{slog.String("env", "dev")},
			sighupHandler:     func() { slog.Info("WithSIGHUP received: nothing setup") },
			uncompressedPaths: []string{"/foo", "/bar"},
			wantErr:           "",
		},
		"name missing": {
			wantErr: "name is required",
		},
		"nil inputs steps": {
			name:    serviceName,
			wantErr: httpBuilderAllErrors,
		},
		"error in all builder steps": {
			name:              serviceName,
			uncompressedPaths: []string{},
			wantErr:           httpBuilderAllErrors,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			gotService, gotErr := New(tt.name, "1.0",
				WithLogFields(tt.fields...), WithJSONLogger(), WithSIGHUP(tt.sighupHandler))

			if tt.wantErr != "" {
				require.EqualError(t, gotErr, tt.wantErr)
				assert.Nil(t, gotService)
			} else {
				require.NoError(t, gotErr)
				assert.NotNil(t, gotService)
				assert.IsType(t, &Service{}, gotService)
				assert.NotNil(t, gotService.termSig)
				assert.NotNil(t, gotService.sighupHandler)
			}
		})
	}
}

func TestRunRejectsNilComponentBeforeStartingAny(t *testing.T) {
	t.Parallel()

	service := &Service{
		name:                  testServiceName,
		termSig:               make(chan os.Signal, 1),
		observabilityProvider: &observability.Provider{},
	}
	component := &testRunComponent{}

	err := service.Run(context.Background(), component, nil)

	require.EqualError(t, err, "components are empty or nil")
	assert.False(t, component.ran.Load())
}

func TestRunRejectsEmptyComponents(t *testing.T) {
	t.Parallel()

	service := &Service{
		name:                  testServiceName,
		termSig:               make(chan os.Signal, 1),
		observabilityProvider: &observability.Provider{},
	}

	err := service.Run(context.Background())

	require.EqualError(t, err, "components are empty or nil")
}

func TestRunExecutesComponents(t *testing.T) {
	t.Parallel()

	service := &Service{
		name:                  testServiceName,
		termSig:               make(chan os.Signal, 1),
		observabilityProvider: &observability.Provider{},
	}

	var comp1Ran, comp2Ran, comp2Canceled atomic.Bool
	comp2Started := make(chan struct{})

	comp1 := componentFunc(func(_ context.Context) error {
		<-comp2Started
		comp1Ran.Store(true)
		return nil
	})
	comp2 := componentFunc(func(ctx context.Context) error {
		comp2Ran.Store(true)
		close(comp2Started)
		<-ctx.Done()
		comp2Canceled.Store(true)
		return nil
	})

	err := service.Run(t.Context(), comp1, comp2)

	require.NoError(t, err)
	assert.True(t, comp1Ran.Load())
	assert.True(t, comp2Ran.Load())
	assert.True(t, comp2Canceled.Load())
}

func TestRunAggregatesComponentErrors(t *testing.T) {
	t.Parallel()

	service := &Service{
		name:                  testServiceName,
		termSig:               make(chan os.Signal, 1),
		observabilityProvider: &observability.Provider{},
	}

	errComp1 := errors.New("component 1 failed")
	errComp2 := errors.New("component 2 shutdown failed")
	comp2Started := make(chan struct{})

	comp1 := componentFunc(func(_ context.Context) error {
		<-comp2Started
		return errComp1
	})
	comp2 := componentFunc(func(ctx context.Context) error {
		close(comp2Started)
		<-ctx.Done()
		return errComp2
	})

	err := service.Run(t.Context(), comp1, comp2)

	require.ErrorIs(t, err, errComp1)
	require.ErrorIs(t, err, errComp2)
}

func TestRunSIGHUPInvokesHandlerAndKeepsRunning(t *testing.T) {
	t.Parallel()

	sighupCalled := make(chan struct{}, 2)
	var sighupCount atomic.Int32

	service := &Service{
		name:    testServiceName,
		termSig: make(chan os.Signal, 1),
		sighupHandler: func() {
			sighupCount.Add(1)
			sighupCalled <- struct{}{}
		},
		observabilityProvider: &observability.Provider{},
	}

	started := make(chan struct{})
	var canceled atomic.Bool
	comp := componentFunc(func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		canceled.Store(true)
		return nil
	})

	runErr := make(chan error, 1)
	go func() {
		runErr <- service.Run(t.Context(), comp)
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		require.FailNow(t, "component did not start")
	}

	service.termSig <- syscall.SIGHUP
	select {
	case <-sighupCalled:
	case <-time.After(2 * time.Second):
		require.FailNow(t, "first SIGHUP handler was not invoked")
	}

	select {
	case err := <-runErr:
		require.FailNowf(t, "service exited after SIGHUP", "err=%v", err)
	default:
	}

	service.termSig <- syscall.SIGHUP
	select {
	case <-sighupCalled:
	case <-time.After(2 * time.Second):
		require.FailNow(t, "second SIGHUP handler was not invoked")
	}
	assert.False(t, canceled.Load())

	service.termSig <- syscall.SIGTERM
	select {
	case err := <-runErr:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		require.FailNow(t, "service did not exit after SIGTERM")
	}

	assert.Equal(t, int32(2), sighupCount.Load())
	assert.True(t, canceled.Load())
}

func TestRunSIGTERMShutsDownCleanly(t *testing.T) {
	t.Parallel()

	service := &Service{
		name:                  testServiceName,
		termSig:               make(chan os.Signal, 1),
		observabilityProvider: &observability.Provider{},
	}

	started := make(chan struct{})
	var canceled atomic.Bool
	comp := componentFunc(func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		canceled.Store(true)
		return nil
	})

	runErr := make(chan error, 1)
	go func() {
		runErr <- service.Run(t.Context(), comp)
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		require.FailNow(t, "component did not start")
	}

	service.termSig <- syscall.SIGTERM
	select {
	case err := <-runErr:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		require.FailNow(t, "service did not exit after SIGTERM")
	}

	assert.True(t, canceled.Load())
}

func TestNew_WithJSONLogger_ConfiguresDefaultLogger(t *testing.T) {
	output := captureStderr(t, func() {
		svc, err := New(serviceName, "1.0", WithJSONLogger())
		require.NoError(t, err)
		require.NotNil(t, svc)

		slog.Info("json logger configured")
	})

	var payload map[string]any
	require.NoError(t, json.Unmarshal(output, &payload))
	assert.Equal(t, "json logger configured", payload["msg"])
}

func TestNew_WithLogFields_ConfiguresDefaultLoggerAttributes(t *testing.T) {
	output := captureStderr(t, func() {
		svc, err := New(serviceName, "1.0", WithLogFields(slog.String("env", "dev")))
		require.NoError(t, err)
		require.NotNil(t, svc)

		slog.Info("log fields configured")
	})

	assert.Contains(t, string(output), "env=dev")
	assert.Contains(t, string(output), "msg=\"log fields configured\"")
}

func TestNew_WithJSONLoggerAndLogFields_ConfiguresDefaultLogger(t *testing.T) {
	output := captureStderr(t, func() {
		svc, err := New(serviceName, "1.0", WithJSONLogger(), WithLogFields(slog.String("env", "dev")))
		require.NoError(t, err)
		require.NotNil(t, svc)

		slog.Info("json logger with fields configured")
	})

	var payload map[string]any
	require.NoError(t, json.Unmarshal(output, &payload))
	assert.Equal(t, "json logger with fields configured", payload["msg"])
	assert.Equal(t, "dev", payload["env"])
}

func captureStderr(t *testing.T, fn func()) []byte {
	t.Helper()

	originalStderr := os.Stderr
	originalLogger := slog.Default()
	r, w, err := os.Pipe()
	require.NoError(t, err)
	defer func() {
		os.Stderr = originalStderr
		slog.SetDefault(originalLogger)
	}()

	os.Stderr = w

	fn()
	require.NoError(t, w.Close())

	var buf bytes.Buffer
	_, err = buf.ReadFrom(r)
	require.NoError(t, err)
	require.NoError(t, r.Close())

	return bytes.TrimSpace(buf.Bytes())
}
