// Package redis contains the concrete implementation of a cache that supports TTL.
package redis

import (
	"context"
	"errors"
	"time"

	"github.com/beatlabs/patron/cache"
	patronredis "github.com/beatlabs/patron/client/redis"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/attribute"
)

var (
	_              cache.TTLCache = &Cache{}
	redisAttribute                = attribute.String("cache.type", "redis")
)

// Cache encapsulates a Redis-based caching mechanism.
type Cache struct {
	rdb     *redis.Client
	hitOpt  cache.Observer
	missOpt cache.Observer
}

// New creates a cache returns a new Redis client that will be used as the cache store.
func New(opt *redis.Options, useCase string) (*Cache, error) {
	cache.SetupMetricsOnce()
	redisDB, err := patronredis.New(opt)
	if err != nil {
		return nil, err
	}
	useCaseAttr := cache.UseCaseAttribute(useCase)
	return &Cache{
		rdb:     redisDB,
		hitOpt:  cache.NewHitObserver(redisAttribute, useCaseAttr),
		missOpt: cache.NewMissObserver(redisAttribute, useCaseAttr),
	}, nil
}

// Get executes a lookup and returns whether a key exists in the cache along with its value.
func (c *Cache) Get(ctx context.Context, key string) (any, bool, error) {
	res, err := c.rdb.Do(ctx, "get", key).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) { // cache miss
			c.missOpt.Observe(ctx)
			return nil, false, nil
		}
		return nil, false, err
	}
	c.hitOpt.Observe(ctx)
	return res, true, nil
}

// Set registers a key-value pair to the cache.
func (c *Cache) Set(ctx context.Context, key string, value any) error {
	return c.rdb.Do(ctx, "set", key, value).Err()
}

// Purge evicts all keys in the configured Redis database using FLUSHDB.
// Use a dedicated Redis database if other workloads share the same Redis server.
func (c *Cache) Purge(ctx context.Context) error {
	return c.rdb.FlushDB(ctx).Err()
}

// Remove evicts a specific key from the cache.
func (c *Cache) Remove(ctx context.Context, key string) error {
	return c.rdb.Do(ctx, "del", key).Err()
}

// SetTTL registers a key-value pair to the cache, specifying an expiry time.
func (c *Cache) SetTTL(ctx context.Context, key string, value any, ttl time.Duration) error {
	if ttl <= 0 {
		return errors.New("ttl must be positive")
	}
	return c.rdb.Set(ctx, key, value, ttl).Err()
}

// Close closes the underlying Redis client.
func (c *Cache) Close() error {
	return c.rdb.Close()
}
