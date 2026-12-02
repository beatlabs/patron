//go:build !integration

package kafka

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/beatlabs/patron/correlation"
	patrontrace "github.com/beatlabs/patron/observability/trace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/plugin/kotel"
	"go.opentelemetry.io/otel/codes"
	tracesdk "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.uber.org/goleak"
	"uuid"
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

	opts := []kgo.Opt{}

	proc := mockProcessor{}
	type args struct {
		name         string
		group        string
		brokers      []string
		topics       []string
		p            ProcessorFunc
		fs           FailStrategy
		retries      uint32
		retryWait    time.Duration
		batchSize    uint
		batchTimeout time.Duration
		opts         []kgo.Opt
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{
			name:    "success",
			args:    args{name: "name", group: "grp", brokers: []string{"localhost:9092"}, topics: []string{"topicone"}, p: proc.Process, batchSize: 1, retryWait: 2 * time.Second, batchTimeout: time.Second, fs: ExitStrategy, opts: opts},
			wantErr: false,
		},
		{
			name:    "failed, missing name",
			args:    args{name: "", group: "grp", brokers: []string{"localhost:9092"}, topics: []string{"topicone"}, p: proc.Process, batchSize: 1, batchTimeout: time.Second, fs: ExitStrategy, opts: opts},
			wantErr: true,
		},
		{
			name:    "failed, missing group",
			args:    args{name: "name", group: "", brokers: []string{"localhost:9092"}, topics: []string{"topicone"}, p: proc.Process, batchSize: 1, batchTimeout: time.Second, fs: ExitStrategy, opts: opts},
			wantErr: true,
		},
		{
			name:    "failed, no brokers",
			args:    args{name: "name", group: "grp", brokers: []string{}, topics: []string{"topicone"}, p: proc.Process, batchSize: 1, batchTimeout: time.Second, fs: ExitStrategy, opts: opts},
			wantErr: true,
		},
		{
			name:    "failed, no topics",
			args:    args{name: "name", group: "grp", brokers: []string{"localhost:9092"}, topics: []string{""}, p: proc.Process, batchSize: 1, batchTimeout: time.Second, fs: ExitStrategy, opts: opts},
			wantErr: true,
		},
		{
			name:    "failed, missing processor func",
			args:    args{name: "name", group: "grp", brokers: []string{"localhost:9092"}, topics: []string{"topicone"}, batchSize: 1, batchTimeout: time.Second, p: nil, fs: ExitStrategy, opts: opts},
			wantErr: true,
		},
		{
			name:    "failed, invalid fail strategy",
			args:    args{name: "name", group: "grp", brokers: []string{"localhost:9092"}, topics: []string{"topicone"}, p: proc.Process, batchSize: 1, batchTimeout: time.Second, fs: 2, opts: opts},
			wantErr: true,
		},
		{
			name:    "failed, invalid retry timeout",
			args:    args{name: "name", group: "grp", brokers: []string{"localhost:9092"}, topics: []string{"topicone"}, p: proc.Process, batchSize: 1, batchTimeout: time.Second, retryWait: -2, opts: opts},
			wantErr: true,
		},
		{
			name:    "failed, invalid batch size",
			args:    args{name: "name", group: "grp", brokers: []string{"localhost:9092"}, topics: []string{"topicone"}, p: proc.Process, batchSize: 0, batchTimeout: time.Second, retryWait: 2, opts: opts},
			wantErr: true,
		},
		{
			name:    "failed, invalid batch timeout",
			args:    args{name: "name", group: "grp", brokers: []string{"localhost:9092"}, topics: []string{"topicone"}, p: proc.Process, batchSize: 1, batchTimeout: -2, retryWait: 2, opts: opts},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := New(
				tt.args.name,
				tt.args.group,
				tt.args.brokers,
				tt.args.topics,
				tt.args.p,
				tt.args.opts,
				WithFailureStrategy(tt.args.fs),
				WithRetries(tt.args.retries),
				WithRetryWait(tt.args.retryWait),
				WithBatchSize(tt.args.batchSize),
				WithBatchTimeout(tt.args.batchTimeout),
				WithManualCommit())
			if tt.wantErr {
				require.Error(t, err)
				assert.Nil(t, got)
			} else {
				require.NoError(t, err)
				assert.NotNil(t, got)
			}
		})
	}
}

type mockProcessor struct {
	errReturn bool
	mux       sync.Mutex
	execs     int
}

var errProcess = errors.New("PROC ERROR")

func (mp *mockProcessor) Process(_ context.Context, records []*kgo.Record) error {
	mp.mux.Lock()
	mp.execs += len(records)
	mp.mux.Unlock()
	if mp.errReturn {
		return errProcess
	}
	return nil
}

func (mp *mockProcessor) GetExecs() int {
	mp.mux.Lock()
	defer mp.mux.Unlock()
	return mp.execs
}

func TestConsumerHandler_Flush(t *testing.T) {
	tests := []struct {
		name                      string
		records                   []*kgo.Record
		proc                      *mockProcessor
		failStrategy              FailStrategy
		batchSize                 uint
		batchMessageDeduplication bool
		expectError               bool
		expectedProcessExecutions int
	}{
		{
			name:                      "empty buffer",
			records:                   nil,
			proc:                      &mockProcessor{errReturn: false},
			failStrategy:              ExitStrategy,
			batchSize:                 1,
			expectError:               false,
			expectedProcessExecutions: 0,
		},
		{
			name: "success single message",
			records: []*kgo.Record{
				{Topic: "TEST_TOPIC", Partition: 0, Key: []byte("key"), Value: []byte("value"), Offset: 0},
			},
			proc:                      &mockProcessor{errReturn: false},
			failStrategy:              ExitStrategy,
			batchSize:                 1,
			expectError:               false,
			expectedProcessExecutions: 1,
		},
		{
			name: "success batch",
			records: []*kgo.Record{
				{Topic: "TEST_TOPIC", Partition: 0, Key: []byte("1"), Value: []byte("v1"), Offset: 0},
				{Topic: "TEST_TOPIC", Partition: 0, Key: []byte("2"), Value: []byte("v2"), Offset: 1},
				{Topic: "TEST_TOPIC", Partition: 0, Key: []byte("3"), Value: []byte("v3"), Offset: 2},
			},
			proc:                      &mockProcessor{errReturn: false},
			failStrategy:              ExitStrategy,
			batchSize:                 10,
			expectError:               false,
			expectedProcessExecutions: 3,
		},
		{
			name: "failure exit strategy",
			records: []*kgo.Record{
				{Topic: "TEST_TOPIC", Partition: 0, Key: []byte("key"), Value: []byte("value"), Offset: 0},
			},
			proc:                      &mockProcessor{errReturn: true},
			failStrategy:              ExitStrategy,
			batchSize:                 1,
			expectError:               true,
			expectedProcessExecutions: 1,
		},
		{
			name: "failure skip strategy",
			records: []*kgo.Record{
				{Topic: "TEST_TOPIC", Partition: 0, Key: []byte("key"), Value: []byte("value"), Offset: 0},
			},
			proc:                      &mockProcessor{errReturn: true},
			failStrategy:              SkipStrategy,
			batchSize:                 1,
			expectError:               false,
			expectedProcessExecutions: 1,
		},
		{
			name: "deduplicates messages",
			records: []*kgo.Record{
				{Topic: "TEST_TOPIC", Key: []byte("1"), Value: []byte("v1.1")},
				{Topic: "TEST_TOPIC", Key: []byte("1"), Value: []byte("v1.2")},
				{Topic: "TEST_TOPIC", Key: []byte("2"), Value: []byte("v2.1")},
			},
			proc:                      &mockProcessor{errReturn: false},
			failStrategy:              SkipStrategy,
			batchSize:                 10,
			batchMessageDeduplication: true,
			expectError:               false,
			expectedProcessExecutions: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			tracer := kotel.NewTracer()
			handler := newConsumerHandler(ctx, tt.name, "grp", tracer, tt.proc.Process, tt.failStrategy, tt.batchSize,
				10*time.Millisecond, false, tt.batchMessageDeduplication)

			handler.recBuf = append(handler.recBuf, tt.records...)

			err := handler.flush(nil)

			if tt.expectError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.expectedProcessExecutions, tt.proc.GetExecs())
		})
	}
}

func TestConsumerHandler_FlushWithManualCommit(t *testing.T) {
	ctx := context.Background()
	tracer := kotel.NewTracer()
	proc := &mockProcessor{errReturn: false}

	handler := newConsumerHandler(ctx, "test", "grp", tracer, proc.Process, ExitStrategy, 10,
		10*time.Millisecond, true, false)

	handler.recBuf = append(handler.recBuf, &kgo.Record{
		Topic: "TEST_TOPIC", Partition: 0, Key: []byte("key"), Value: []byte("value"), Offset: 0,
	})

	// With nil client, flush succeeds (client nil guard) but the manualCommit path
	// is verified by checking that processing occurred and the handler flag is set.
	err := handler.flush(nil)
	require.NoError(t, err)
	assert.Equal(t, 1, proc.GetExecs())
	assert.True(t, handler.processedMessages)
	assert.True(t, handler.manualCommit)
}

func TestConsumerHandler_BatchTimeoutFlush(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	tracer := kotel.NewTracer()
	proc := &mockProcessor{errReturn: false}

	handler := newConsumerHandler(ctx, "test", "grp", tracer, proc.Process, ExitStrategy, 100,
		1*time.Millisecond, false, false)

	handler.recBuf = append(handler.recBuf, &kgo.Record{
		Topic: "TEST_TOPIC", Partition: 0, Key: []byte("key"), Value: []byte("value"), Offset: 0,
	})

	time.Sleep(5 * time.Millisecond)

	select {
	case <-handler.ticker.C:
		err := handler.flush(nil)
		require.NoError(t, err)
	case <-time.After(50 * time.Millisecond):
		t.Fatal("ticker did not fire within expected time")
	}

	assert.Equal(t, 1, proc.GetExecs())
	assert.Empty(t, handler.recBuf)

	cancel()
	handler.ticker.Stop()
}

func TestResolveRetryError(t *testing.T) {
	t.Parallel()

	componentErr := errors.New("component error")
	handlerErr := errors.New("handler error")

	tests := map[string]struct {
		componentError error
		handlerError   error
		expected       error
	}{
		"prefers component error": {
			componentError: componentErr,
			handlerError:   handlerErr,
			expected:       componentErr,
		},
		"falls back to handler error": {
			handlerError: handlerErr,
			expected:     handlerErr,
		},
		"returns nil on success": {},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, resolveRetryError(tt.componentError, tt.handlerError), tt.expected)
		})
	}
}

func TestShouldRetryProcessingAttempt(t *testing.T) {
	t.Parallel()

	componentErr := errors.New("component error")
	handlerErr := errors.New("handler error")

	tests := map[string]struct {
		componentError error
		handlerError   error
		current        uint32
		retries        uint32
		expectedErr    error
		expectedRetry  bool
	}{
		"success does not retry": {},
		"retries on component error before budget exhausted": {
			componentError: componentErr,
			current:        0,
			retries:        1,
			expectedErr:    componentErr,
			expectedRetry:  true,
		},
		"retries on handler error before budget exhausted": {
			handlerError:  handlerErr,
			current:       0,
			retries:       1,
			expectedErr:   handlerErr,
			expectedRetry: true,
		},
		"stops retrying when budget exhausted": {
			handlerError:  handlerErr,
			current:       1,
			retries:       1,
			expectedErr:   handlerErr,
			expectedRetry: false,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			retry, err := shouldRetryProcessingAttempt(tt.componentError, tt.handlerError, tt.current, tt.retries)

			assert.ErrorIs(t, err, tt.expectedErr)
			assert.Equal(t, tt.expectedRetry, retry)
		})
	}
}

func TestExecuteFailureStrategy_Unknown(t *testing.T) {
	ctx := context.Background()
	tracer := kotel.NewTracer()
	proc := &mockProcessor{errReturn: false}

	handler := newConsumerHandler(ctx, "test", "grp", tracer, proc.Process, FailStrategy(99), 1,
		10*time.Millisecond, false, false)

	_, sp := tracer.WithProcessSpan(&kgo.Record{Topic: "test"})
	recordSpans := []recordSpan{
		{record: &kgo.Record{Topic: "test", Key: []byte("key"), Value: []byte("value")}, span: sp},
	}

	err := handler.executeFailureStrategy(recordSpans, errors.New("processing error"))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown failure strategy")
}

func TestConsumerErrorsInc(t *testing.T) {
	t.Parallel()

	assert.NotPanics(t, func() {
		consumerErrorsInc(context.Background(), "test-consumer")
	})
}

func Test_getCorrelationID(t *testing.T) {
	t.Parallel()

	t.Run("header found with value", func(t *testing.T) {
		t.Parallel()

		corID := uuid.New().String()
		got := getCorrelationID([]kgo.RecordHeader{
			{
				Key:   correlation.HeaderID,
				Value: []byte(corID),
			},
		})
		assert.Equal(t, corID, got)
	})

	t.Run("header found with empty value", func(t *testing.T) {
		t.Parallel()

		got := getCorrelationID([]kgo.RecordHeader{
			{
				Key:   correlation.HeaderID,
				Value: []byte(""),
			},
		})
		assert.NotEmpty(t, got)
		_, err := uuid.Parse(got)
		assert.NoError(t, err)
	})

	t.Run("header missing entirely", func(t *testing.T) {
		t.Parallel()

		got := getCorrelationID([]kgo.RecordHeader{
			{Key: "some-other-header", Value: []byte("value")},
		})
		assert.NotEmpty(t, got)
		_, err := uuid.Parse(got)
		assert.NoError(t, err)
	})

	t.Run("empty headers slice", func(t *testing.T) {
		t.Parallel()

		got := getCorrelationID(nil)
		assert.NotEmpty(t, got)
		_, err := uuid.Parse(got)
		assert.NoError(t, err)
	})
}

func Test_deduplicateRecords(t *testing.T) {
	t.Parallel()

	t.Run("deduplicates same topic partition key keeping latest", func(t *testing.T) {
		t.Parallel()

		original := []*kgo.Record{
			{Topic: "t1", Partition: 0, Key: []byte("k1"), Value: []byte("v1.1")},
			{Topic: "t1", Partition: 0, Key: []byte("k1"), Value: []byte("v1.2")},
			{Topic: "t1", Partition: 0, Key: []byte("k2"), Value: []byte("v2.1")},
			{Topic: "t1", Partition: 0, Key: []byte("k2"), Value: []byte("v2.2")},
			{Topic: "t1", Partition: 0, Key: []byte("k1"), Value: []byte("v1.3")},
		}

		cleaned := deduplicateRecords(original)

		require.Len(t, cleaned, 2)
		assert.Equal(t, []byte("k2"), cleaned[0].Key)
		assert.Equal(t, []byte("v2.2"), cleaned[0].Value)
		assert.Equal(t, []byte("k1"), cleaned[1].Key)
		assert.Equal(t, []byte("v1.3"), cleaned[1].Value)
	})

	t.Run("preserves nil and empty key records", func(t *testing.T) {
		t.Parallel()

		original := []*kgo.Record{
			{Topic: "t1", Partition: 0, Key: nil, Value: []byte("v1")},
			{Topic: "t1", Partition: 0, Key: nil, Value: []byte("v2")},
			{Topic: "t1", Partition: 0, Key: []byte{}, Value: []byte("v3")},
			{Topic: "t1", Partition: 0, Key: []byte("k1"), Value: []byte("vk1.1")},
			{Topic: "t1", Partition: 0, Key: []byte("k1"), Value: []byte("vk1.2")},
		}

		cleaned := deduplicateRecords(original)

		require.Len(t, cleaned, 4)
		assert.Equal(t, []byte("v1"), cleaned[0].Value)
		assert.Equal(t, []byte("v2"), cleaned[1].Value)
		assert.Equal(t, []byte("v3"), cleaned[2].Value)
		assert.Equal(t, []byte("vk1.2"), cleaned[3].Value)
	})

	t.Run("does not collide keys across topics or partitions", func(t *testing.T) {
		t.Parallel()

		original := []*kgo.Record{
			{Topic: "t1", Partition: 0, Key: []byte("k1"), Value: []byte("t1-p0")},
			{Topic: "t1", Partition: 1, Key: []byte("k1"), Value: []byte("t1-p1")},
			{Topic: "t2", Partition: 0, Key: []byte("k1"), Value: []byte("t2-p0")},
		}

		cleaned := deduplicateRecords(original)

		require.Len(t, cleaned, 3)
		assert.Equal(t, []byte("t1-p0"), cleaned[0].Value)
		assert.Equal(t, []byte("t1-p1"), cleaned[1].Value)
		assert.Equal(t, []byte("t2-p0"), cleaned[2].Value)
	})
}

type mockKafkaClient struct {
	mu               sync.Mutex
	pollFunc         func(ctx context.Context) kgo.Fetches
	commitErr        error
	committedRecords []*kgo.Record
	markedRecords    []*kgo.Record
	allowRebalanceCt int
}

func (m *mockKafkaClient) PollFetches(ctx context.Context) kgo.Fetches {
	if m.pollFunc != nil {
		return m.pollFunc(ctx)
	}
	return nil
}

func (m *mockKafkaClient) CommitRecords(_ context.Context, rs ...*kgo.Record) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.commitErr != nil {
		return m.commitErr
	}
	m.committedRecords = append(m.committedRecords, rs...)
	return nil
}

func (m *mockKafkaClient) MarkCommitRecords(rs ...*kgo.Record) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.markedRecords = append(m.markedRecords, rs...)
}

func (m *mockKafkaClient) AllowRebalance() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.allowRebalanceCt++
}

func (m *mockKafkaClient) getAllowRebalanceCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.allowRebalanceCt
}

func TestConsumerHandler_ManualCommitAllowsRebalanceOnEmptyAndPartialPolls(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tracer := kotel.NewTracer()
	proc := &mockProcessor{}
	handler := newConsumerHandler(ctx, "test", "grp", tracer, proc.Process, ExitStrategy, 10,
		time.Hour, true, false)
	defer handler.ticker.Stop()

	cl := &mockKafkaClient{}

	// Empty poll should still call AllowRebalance.
	cl.pollFunc = func(_ context.Context) kgo.Fetches {
		return kgo.Fetches{}
	}
	closed, err := handler.pollOnce(ctx, cl)
	require.NoError(t, err)
	assert.False(t, closed)
	assert.Equal(t, 1, cl.getAllowRebalanceCount())

	// Partial poll (< batchSize) should also call AllowRebalance.
	cl.pollFunc = func(_ context.Context) kgo.Fetches {
		return kgo.Fetches{
			{
				Topics: []kgo.FetchTopic{
					{
						Topic: "TEST_TOPIC",
						Partitions: []kgo.FetchPartition{
							{
								Partition: 0,
								Records: []*kgo.Record{
									{Topic: "TEST_TOPIC", Partition: 0, Key: []byte("k1"), Value: []byte("v1"), Offset: 0},
								},
							},
						},
					},
				},
			},
		}
	}
	closed, err = handler.pollOnce(ctx, cl)
	require.NoError(t, err)
	assert.False(t, closed)
	assert.Equal(t, 2, cl.getAllowRebalanceCount())
	assert.Equal(t, 0, proc.GetExecs())
}

func TestConsumerHandler_BatchTimeoutBoundsPollFetchesAndFlushes(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tracer := kotel.NewTracer()
	proc := &mockProcessor{}
	handler := newConsumerHandler(ctx, "test", "grp", tracer, proc.Process, ExitStrategy, 10,
		20*time.Millisecond, true, false)

	var pollCalls int
	var secondPollHadDeadline bool

	cl := &mockKafkaClient{
		pollFunc: func(pollCtx context.Context) kgo.Fetches {
			pollCalls++
			switch pollCalls {
			case 1:
				return kgo.Fetches{
					{
						Topics: []kgo.FetchTopic{
							{
								Topic: "TEST_TOPIC",
								Partitions: []kgo.FetchPartition{
									{
										Partition: 0,
										Records: []*kgo.Record{
											{Topic: "TEST_TOPIC", Partition: 0, Key: []byte("1"), Value: []byte("v1"), Offset: 0},
											{Topic: "TEST_TOPIC", Partition: 0, Key: []byte("2"), Value: []byte("v2"), Offset: 1},
											{Topic: "TEST_TOPIC", Partition: 0, Key: []byte("3"), Value: []byte("v3"), Offset: 2},
										},
									},
								},
							},
						},
					},
				}
			case 2:
				_, secondPollHadDeadline = pollCtx.Deadline()
				<-pollCtx.Done()
				return kgo.Fetches{
					{
						Topics: []kgo.FetchTopic{
							{
								Topic: "TEST_TOPIC",
								Partitions: []kgo.FetchPartition{
									{
										Partition: 0,
										Err:       pollCtx.Err(),
									},
								},
							},
						},
					},
				}
			default:
				cancel()
				return kgo.Fetches{}
			}
		},
	}

	err := handler.consume(ctx, cl)
	require.NoError(t, err)
	assert.True(t, secondPollHadDeadline, "PollFetches should be bounded by batchTimeout when records are buffered")
	assert.Equal(t, 3, proc.GetExecs())
	assert.Len(t, cl.committedRecords, 3)
}

func TestConsumerHandler_FlushDedupCommitsOriginalRecords(t *testing.T) {
	t.Parallel()

	for _, manualCommit := range []bool{false, true} {
		name := "auto commit"
		if manualCommit {
			name = "manual commit"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tracer := kotel.NewTracer()
			proc := &mockProcessor{}
			handler := newConsumerHandler(context.Background(), "test", "grp", tracer, proc.Process, ExitStrategy, 10,
				10*time.Millisecond, manualCommit, true)
			defer handler.ticker.Stop()

			records := []*kgo.Record{
				{Topic: "TEST_TOPIC", Partition: 0, Key: []byte("k1"), Value: []byte("v1.1"), Offset: 0},
				{Topic: "TEST_TOPIC", Partition: 0, Key: []byte("k1"), Value: []byte("v1.2"), Offset: 1},
				{Topic: "TEST_TOPIC", Partition: 0, Key: []byte("k2"), Value: []byte("v2.1"), Offset: 2},
			}
			handler.recBuf = append(handler.recBuf, records...)

			cl := &mockKafkaClient{}
			err := handler.flush(cl)
			require.NoError(t, err)

			assert.Equal(t, 2, proc.GetExecs())
			if manualCommit {
				assert.Equal(t, records, cl.committedRecords)
			} else {
				assert.Equal(t, records, cl.markedRecords)
			}
		})
	}
}

func TestConsumerHandler_FlushSpanStatus(t *testing.T) {
	t.Parallel()

	newIsolatedTracer := func(t *testing.T) (*kotel.Tracer, *tracetest.InMemoryExporter) {
		t.Helper()
		exp := tracetest.NewInMemoryExporter()
		tp := tracesdk.NewTracerProvider(tracesdk.WithSyncer(exp))
		t.Cleanup(func() {
			require.NoError(t, tp.Shutdown(context.Background()))
		})
		return kotel.NewTracer(kotel.TracerProvider(tp), kotel.ConsumerGroup("grp")), exp
	}

	t.Run("skip strategy keeps error status and ends span once", func(t *testing.T) {
		t.Parallel()

		tracer, exp := newIsolatedTracer(t)
		proc := &mockProcessor{errReturn: true}

		handler := newConsumerHandler(context.Background(), "test", "grp", tracer, proc.Process, SkipStrategy, 1,
			10*time.Millisecond, false, false)
		defer handler.ticker.Stop()

		handler.recBuf = append(handler.recBuf, &kgo.Record{
			Topic: "TEST_TOPIC", Partition: 0, Key: []byte("k1"), Value: []byte("v1"), Offset: 0,
		})

		err := handler.flush(nil)
		require.NoError(t, err)

		spans := exp.GetSpans()
		require.Len(t, spans, 1)
		assert.Equal(t, codes.Error, spans[0].Status.Code)
	})

	t.Run("canceled context ends span with error", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		tracer, exp := newIsolatedTracer(t)
		proc := &mockProcessor{errReturn: true}

		handler := newConsumerHandler(ctx, "test", "grp", tracer, proc.Process, ExitStrategy, 1,
			10*time.Millisecond, false, false)
		defer handler.ticker.Stop()

		handler.recBuf = append(handler.recBuf, &kgo.Record{
			Topic: "TEST_TOPIC", Partition: 0, Key: []byte("k1"), Value: []byte("v1"), Offset: 0,
		})

		err := handler.flush(nil)
		require.Error(t, err)

		spans := exp.GetSpans()
		require.Len(t, spans, 1)
		assert.Equal(t, codes.Error, spans[0].Status.Code)
	})

	t.Run("success sets span status ok", func(t *testing.T) {
		t.Parallel()

		tracer, exp := newIsolatedTracer(t)
		proc := &mockProcessor{errReturn: false}

		handler := newConsumerHandler(context.Background(), "test", "grp", tracer, proc.Process, ExitStrategy, 1,
			10*time.Millisecond, false, false)
		defer handler.ticker.Stop()

		handler.recBuf = append(handler.recBuf, &kgo.Record{
			Topic: "TEST_TOPIC", Partition: 0, Key: []byte("k1"), Value: []byte("v1"), Offset: 0,
		})

		err := handler.flush(nil)
		require.NoError(t, err)

		spans := exp.GetSpans()
		require.Len(t, spans, 1)
		assert.Equal(t, codes.Ok, spans[0].Status.Code)
	})
}

func TestConsumerHandler_ConsumeEdgeCases(t *testing.T) {
	t.Parallel()

	t.Run("deadline exceeded shutdown propagates flush error", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()

		tracer := kotel.NewTracer()
		proc := &mockProcessor{errReturn: true}
		handler := newConsumerHandler(ctx, "test", "grp", tracer, proc.Process, ExitStrategy, 10,
			time.Second, false, false)
		handler.recBuf = append(handler.recBuf, &kgo.Record{
			Topic: "TEST_TOPIC", Partition: 0, Key: []byte("k1"), Value: []byte("v1"), Offset: 0,
		})

		err := handler.consume(ctx, &mockKafkaClient{})
		require.ErrorIs(t, err, errProcess)
	})

	t.Run("client closed fetch exits consume cleanly", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		tracer := kotel.NewTracer()
		proc := &mockProcessor{}
		handler := newConsumerHandler(ctx, "test", "grp", tracer, proc.Process, ExitStrategy, 10,
			time.Second, true, false)

		cl := &mockKafkaClient{
			pollFunc: func(_ context.Context) kgo.Fetches {
				return kgo.Fetches{
					{
						Topics: []kgo.FetchTopic{
							{
								Topic: "TEST_TOPIC",
								Partitions: []kgo.FetchPartition{
									{Partition: 0, Err: kgo.ErrClientClosed},
								},
							},
						},
					},
				}
			},
		}

		err := handler.consume(ctx, cl)
		require.NoError(t, err)
	})

	t.Run("fetch errors and batch flush error stop remaining partitions", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		tracer := kotel.NewTracer()
		proc := &mockProcessor{errReturn: true}
		handler := newConsumerHandler(ctx, "test", "grp", tracer, proc.Process, ExitStrategy, 1,
			time.Second, true, false)

		cl := &mockKafkaClient{
			pollFunc: func(_ context.Context) kgo.Fetches {
				return kgo.Fetches{
					{
						Topics: []kgo.FetchTopic{
							{
								Topic: "TEST_TOPIC",
								Partitions: []kgo.FetchPartition{
									{Partition: 0, Err: context.Canceled},
									{Partition: 1, Err: errors.New("broker error")},
									{
										Partition: 2,
										Records: []*kgo.Record{
											{Topic: "TEST_TOPIC", Partition: 2, Key: []byte("k1"), Value: []byte("v1"), Offset: 0},
										},
									},
									{
										Partition: 3,
										Records: []*kgo.Record{
											{Topic: "TEST_TOPIC", Partition: 3, Key: []byte("k2"), Value: []byte("v2"), Offset: 0},
										},
									},
								},
							},
						},
					},
				}
			},
		}

		err := handler.consume(ctx, cl)
		require.ErrorIs(t, err, errProcess)
		assert.Equal(t, 1, proc.GetExecs())
		assert.Positive(t, cl.getAllowRebalanceCount())
	})

	t.Run("timeout flush error is returned from consume", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		tracer := kotel.NewTracer()
		proc := &mockProcessor{errReturn: true}
		handler := newConsumerHandler(ctx, "test", "grp", tracer, proc.Process, ExitStrategy, 10,
			10*time.Millisecond, true, false)
		handler.recBuf = append(handler.recBuf, &kgo.Record{
			Topic: "TEST_TOPIC", Partition: 0, Key: []byte("k1"), Value: []byte("v1"), Offset: 0,
		})

		cl := &mockKafkaClient{
			pollFunc: func(pollCtx context.Context) kgo.Fetches {
				<-pollCtx.Done()
				return kgo.Fetches{}
			},
		}

		err := handler.consume(ctx, cl)
		require.ErrorIs(t, err, errProcess)
	})
}

func TestConsumerHandler_FlushManualCommitError(t *testing.T) {
	t.Parallel()

	tracer := kotel.NewTracer()
	proc := &mockProcessor{}
	handler := newConsumerHandler(context.Background(), "test", "grp", tracer, proc.Process, ExitStrategy, 10,
		10*time.Millisecond, true, false)
	defer handler.ticker.Stop()

	handler.recBuf = append(handler.recBuf, &kgo.Record{
		Topic: "TEST_TOPIC", Partition: 0, Key: []byte("k1"), Value: []byte("v1"), Offset: 0,
	})

	commitErr := errors.New("commit failed")
	cl := &mockKafkaClient{commitErr: commitErr}

	err := handler.flush(cl)
	require.ErrorIs(t, err, commitErr)
	assert.Contains(t, err.Error(), "failed to commit records")
	assert.Equal(t, 1, cl.getAllowRebalanceCount())
}
