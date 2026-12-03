//go:build integration

package redis

import (
	"context"
	"math/rand/v2"
	"testing"
	"time"
	"uuid"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	dsn = "localhost:6379"
)

func TestCache(t *testing.T) {
	db := rand.IntN(63) + 1 //nolint:gosec
	cache, err := New(&redis.Options{Addr: dsn, DB: db}, "test")
	require.NoError(t, err)
	t.Cleanup(func() { _ = cache.Close() })

	prefix := uuid.New().String() + ":"
	key1 := prefix + "key1"
	val1 := "value1"
	key2 := prefix + "key2"
	val2 := "value2"
	key3 := prefix + "key3"
	val3 := "value3"

	ctx := context.Background()

	t.Run("set", func(t *testing.T) {
		require.NoError(t, cache.Set(ctx, key1, val1))
	})

	t.Run("get", func(t *testing.T) {
		got, exists, err := cache.Get(ctx, key1)
		require.NoError(t, err)
		assert.True(t, exists)
		assert.Equal(t, val1, got)
	})

	t.Run("delete", func(t *testing.T) {
		require.NoError(t, cache.Remove(ctx, key1))
		_, exists, err := cache.Get(ctx, key1)
		require.NoError(t, err)
		assert.False(t, exists)
	})

	t.Run("ttl", func(t *testing.T) {
		require.NoError(t, cache.SetTTL(ctx, key1, val1, 200*time.Millisecond))
		got, exists, err := cache.Get(ctx, key1)
		require.NoError(t, err)
		assert.True(t, exists)
		assert.Equal(t, val1, got)
		time.Sleep(300 * time.Millisecond)
		_, exists, err = cache.Get(ctx, key1)
		require.NoError(t, err)
		require.False(t, exists)
	})

	t.Run("purge", func(t *testing.T) {
		require.NoError(t, cache.Set(ctx, key1, val1))
		require.NoError(t, cache.Set(ctx, key2, val2))
		require.NoError(t, cache.Set(ctx, key3, val3))

		require.NoError(t, cache.Purge(ctx))
		_, exists, err := cache.Get(ctx, key1)
		require.NoError(t, err)
		assert.False(t, exists)
		_, exists, err = cache.Get(ctx, key2)
		require.NoError(t, err)
		assert.False(t, exists)
		_, exists, err = cache.Get(ctx, key3)
		require.NoError(t, err)
		assert.False(t, exists)
	})
}
