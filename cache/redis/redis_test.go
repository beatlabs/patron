package redis

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testRedisAddr = "127.0.0.1:0"

type captureHook struct {
	args []any
}

func (h *captureHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		return next(ctx, network, addr)
	}
}

func (h *captureHook) ProcessHook(_ redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, cmd redis.Cmder) error {
		h.args = append([]any(nil), cmd.Args()...)
		return nil
	}
}

func (h *captureHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func TestCache_Close(t *testing.T) {
	c, err := New(&redis.Options{Addr: testRedisAddr}, "test")
	require.NoError(t, err)
	require.NoError(t, c.Close())

	err = c.Set(context.Background(), "key", "value")
	require.ErrorIs(t, err, redis.ErrClosed)
}

func TestCache_SetTTL(t *testing.T) {
	t.Run("non-positive ttl returns error", func(t *testing.T) {
		c, err := New(&redis.Options{Addr: testRedisAddr}, "test")
		require.NoError(t, err)
		t.Cleanup(func() {
			assert.NoError(t, c.Close())
		})

		require.EqualError(t, c.SetTTL(context.Background(), "key", "value", 0), "ttl must be positive")
		require.EqualError(t, c.SetTTL(context.Background(), "key", "value", -time.Second), "ttl must be positive")
	})

	t.Run("sub-millisecond ttl delegates to go-redis Set", func(t *testing.T) {
		c, err := New(&redis.Options{Addr: testRedisAddr}, "test")
		require.NoError(t, err)
		t.Cleanup(func() {
			assert.NoError(t, c.Close())
		})

		hook := &captureHook{}
		c.rdb.AddHook(hook)

		require.NoError(t, c.SetTTL(context.Background(), "key", "value", 500*time.Microsecond))
		assert.Equal(t, []any{"set", "key", "value", "px", int64(1)}, hook.args)
	})
}

func TestCache_Purge(t *testing.T) {
	c, err := New(&redis.Options{Addr: testRedisAddr}, "test")
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, c.Close())
	})

	hook := &captureHook{}
	c.rdb.AddHook(hook)

	require.NoError(t, c.Purge(context.Background()))
	assert.Equal(t, []any{"flushdb"}, hook.args)
}
