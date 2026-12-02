package sqs

import (
	"context"
	"errors"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/beatlabs/patron/correlation"
	"github.com/beatlabs/patron/internal/test"
	patrontrace "github.com/beatlabs/patron/observability/trace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metricsdk "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	tracesdk "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.uber.org/goleak"
)

const (
	sqsComponentTestSuccess = "success"
	componentName           = "name"
)

var (
	tracePublisher *tracesdk.TracerProvider
	traceExporter  = tracetest.NewInMemoryExporter()
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m,
		goleak.IgnoreTopFunction("go.opencensus.io/stats/view.(*worker).start"),
		goleak.IgnoreTopFunction("google.golang.org/grpc/internal/grpcsync.(*CallbackSerializer).run"),
		goleak.IgnoreTopFunction("go.opentelemetry.io/otel/sdk/metric.(*PeriodicReader).run"),
		goleak.IgnoreTopFunction("go.opentelemetry.io/otel/sdk/trace.(*batchSpanProcessor).processQueue"),
	)
}

func init() {
	if err := os.Setenv("OTEL_BSP_SCHEDULE_DELAY", "100"); err != nil {
		panic(err)
	}

	tracePublisher = patrontrace.Setup("test", nil, traceExporter)
}

func TestNew(t *testing.T) {
	t.Parallel()
	sp := stubProcessor{t: t}

	type args struct {
		name      string
		queueName string
		sqsAPI    API
		proc      ProcessorFunc
		oo        []OptionFunc
	}
	tests := map[string]struct {
		args        args
		expectedErr string
	}{
		sqsComponentTestSuccess: {
			args: args{
				name:      componentName,
				queueName: queueName,
				sqsAPI:    &stubSQSAPI{},
				proc:      sp.process,
				oo:        []OptionFunc{WithRetries(5)},
			},
		},
		"missing name": {
			args: args{
				name:      "",
				queueName: queueName,
				sqsAPI:    &stubSQSAPI{},
				proc:      sp.process,
				oo:        []OptionFunc{WithRetries(5)},
			},
			expectedErr: "component name is empty",
		},
		"missing queue name": {
			args: args{
				name:      componentName,
				queueName: "",
				sqsAPI:    &stubSQSAPI{},
				proc:      sp.process,
				oo:        []OptionFunc{WithRetries(5)},
			},
			expectedErr: "queue name is empty",
		},
		"missing queue URL": {
			args: args{
				name:      componentName,
				queueName: queueName,
				sqsAPI: &stubSQSAPI{
					getQueueUrlWithContextErr: errors.New("QUEUE URL ERROR"),
				},
				proc: sp.process,
				oo:   []OptionFunc{WithRetries(5)},
			},
			expectedErr: "failed to get queue URL: QUEUE URL ERROR",
		},
		"missing queue SQS API": {
			args: args{
				name:      componentName,
				queueName: queueName,
				sqsAPI:    nil,
				proc:      sp.process,
				oo:        []OptionFunc{WithRetries(5)},
			},
			expectedErr: "SQS API is nil",
		},
		"missing process function": {
			args: args{
				name:      componentName,
				queueName: queueName,
				sqsAPI:    &stubSQSAPI{},
				proc:      nil,
				oo:        []OptionFunc{WithRetries(5)},
			},
			expectedErr: "process function is nil",
		},
		"retry option fails": {
			args: args{
				name:      componentName,
				queueName: queueName,
				sqsAPI:    &stubSQSAPI{},
				proc:      sp.process,
				oo:        []OptionFunc{WithRetryWait(-1 * time.Second)},
			},
			expectedErr: "retry wait time should be a positive number",
		},
		"success queue owner": {
			args: args{
				name:      componentName,
				queueName: queueName,
				sqsAPI:    &stubSQSAPI{},
				proc:      sp.process,
				oo:        []OptionFunc{WithQueueOwner("10201020")},
			},
		},
		"queue owner fails": {
			args: args{
				name:      componentName,
				queueName: queueName,
				sqsAPI:    &stubSQSAPI{},
				proc:      sp.process,
				oo:        []OptionFunc{WithQueueOwner("")},
			},
			expectedErr: "queue owner should not be empty",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := New(tt.args.name, tt.args.queueName, tt.args.sqsAPI, tt.args.proc, tt.args.oo...)

			if tt.expectedErr != "" {
				require.EqualError(t, err, tt.expectedErr)
				assert.Nil(t, got)
			} else {
				require.NoError(t, err)
				assert.NotNil(t, got)
			}
		})
	}
}

func TestGetAttributeFloat64(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		attrs       map[string]string
		key         string
		expected    float64
		expectedErr string
	}{
		sqsComponentTestSuccess: {
			attrs: map[string]string{
				sqsAttributeApproximateNumberOfMessages: "12",
			},
			key:      sqsAttributeApproximateNumberOfMessages,
			expected: 12,
		},
		"missing key defaults to zero": {
			attrs:    map[string]string{},
			key:      sqsAttributeApproximateNumberOfMessagesDelayed,
			expected: 0,
		},
		"empty value defaults to zero": {
			attrs: map[string]string{
				sqsAttributeApproximateNumberOfMessagesDelayed: "   ",
			},
			key:      sqsAttributeApproximateNumberOfMessagesDelayed,
			expected: 0,
		},
		"invalid value returns error": {
			attrs: map[string]string{
				sqsAttributeApproximateNumberOfMessagesNotVisible: "oops",
			},
			key:         sqsAttributeApproximateNumberOfMessagesNotVisible,
			expectedErr: "could not convert oops to float64",
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := getAttributeFloat64(tt.attrs, tt.key)

			if tt.expectedErr != "" {
				require.ErrorContains(t, err, tt.expectedErr)
				return
			}

			require.NoError(t, err)
			assert.InDelta(t, tt.expected, got, 0)
		})
	}
}

func TestComponent_Run_Success(t *testing.T) {
	t.Cleanup(func() { traceExporter.Reset() })

	sp := stubProcessor{t: t}

	sqsAPI := newStubSQSAPI()
	sqsAPI.succeededMessage = createMessage(nil, "1")
	sqsAPI.failedMessage = createMessage(nil, "2")

	cmp, err := New(componentName, queueName, sqsAPI, sp.process, WithQueueStatsInterval(10*time.Millisecond))
	require.NoError(t, err)
	ctx, cnl := context.WithCancel(context.Background())
	wg := sync.WaitGroup{}
	wg.Add(1)

	go func() {
		assert.NoError(t, cmp.Run(ctx))
		wg.Done()
	}()

	time.Sleep(1 * time.Second)
	cnl()
	wg.Wait()

	require.NoError(t, tracePublisher.ForceFlush(context.Background()))

	expectedSuc := createStubSpan("sqs-consumer", "")
	expectedFail := createStubSpan("sqs-consumer", "failed to ACK message")

	got := traceExporter.GetSpans()

	assert.Len(t, got, 2)
	test.AssertSpan(t, expectedSuc, got[0])
	test.AssertSpan(t, expectedFail, got[1])
}

func TestComponent_RunEvenIfStatsFail_Success(t *testing.T) {
	t.Cleanup(func() { traceExporter.Reset() })

	sp := stubProcessor{t: t}

	sqsAPI := newStubSQSAPI()
	sqsAPI.succeededMessage = createMessage(nil, "1")
	sqsAPI.failedMessage = createMessage(nil, "2")
	sqsAPI.getQueueAttributesWithContextErr = errors.New("STATS FAIL")

	cmp, err := New(componentName, queueName, sqsAPI, sp.process, WithQueueStatsInterval(10*time.Millisecond))
	require.NoError(t, err)
	ctx, cnl := context.WithCancel(context.Background())
	wg := sync.WaitGroup{}
	wg.Add(1)

	go func() {
		_ = cmp.Run(ctx)
		wg.Done()
	}()

	time.Sleep(1 * time.Second)
	cnl()
	wg.Wait()

	require.NoError(t, tracePublisher.ForceFlush(context.Background()))

	expectedSuc := createStubSpan("sqs-consumer", "")
	expectedFail := createStubSpan("sqs-consumer", "failed to ACK message")

	got := traceExporter.GetSpans()

	assert.Len(t, got, 2, "expected 2 spans, got %d", len(got))
	test.AssertSpan(t, expectedSuc, got[0])
	test.AssertSpan(t, expectedFail, got[1])
}

func TestComponent_Run_Error(t *testing.T) {
	t.Cleanup(func() { traceExporter.Reset() })

	sp := stubProcessor{t: t}

	sqsAPI := stubSQSAPI{
		receiveMessageWithContextErr: errors.New("FAILED FETCH"),
		succeededMessage:             createMessage(nil, "1"),
		failedMessage:                createMessage(nil, "2"),
	}
	cmp, err := New(componentName, queueName, sqsAPI, sp.process, WithRetries(2), WithRetryWait(10*time.Millisecond))
	require.NoError(t, err)
	ctx, cnl := context.WithCancel(context.Background())
	wg := sync.WaitGroup{}
	wg.Add(1)

	go func() {
		assert.Error(t, cmp.Run(ctx))
		wg.Done()
	}()

	time.Sleep(1 * time.Second)
	cnl()
	wg.Wait()
}

func TestComponent_Run_WithRetriesZero(t *testing.T) {
	t.Cleanup(func() { traceExporter.Reset() })

	sp := stubProcessor{t: t}
	receiveErr := errors.New("FAILED FETCH")
	var attempts atomic.Int32

	sqsAPI := &countingErrorSQSAPI{
		receiveErr: receiveErr,
		attempts:   &attempts,
	}

	cmp, err := New(componentName, queueName, sqsAPI, sp.process, WithRetries(0), WithRetryWait(10*time.Second))
	require.NoError(t, err)

	start := time.Now()
	err = cmp.Run(context.Background())
	require.ErrorIs(t, err, receiveErr)
	assert.Equal(t, int32(1), attempts.Load())
	assert.Less(t, time.Since(start), time.Second)
}

type countingErrorSQSAPI struct {
	stubSQSAPI
	receiveErr error
	attempts   *atomic.Int32
}

func (s *countingErrorSQSAPI) ReceiveMessage(_ context.Context, _ *sqs.ReceiveMessageInput, _ ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error) {
	s.attempts.Add(1)
	return nil, s.receiveErr
}

type stubProcessor struct {
	t *testing.T
}

func (sp stubProcessor) process(_ context.Context, b Batch) {
	_, err := b.ACK()
	require.NoError(sp.t, err)
}

func TestCreateBatch_IsolatesMessageContextsAndSpans(t *testing.T) {
	t.Cleanup(func() { traceExporter.Reset() })

	cmp := &Component{
		queue: queue{name: queueName, url: "http://localhost/queue"},
		api:   newStubSQSAPI(),
	}

	output := &sqs.ReceiveMessageOutput{
		Messages: []types.Message{
			{
				MessageId: aws.String("msg-1"),
				MessageAttributes: map[string]types.MessageAttributeValue{
					correlation.HeaderID: {DataType: aws.String("String"), StringValue: aws.String("cor-1")},
				},
			},
			{
				MessageId: aws.String("msg-2"),
				MessageAttributes: map[string]types.MessageAttributeValue{
					correlation.HeaderID: {DataType: aws.String("String"), StringValue: aws.String("cor-2")},
				},
			},
		},
	}

	btc := cmp.createBatch(context.Background(), output)
	require.Len(t, btc.Messages(), 2)

	msg1 := btc.Messages()[0]
	msg2 := btc.Messages()[1]

	assert.Equal(t, "cor-1", correlation.IDFromContext(msg1.Context()))
	assert.Equal(t, "cor-2", correlation.IDFromContext(msg2.Context()))

	// End spans via NACK so they are exported.
	msg1.NACK()
	msg2.NACK()

	require.NoError(t, tracePublisher.ForceFlush(context.Background()))
	spans := traceExporter.GetSpans()
	require.Len(t, spans, 2)

	// Message 2's span must NOT be a child of Message 1's span.
	assert.False(t, spans[0].Parent.IsValid())
	assert.False(t, spans[1].Parent.IsValid())
	assert.NotEqual(t, spans[0].SpanContext.TraceID(), spans[1].SpanContext.TraceID())
}

func TestObserverMessageAge_UsesMilliseconds(t *testing.T) {
	ctx := context.Background()
	reader := metricsdk.NewManualReader()
	provider := metricsdk.NewMeterProvider(metricsdk.WithReader(reader))
	t.Cleanup(func() {
		require.NoError(t, provider.Shutdown(ctx))
	})

	gauge, err := provider.Meter(packageName).Float64Gauge("sqs.message.age")
	require.NoError(t, err)

	// Swap only the local gauge without mutating the global OTel MeterProvider,
	// so package-level delegating instruments remain unbound for integration tests.
	origGauge := messageAgeGauge
	messageAgeGauge = gauge
	t.Cleanup(func() { messageAgeGauge = origGauge })

	sent := time.Now().UTC().Add(-5 * time.Second).UnixMilli()
	observerMessageAge(ctx, queueName, map[string]string{
		sqsAttributeSentTimestamp: strconv.FormatInt(sent, 10),
	})

	rm := &metricdata.ResourceMetrics{}
	require.NoError(t, reader.Collect(ctx, rm))

	var recorded float64
	found := false
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name == "sqs.message.age" {
				g, ok := m.Data.(metricdata.Gauge[float64])
				require.True(t, ok)
				require.Len(t, g.DataPoints, 1)
				recorded = g.DataPoints[0].Value
				found = true
			}
		}
	}
	require.True(t, found, "expected sqs.message.age metric to be recorded")
	assert.GreaterOrEqual(t, recorded, 4.0)
	assert.Less(t, recorded, 60.0)
}
