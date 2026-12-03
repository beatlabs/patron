//go:build integration

package kafka

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"
	"uuid"

	"github.com/beatlabs/patron/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.uber.org/goleak"
)

func uniqueTopic() string {
	return "clientTopic-" + uuid.New().String()
}

var brokers = []string{"127.0.0.1:9092"}

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m,
		goleak.IgnoreTopFunction("go.opencensus.io/stats/view.(*worker).start"),
		goleak.IgnoreTopFunction("google.golang.org/grpc/internal/grpcsync.(*CallbackSerializer).run"),
		goleak.IgnoreTopFunction("go.opentelemetry.io/otel/sdk/metric.(*PeriodicReader).run"),
		goleak.IgnoreTopFunction("go.opentelemetry.io/otel/sdk/trace.(*batchSpanProcessor).processQueue"),
	)
}

func TestNewProducer_Success(t *testing.T) {
	host, err := os.Hostname()
	require.NoError(t, err)

	p, err := New(brokers, WithKafkaOptions(kgo.ClientID(fmt.Sprintf("%s-%s", host, "test-producer")), kgo.RequiredAcks(kgo.AllISRAcks())))
	require.NoError(t, err)
	assert.NotNil(t, p)
	p.Close()
}

func TestProducer_SendAsync_Close(t *testing.T) {
	topic := uniqueTopic()
	require.NoError(t, createTopics(t, brokers[0], topic))

	ctx := context.Background()

	shutdownProvider, assertCollectMetrics := test.SetupMetrics(ctx, t)
	defer shutdownProvider()

	p, err := New(brokers, WithKafkaOptions(kgo.DisableIdempotentWrite()))
	require.NoError(t, err)
	assert.NotNil(t, p)
	msg := &kgo.Record{
		Topic:   topic,
		Value:   []byte("TEST"),
		Headers: []kgo.RecordHeader{{Key: "123", Value: []byte("123")}},
	}
	chErr := make(chan error, 1)
	p.SendAsync(context.Background(), msg, chErr)
	p.Close()

	select {
	case err := <-chErr:
		require.NoError(t, err)
	default:
	}

	// Metrics — kotel handles tracing; we only assert our custom publish count metric.
	_ = assertCollectMetrics(1)
}

func TestProducer_Send_Close(t *testing.T) {
	topic := uniqueTopic()
	require.NoError(t, createTopics(t, brokers[0], topic))

	p, err := New(brokers, WithKafkaOptions(kgo.RequiredAcks(kgo.AllISRAcks())))
	require.NoError(t, err)
	assert.NotNil(t, p)

	msg := &kgo.Record{
		Topic: topic,
		Value: []byte("TEST"),
	}
	produced, err := p.Send(context.Background(), msg)
	require.NoError(t, err)
	require.Len(t, produced, 1)
	assert.GreaterOrEqual(t, produced[0].Partition, int32(0))
	assert.GreaterOrEqual(t, produced[0].Offset, int64(0))
	p.Close()
}

func TestProducer_Send_Failure(t *testing.T) {
	p, err := New(brokers, WithKafkaOptions(kgo.RequiredAcks(kgo.AllISRAcks())))
	require.NoError(t, err)
	assert.NotNil(t, p)
	defer p.Close()

	p.client.Close()

	msg := &kgo.Record{
		Topic: uniqueTopic(),
		Value: []byte("TEST"),
	}
	produced, err := p.Send(context.Background(), msg)
	require.Error(t, err)
	assert.Empty(t, produced)
}

func TestProducer_SendBatch_Close(t *testing.T) {
	topic := uniqueTopic()
	require.NoError(t, createTopics(t, brokers[0], topic))

	p, err := New(brokers, WithKafkaOptions(kgo.RequiredAcks(kgo.AllISRAcks())))
	require.NoError(t, err)
	assert.NotNil(t, p)

	msg1 := &kgo.Record{
		Topic: topic,
		Value: []byte("TEST1"),
	}
	msg2 := &kgo.Record{
		Topic: topic,
		Value: []byte("TEST2"),
	}
	produced, err := p.Send(context.Background(), msg1, msg2)
	require.NoError(t, err)
	require.Len(t, produced, 2)
	p.Close()
}

func createTopics(t *testing.T, broker string, topics ...string) error {
	t.Helper()

	cl, err := kgo.NewClient(kgo.SeedBrokers(broker))
	if err != nil {
		return err
	}
	defer cl.Close()

	adm := kadm.NewClient(cl)

	resp, err := adm.CreateTopics(context.Background(), 1, 1, nil, topics...)
	if err != nil {
		return err
	}
	for _, topic := range resp {
		if topic.Err != nil {
			return fmt.Errorf("failed to create topic %s: %w", topic.Topic, topic.Err)
		}
	}

	t.Cleanup(func() {
		cleanupClient, err := kgo.NewClient(kgo.SeedBrokers(broker))
		if err != nil {
			return
		}
		defer cleanupClient.Close()

		_, _ = kadm.NewClient(cleanupClient).DeleteTopics(context.Background(), topics...)
	})

	deadline := time.Now().Add(10 * time.Second)
	for {
		meta, err := adm.Metadata(context.Background(), topics...)
		if err == nil && topicsReady(meta.Topics, topics) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for topics %v metadata to become ready", topics)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func topicsReady(listed kadm.TopicDetails, topics []string) bool {
	for _, topic := range topics {
		detail, ok := listed[topic]
		if !ok || detail.Err != nil || len(detail.Partitions) == 0 {
			return false
		}
		for _, p := range detail.Partitions {
			if p.Err != nil || p.Leader < 0 {
				return false
			}
		}
	}
	return true
}
