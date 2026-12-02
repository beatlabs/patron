package log

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testLevelInfo  = "info"
	testLevelDebug = "debug"
)

func TestSetup(t *testing.T) {
	t.Run("nil config", func(t *testing.T) {
		err := Setup(nil)
		require.EqualError(t, err, "log config is nil")
	})

	t.Run("JSON", func(t *testing.T) {
		cfg := &Config{
			Attributes: []slog.Attr{},
			IsJSON:     true,
			Level:      testLevelDebug,
		}
		require.NoError(t, Setup(cfg))
		assert.NotNil(t, slog.Default())
	})

	t.Run("Text", func(t *testing.T) {
		cfg := &Config{
			Attributes: []slog.Attr{},
			IsJSON:     false,
			Level:      testLevelDebug,
		}
		require.NoError(t, Setup(cfg))
		assert.NotNil(t, slog.Default())
	})

	t.Run("invalid level does not overwrite existing config", func(t *testing.T) {
		require.NoError(t, Setup(&Config{
			IsJSON: true,
			Level:  testLevelInfo,
		}))

		require.Error(t, Setup(&Config{
			IsJSON: false,
			Level:  "invalid",
		}))

		assert.True(t, Enabled(slog.LevelInfo))
		assert.False(t, Enabled(slog.LevelDebug))
		logCfgMu.Lock()
		assert.Equal(t, testLevelInfo, logCfg.Level)
		assert.True(t, logCfg.IsJSON)
		logCfgMu.Unlock()
	})

	t.Run("stores copy of config", func(t *testing.T) {
		cfg := &Config{
			Attributes: []slog.Attr{slog.String("k", "v")},
			IsJSON:     true,
			Level:      testLevelInfo,
		}
		require.NoError(t, Setup(cfg))

		cfg.Level = "invalid"
		cfg.IsJSON = false
		cfg.Attributes[0] = slog.String("k", "mutated")

		logCfgMu.Lock()
		assert.Equal(t, testLevelInfo, logCfg.Level)
		assert.True(t, logCfg.IsJSON)
		assert.Equal(t, slog.String("k", "v"), logCfg.Attributes[0])
		logCfgMu.Unlock()
	})
}

func TestContext(t *testing.T) {
	l := slog.Default()

	t.Run("with logger", func(t *testing.T) {
		ctx := WithContext(context.Background(), l)
		assert.Equal(t, l, FromContext(ctx))
	})

	t.Run("with nil logger", func(t *testing.T) {
		ctx := WithContext(context.Background(), nil)
		assert.Equal(t, l, FromContext(ctx))
	})
}

func TestSetLevelAndCheckEnable(t *testing.T) {
	require.NoError(t, Setup(&Config{
		Attributes: []slog.Attr{},
		IsJSON:     true,
		Level:      testLevelInfo,
	}))

	assert.True(t, Enabled(slog.LevelInfo))
	assert.False(t, Enabled(slog.LevelDebug))

	require.NoError(t, SetLevel(testLevelDebug))

	assert.True(t, Enabled(slog.LevelDebug))

	require.Error(t, SetLevel("invalid"))
	assert.True(t, Enabled(slog.LevelDebug))
	logCfgMu.Lock()
	assert.Equal(t, testLevelDebug, logCfg.Level)
	logCfgMu.Unlock()
}

func TestSetLevelBeforeSetup(t *testing.T) {
	logCfgMu.Lock()
	prev := logCfg
	logCfg = nil
	logCfgMu.Unlock()
	t.Cleanup(func() {
		logCfgMu.Lock()
		logCfg = prev
		logCfgMu.Unlock()
	})

	require.EqualError(t, SetLevel(testLevelInfo), "logger not configured, call Setup first")
}

func TestSetupAndSetLevelConcurrent(t *testing.T) {
	cfg := &Config{
		Attributes: []slog.Attr{slog.String("service", "test")},
		IsJSON:     true,
		Level:      testLevelInfo,
	}
	require.NoError(t, Setup(cfg))

	var wg sync.WaitGroup
	for range 10 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for range 50 {
				assert.NoError(t, Setup(cfg))
			}
		}()
		go func() {
			defer wg.Done()
			for range 50 {
				assert.NoError(t, SetLevel(testLevelDebug))
				assert.NoError(t, SetLevel(testLevelInfo))
			}
		}()
	}
	wg.Wait()
}

func TestErrorAttr(t *testing.T) {
	err := errors.New("error")
	errAttr := slog.Any("error", err)
	assert.Equal(t, errAttr, ErrorAttr(err))
}

func Benchmark_WithContext(b *testing.B) {
	l := slog.Default()

	for b.Loop() {
		WithContext(context.Background(), l)
	}
}

func Benchmark_FromContext(b *testing.B) {
	ctx := WithContext(context.Background(), slog.Default())

	for b.Loop() {
		FromContext(ctx)
	}
}
