//go:build integration

package mqtt

import (
	"context"
	"encoding/json"
	"net/url"
	"testing"
	"time"
	"uuid"

	"github.com/beatlabs/patron/internal/test"
	"github.com/beatlabs/patron/observability/trace"
	"github.com/eclipse/paho.golang/autopaho"
	"github.com/eclipse/paho.golang/paho"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

const (
	hiveMQURL = "tcp://localhost:1883"
)

func TestPublish(t *testing.T) {
	// Trace monitoring setup
	exp := tracetest.NewInMemoryExporter()
	tracePublisher := trace.Setup("test", nil, exp)

	ctx, cnl := context.WithCancel(context.Background())
	defer cnl()

	shutdownProvider, assertCollectMetrics := test.SetupMetrics(ctx, t)
	defer shutdownProvider()

	u, err := url.Parse(hiveMQURL)
	require.NoError(t, err)

	var gotPub *paho.Publish
	chDone := make(chan struct{})

	router := paho.NewStandardRouterWithDefault(func(m *paho.Publish) {
		gotPub = m
		chDone <- struct{}{}
	})

	suffix := uuid.New().String()
	topic := "testTopic-" + suffix
	subClientID := "test-subscriber-" + suffix
	pubClientID := "test-publisher-" + suffix

	cmSub, err := createSubscriber(t, u, router, topic, subClientID)
	require.NoError(t, err)

	cfg, err := DefaultConfig([]*url.URL{u}, pubClientID)
	require.NoError(t, err)

	pub, err := New(ctx, cfg)
	require.NoError(t, err)

	payload, err := json.Marshal(struct{ Count uint64 }{Count: 1})
	require.NoError(t, err)

	msg := &paho.Publish{
		QoS:     1,
		Topic:   topic,
		Payload: payload,
	}

	rsp, err := pub.Publish(ctx, msg)
	require.NoError(t, err)
	assert.NotNil(t, rsp)

	require.NoError(t, pub.Disconnect(ctx))

	// Traces
	require.NoError(t, tracePublisher.ForceFlush(context.Background()))

	expected := tracetest.SpanStub{
		Name: "publish",
		Attributes: []attribute.KeyValue{
			attribute.String("topic", topic),
			attribute.String("client", "mqtt"),
		},
	}

	snaps := exp.GetSpans().Snapshots()

	assert.Len(t, snaps, 1)
	assert.Equal(t, expected.Name, snaps[0].Name())
	assert.Equal(t, expected.Attributes, snaps[0].Attributes())

	// Metrics
	_ = assertCollectMetrics(1)

	<-chDone
	require.NoError(t, cmSub.Disconnect(context.Background()))

	msg.PacketID = gotPub.PacketID
	assert.Equal(t, msg, gotPub)
}

func createSubscriber(t *testing.T, u *url.URL, router paho.Router, topic, clientID string) (*autopaho.ConnectionManager, error) {
	cfg := autopaho.ClientConfig{
		BrokerUrls:       []*url.URL{u},
		KeepAlive:        30,
		ReconnectBackoff: autopaho.NewConstantBackoff(5 * time.Second),
		ConnectTimeout:   1 * time.Second,
		ClientConfig: paho.ClientConfig{
			ClientID: clientID,
			Router:   router,
		},
	}

	cm, err := autopaho.NewConnection(context.Background(), cfg)
	if err != nil {
		return nil, err
	}

	err = cm.AwaitConnection(context.Background())
	if err != nil {
		return nil, err
	}

	// Ensure subscription is installed before returning to the test to avoid race with publisher.
	_, err = cm.Subscribe(context.Background(), &paho.Subscribe{
		Subscriptions: []paho.SubscribeOptions{
			{
				Topic: topic,
				QoS:   1,
			},
		},
	})
	require.NoError(t, err)

	return cm, nil
}
