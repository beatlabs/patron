package kafka

import (
	"context"
	"testing"
	"time"

	"github.com/beatlabs/patron/correlation"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
)

const (
	testTopic             = "test-topic"
	testUnreachableBroker = "localhost:19092"
)

func TestNew(t *testing.T) {
	t.Parallel()

	t.Run("nil brokers", func(t *testing.T) {
		t.Parallel()
		got, err := New(nil)
		require.EqualError(t, err, "brokers are empty or have an empty value")
		require.Nil(t, got)
	})

	t.Run("empty brokers", func(t *testing.T) {
		t.Parallel()
		got, err := New([]string{})
		require.EqualError(t, err, "brokers are empty or have an empty value")
		require.Nil(t, got)
	})

	t.Run("empty value", func(t *testing.T) {
		t.Parallel()
		got, err := New([]string{""})
		require.EqualError(t, err, "brokers are empty or have an empty value")
		require.Nil(t, got)
	})

	t.Run("success", func(t *testing.T) {
		t.Parallel()
		got, err := New([]string{"localhost:9092"})
		require.NoError(t, err)
		require.NotNil(t, got)
		got.Close()
	})

	t.Run("success with kafka options", func(t *testing.T) {
		t.Parallel()
		got, err := New([]string{"localhost:9092"}, WithKafkaOptions(kgo.ClientID("patron-test")))
		require.NoError(t, err)
		require.NotNil(t, got)
		got.Close()
	})
}

func TestWithKafkaOptions(t *testing.T) {
	t.Parallel()

	optOne := kgo.ClientID("patron-test")
	optTwo := kgo.RequiredAcks(kgo.AllISRAcks())
	cfg := config{}

	WithKafkaOptions(optOne, optTwo)(&cfg)

	require.Len(t, cfg.kgoOpts, 2)
	assert.IsType(t, optOne, cfg.kgoOpts[0])
	assert.IsType(t, optTwo, cfg.kgoOpts[1])
}

func TestSendAsync_Failure(t *testing.T) {
	t.Parallel()

	p, err := New([]string{testUnreachableBroker})
	require.NoError(t, err)
	p.client.Close()

	chErr := make(chan error, 1)
	rec := &kgo.Record{Topic: testTopic, Value: []byte("test")}
	p.SendAsync(context.Background(), rec, chErr)

	select {
	case err := <-chErr:
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to send message")
	case <-time.After(5 * time.Second):
		t.Fatal("expected error on chErr but timed out")
	}
}

func TestSend_Validation(t *testing.T) {
	t.Parallel()

	t.Run("empty records returns error", func(t *testing.T) {
		t.Parallel()

		p := &Producer{}

		_, err := p.Send(context.Background())

		require.EqualError(t, err, "records are empty or nil")
	})

	t.Run("nil records returns error", func(t *testing.T) {
		t.Parallel()

		p := &Producer{}

		_, err := p.Send(context.Background(), []*kgo.Record{}...)

		require.EqualError(t, err, "records are empty or nil")
	})

	t.Run("nil record element returns error without mutating earlier records", func(t *testing.T) {
		t.Parallel()

		p := &Producer{}
		validRec := &kgo.Record{Topic: testTopic, Value: []byte("test")}

		_, err := p.Send(context.Background(), validRec, nil)

		require.EqualError(t, err, "record is nil")
		assert.Empty(t, validRec.Headers)
	})
}

func TestSendAsync_NilRecordAndChannelGuards(t *testing.T) {
	t.Parallel()

	t.Run("nil record sends error when channel is ready", func(t *testing.T) {
		t.Parallel()

		p := &Producer{}
		chErr := make(chan error, 1)

		p.SendAsync(context.Background(), nil, chErr)

		select {
		case err := <-chErr:
			require.EqualError(t, err, "record is nil")
		case <-time.After(time.Second):
			t.Fatal("expected error on chErr")
		}
	})

	t.Run("nil record with nil channel does not panic", func(t *testing.T) {
		t.Parallel()

		p := &Producer{}
		assert.NotPanics(t, func() {
			p.SendAsync(context.Background(), nil, nil)
		})
	})

	t.Run("nil record with unbuffered channel and canceled ctx does not block", func(t *testing.T) {
		t.Parallel()

		p := &Producer{}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		chErr := make(chan error)

		done := make(chan struct{})
		go func() {
			p.SendAsync(ctx, nil, chErr)
			close(done)
		}()

		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("SendAsync blocked on unbuffered chErr with canceled context")
		}
	})

	t.Run("produce failure with nil channel does not block", func(t *testing.T) {
		t.Parallel()

		p, err := New([]string{testUnreachableBroker})
		require.NoError(t, err)
		p.client.Close()

		assert.NotPanics(t, func() {
			p.SendAsync(context.Background(), &kgo.Record{Topic: testTopic, Value: []byte("test")}, nil)
		})
	})

	t.Run("produce failure with unbuffered channel and canceled ctx does not block", func(t *testing.T) {
		t.Parallel()

		p, err := New([]string{testUnreachableBroker})
		require.NoError(t, err)
		p.client.Close()

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		chErr := make(chan error)

		done := make(chan struct{})
		go func() {
			p.SendAsync(ctx, &kgo.Record{Topic: testTopic, Value: []byte("test")}, chErr)
			close(done)
		}()

		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("SendAsync blocked on unbuffered chErr with canceled context")
		}
	})
}

func TestClose_FlushTimeout(t *testing.T) {
	t.Parallel()

	p, err := New([]string{"127.0.0.1:19092"})
	require.NoError(t, err)
	p.flushTimeout = 50 * time.Millisecond

	p.SendAsync(context.Background(), &kgo.Record{Topic: testTopic, Value: []byte("test")}, nil)

	done := make(chan struct{})
	go func() {
		p.Close()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Close hung instead of respecting flush timeout")
	}
}

func TestClose_DefaultFlushTimeout(t *testing.T) {
	t.Parallel()

	p, err := New([]string{testUnreachableBroker})
	require.NoError(t, err)
	p.flushTimeout = 0

	assert.NotPanics(t, func() {
		p.Close()
	})
}

func TestInjectCorrelationHeader(t *testing.T) {
	t.Parallel()

	t.Run("injects correlation ID", func(t *testing.T) {
		t.Parallel()

		ctx := correlation.ContextWithID(context.Background(), "123")
		rec := &kgo.Record{Topic: "topic"}

		injectCorrelationHeader(ctx, rec)

		require.Len(t, rec.Headers, 1)
		assert.Equal(t, correlation.HeaderID, rec.Headers[0].Key)
		assert.Equal(t, "123", string(rec.Headers[0].Value))
	})

	t.Run("handles nil headers", func(t *testing.T) {
		t.Parallel()

		ctx := correlation.ContextWithID(context.Background(), "test-123")
		rec := &kgo.Record{
			Topic:   "test",
			Headers: nil,
		}

		injectCorrelationHeader(ctx, rec)

		require.Len(t, rec.Headers, 1)
		assert.Equal(t, correlation.HeaderID, rec.Headers[0].Key)
		assert.Equal(t, "test-123", string(rec.Headers[0].Value))
	})

	t.Run("preserves existing headers", func(t *testing.T) {
		t.Parallel()

		ctx := correlation.ContextWithID(context.Background(), "test-456")
		rec := &kgo.Record{
			Topic: "test",
			Headers: []kgo.RecordHeader{
				{Key: "existing", Value: []byte("header")},
			},
		}

		injectCorrelationHeader(ctx, rec)

		require.Len(t, rec.Headers, 2)
		assert.Equal(t, "existing", rec.Headers[0].Key)
		assert.Equal(t, "header", string(rec.Headers[0].Value))
		assert.Equal(t, correlation.HeaderID, rec.Headers[1].Key)
		assert.Equal(t, "test-456", string(rec.Headers[1].Value))
	})
}

func TestTopicAttribute(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		topic    string
		expected string
	}{
		"simple topic":       {topic: testTopic, expected: testTopic},
		"dotted topic":       {topic: "test.topic.name", expected: "test.topic.name"},
		"empty topic":        {topic: "", expected: ""},
		"special characters": {topic: "test_topic-123", expected: "test_topic-123"},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			attr := topicAttribute(tt.topic)

			assert.Equal(t, "topic", string(attr.Key))
			assert.Equal(t, tt.expected, attr.Value.AsString())
		})
	}
}

func TestPublishCountAdd(t *testing.T) {
	t.Parallel()

	t.Run("does not panic with valid context", func(t *testing.T) {
		t.Parallel()

		assert.NotPanics(t, func() {
			publishCountAdd(context.Background(), topicAttribute(testTopic))
		})
	})

	t.Run("does not panic with cancelled context", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		assert.NotPanics(t, func() {
			publishCountAdd(ctx, topicAttribute(testTopic))
		})
	})
}

func TestDeliveryTypeConstants(t *testing.T) {
	t.Parallel()

	t.Run("sync delivery type", func(t *testing.T) {
		t.Parallel()

		assert.Equal(t, "sync", deliveryTypeSync)
		assert.Equal(t, "delivery", string(deliveryTypeSyncAttr.Key))
		assert.Equal(t, "sync", deliveryTypeSyncAttr.Value.AsString())
	})

	t.Run("async delivery type", func(t *testing.T) {
		t.Parallel()

		assert.Equal(t, "async", deliveryTypeAsync)
		assert.Equal(t, "delivery", string(deliveryTypeAsyncAttr.Key))
		assert.Equal(t, "async", deliveryTypeAsyncAttr.Value.AsString())
	})
}
