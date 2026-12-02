// Package redis provides a client with included tracing capabilities.
package redis

import (
	"errors"

	"github.com/redis/go-redis/extra/redisotel/v9"
	"github.com/redis/go-redis/v9"
)

var (
	instrumentTracing = redisotel.InstrumentTracing
	instrumentMetrics = redisotel.InstrumentMetrics
)

// New returns a new Redis client.
func New(opt *redis.Options) (*redis.Client, error) {
	cl := redis.NewClient(opt)

	if err := instrumentTracing(cl); err != nil {
		return nil, errors.Join(err, cl.Close())
	}
	if err := instrumentMetrics(cl); err != nil {
		return nil, errors.Join(err, cl.Close())
	}

	return cl, nil
}
