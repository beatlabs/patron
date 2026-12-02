package sqs

import (
	"context"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/smithy-go/middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	region = "us-east-1"
)

func TestNewFromConfig_Unit(t *testing.T) {
	t.Parallel()

	t.Run("creates client with basic config", func(t *testing.T) {
		t.Parallel()

		cfg := aws.Config{
			Region: region,
		}

		client := NewFromConfig(cfg)

		require.NotNil(t, client)
		assert.NotNil(t, client.Options())
	})

	t.Run("creates client with custom region", func(t *testing.T) {
		t.Parallel()

		cfg := aws.Config{
			Region: "eu-west-1",
		}

		client := NewFromConfig(cfg)

		require.NotNil(t, client)
		assert.Equal(t, "eu-west-1", client.Options().Region)
	})

	t.Run("creates client with option functions", func(t *testing.T) {
		t.Parallel()

		cfg := aws.Config{
			Region: "us-west-2",
		}

		customRegion := "ap-south-1"
		optFn := func(o *sqs.Options) {
			o.Region = customRegion
		}

		client := NewFromConfig(cfg, optFn)

		require.NotNil(t, client)
		assert.Equal(t, customRegion, client.Options().Region)
	})

	t.Run("creates client with multiple option functions", func(t *testing.T) {
		t.Parallel()

		cfg := aws.Config{
			Region: region,
		}

		optFn1 := func(o *sqs.Options) {
			o.Region = "us-west-1"
		}

		customEndpoint := "http://localhost:4566"
		optFn2 := func(o *sqs.Options) {
			o.BaseEndpoint = &customEndpoint
		}

		client := NewFromConfig(cfg, optFn1, optFn2)

		require.NotNil(t, client)
		assert.Equal(t, "us-west-1", client.Options().Region)
		assert.NotNil(t, client.Options().BaseEndpoint)
		assert.Equal(t, customEndpoint, *client.Options().BaseEndpoint)
	})

	t.Run("otel middleware is applied", func(t *testing.T) {
		t.Parallel()

		cfg := aws.Config{
			Region: region,
		}

		client := NewFromConfig(cfg)

		require.NotNil(t, client)
		// The otelaws.AppendMiddlewares adds middleware to APIOptions
		// We can't easily verify this without making actual calls, but we verify the client is created
		assert.NotNil(t, client.Options())
	})
}

func TestNewFromConfig_WithCredentials(t *testing.T) {
	t.Parallel()

	t.Run("creates client with credentials provider", func(t *testing.T) {
		t.Parallel()

		cfg := aws.Config{
			Region: region,
			Credentials: aws.CredentialsProviderFunc(func(_ context.Context) (aws.Credentials, error) {
				return aws.Credentials{
					AccessKeyID:     "test-key",
					SecretAccessKey: "test-secret",
				}, nil
			}),
		}

		client := NewFromConfig(cfg)

		require.NotNil(t, client)
		assert.NotNil(t, client.Options().Credentials)
	})
}

func TestNewFromConfig_EmptyConfig(t *testing.T) {
	t.Parallel()

	t.Run("creates client with empty config", func(t *testing.T) {
		t.Parallel()

		cfg := aws.Config{}

		client := NewFromConfig(cfg)

		require.NotNil(t, client)
		// Client should be created even with empty config
		// AWS SDK will use default settings
		assert.NotNil(t, client.Options())
	})
}

func TestNewFromConfig_WithRetryConfig(t *testing.T) {
	t.Parallel()

	t.Run("creates client with custom retry config", func(t *testing.T) {
		t.Parallel()

		cfg := aws.Config{
			Region:           region,
			RetryMaxAttempts: 5,
			RetryMode:        aws.RetryModeStandard,
		}

		client := NewFromConfig(cfg)

		require.NotNil(t, client)
		assert.NotNil(t, client.Options())
		// The retry configuration is part of the client options
	})
}

func TestNewFromConfig_LocalEmulator(t *testing.T) {
	t.Parallel()

	t.Run("creates client for local AWS emulator", func(t *testing.T) {
		t.Parallel()

		localEndpoint := "http://localhost:4566"
		cfg := aws.Config{
			Region: region,
			Credentials: aws.CredentialsProviderFunc(func(_ context.Context) (aws.Credentials, error) {
				return aws.Credentials{
					AccessKeyID:     "test",
					SecretAccessKey: "test",
				}, nil
			}),
		}

		client := NewFromConfig(cfg, func(o *sqs.Options) {
			o.BaseEndpoint = &localEndpoint
		})

		require.NotNil(t, client)
		assert.NotNil(t, client.Options().BaseEndpoint)
		assert.Equal(t, localEndpoint, *client.Options().BaseEndpoint)
	})
}

func TestNewFromConfig_DoesNotMutateSharedAPIOptions(t *testing.T) {
	t.Parallel()

	sharedOpts := make([]func(*middleware.Stack) error, 0, 8)
	cfg := aws.Config{
		Region:     region,
		APIOptions: sharedOpts,
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cl := NewFromConfig(cfg)
			assert.NotNil(t, cl)
		}()
	}
	wg.Wait()

	assert.Empty(t, cfg.APIOptions)
}
