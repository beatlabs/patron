package kafka

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/plugin/kotel"
	"go.opentelemetry.io/otel/codes"
	tracesdk "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

const handlerTestTopic = "TEST_TOPIC"

var errStubProcess = errors.New("PROC ERROR")

type stubProcessor struct {
	errReturn bool
	mux       sync.Mutex
	execs     int
}

func (sp *stubProcessor) Process(_ context.Context, records []*kgo.Record) error {
	sp.mux.Lock()
	sp.execs += len(records)
	sp.mux.Unlock()
	if sp.errReturn {
		return errStubProcess
	}
	return nil
}

func (sp *stubProcessor) GetExecs() int {
	sp.mux.Lock()
	defer sp.mux.Unlock()
	return sp.execs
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

func TestDeduplicateRecords(t *testing.T) {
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

func TestConsumerHandler_ManualCommitAllowsRebalanceOnEmptyAndPartialPolls(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tracer := kotel.NewTracer()
	proc := &stubProcessor{}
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
						Topic: handlerTestTopic,
						Partitions: []kgo.FetchPartition{
							{
								Partition: 0,
								Records: []*kgo.Record{
									{Topic: handlerTestTopic, Partition: 0, Key: []byte("k1"), Value: []byte("v1"), Offset: 0},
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
	proc := &stubProcessor{}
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
								Topic: handlerTestTopic,
								Partitions: []kgo.FetchPartition{
									{
										Partition: 0,
										Records: []*kgo.Record{
											{Topic: handlerTestTopic, Partition: 0, Key: []byte("1"), Value: []byte("v1"), Offset: 0},
											{Topic: handlerTestTopic, Partition: 0, Key: []byte("2"), Value: []byte("v2"), Offset: 1},
											{Topic: handlerTestTopic, Partition: 0, Key: []byte("3"), Value: []byte("v3"), Offset: 2},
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
								Topic: handlerTestTopic,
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
			proc := &stubProcessor{}
			handler := newConsumerHandler(context.Background(), "test", "grp", tracer, proc.Process, ExitStrategy, 10,
				10*time.Millisecond, manualCommit, true)
			defer handler.ticker.Stop()

			records := []*kgo.Record{
				{Topic: handlerTestTopic, Partition: 0, Key: []byte("k1"), Value: []byte("v1.1"), Offset: 0},
				{Topic: handlerTestTopic, Partition: 0, Key: []byte("k1"), Value: []byte("v1.2"), Offset: 1},
				{Topic: handlerTestTopic, Partition: 0, Key: []byte("k2"), Value: []byte("v2.1"), Offset: 2},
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
		proc := &stubProcessor{errReturn: true}

		handler := newConsumerHandler(context.Background(), "test", "grp", tracer, proc.Process, SkipStrategy, 1,
			10*time.Millisecond, false, false)
		defer handler.ticker.Stop()

		handler.recBuf = append(handler.recBuf, &kgo.Record{
			Topic: handlerTestTopic, Partition: 0, Key: []byte("k1"), Value: []byte("v1"), Offset: 0,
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
		proc := &stubProcessor{errReturn: true}

		handler := newConsumerHandler(ctx, "test", "grp", tracer, proc.Process, ExitStrategy, 1,
			10*time.Millisecond, false, false)
		defer handler.ticker.Stop()

		handler.recBuf = append(handler.recBuf, &kgo.Record{
			Topic: handlerTestTopic, Partition: 0, Key: []byte("k1"), Value: []byte("v1"), Offset: 0,
		})

		err := handler.flush(nil)
		require.Error(t, err)

		spans := exp.GetSpans()
		require.Len(t, spans, 1)
		assert.Equal(t, codes.Error, spans[0].Status.Code)
	})

	t.Run("unknown failure strategy ends span with error", func(t *testing.T) {
		t.Parallel()

		tracer, exp := newIsolatedTracer(t)
		proc := &stubProcessor{errReturn: true}

		handler := newConsumerHandler(context.Background(), "test", "grp", tracer, proc.Process, FailStrategy(99), 1,
			10*time.Millisecond, false, false)
		defer handler.ticker.Stop()

		handler.recBuf = append(handler.recBuf, &kgo.Record{
			Topic: handlerTestTopic, Partition: 0, Key: []byte("k1"), Value: []byte("v1"), Offset: 0,
		})

		err := handler.flush(nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unknown failure strategy")

		spans := exp.GetSpans()
		require.Len(t, spans, 1)
		assert.Equal(t, codes.Error, spans[0].Status.Code)
	})

	t.Run("success sets span status ok", func(t *testing.T) {
		t.Parallel()

		tracer, exp := newIsolatedTracer(t)
		proc := &stubProcessor{errReturn: false}

		handler := newConsumerHandler(context.Background(), "test", "grp", tracer, proc.Process, ExitStrategy, 1,
			10*time.Millisecond, false, false)
		defer handler.ticker.Stop()

		handler.recBuf = append(handler.recBuf, &kgo.Record{
			Topic: handlerTestTopic, Partition: 0, Key: []byte("k1"), Value: []byte("v1"), Offset: 0,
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
		proc := &stubProcessor{errReturn: true}
		handler := newConsumerHandler(ctx, "test", "grp", tracer, proc.Process, ExitStrategy, 10,
			time.Second, false, false)
		handler.recBuf = append(handler.recBuf, &kgo.Record{
			Topic: handlerTestTopic, Partition: 0, Key: []byte("k1"), Value: []byte("v1"), Offset: 0,
		})

		err := handler.consume(ctx, &mockKafkaClient{})
		require.ErrorIs(t, err, errStubProcess)
	})

	t.Run("client closed fetch exits consume cleanly", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		tracer := kotel.NewTracer()
		proc := &stubProcessor{}
		handler := newConsumerHandler(ctx, "test", "grp", tracer, proc.Process, ExitStrategy, 10,
			time.Second, true, false)

		cl := &mockKafkaClient{
			pollFunc: func(_ context.Context) kgo.Fetches {
				return kgo.Fetches{
					{
						Topics: []kgo.FetchTopic{
							{
								Topic: handlerTestTopic,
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
		proc := &stubProcessor{errReturn: true}
		handler := newConsumerHandler(ctx, "test", "grp", tracer, proc.Process, ExitStrategy, 1,
			time.Second, true, false)

		cl := &mockKafkaClient{
			pollFunc: func(_ context.Context) kgo.Fetches {
				return kgo.Fetches{
					{
						Topics: []kgo.FetchTopic{
							{
								Topic: handlerTestTopic,
								Partitions: []kgo.FetchPartition{
									{Partition: 0, Err: context.Canceled},
									{Partition: 1, Err: errors.New("broker error")},
									{
										Partition: 2,
										Records: []*kgo.Record{
											{Topic: handlerTestTopic, Partition: 2, Key: []byte("k1"), Value: []byte("v1"), Offset: 0},
										},
									},
									{
										Partition: 3,
										Records: []*kgo.Record{
											{Topic: handlerTestTopic, Partition: 3, Key: []byte("k2"), Value: []byte("v2"), Offset: 0},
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
		require.ErrorIs(t, err, errStubProcess)
		assert.Equal(t, 1, proc.GetExecs())
		assert.Positive(t, cl.getAllowRebalanceCount())
	})

	t.Run("timeout flush error is returned from consume", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		tracer := kotel.NewTracer()
		proc := &stubProcessor{errReturn: true}
		handler := newConsumerHandler(ctx, "test", "grp", tracer, proc.Process, ExitStrategy, 10,
			10*time.Millisecond, true, false)
		handler.recBuf = append(handler.recBuf, &kgo.Record{
			Topic: handlerTestTopic, Partition: 0, Key: []byte("k1"), Value: []byte("v1"), Offset: 0,
		})

		cl := &mockKafkaClient{
			pollFunc: func(pollCtx context.Context) kgo.Fetches {
				<-pollCtx.Done()
				return kgo.Fetches{}
			},
		}

		err := handler.consume(ctx, cl)
		require.ErrorIs(t, err, errStubProcess)
	})
}

func TestConsumerHandler_FlushManualCommitError(t *testing.T) {
	t.Parallel()

	tracer := kotel.NewTracer()
	proc := &stubProcessor{}
	handler := newConsumerHandler(context.Background(), "test", "grp", tracer, proc.Process, ExitStrategy, 10,
		10*time.Millisecond, true, false)
	defer handler.ticker.Stop()

	handler.recBuf = append(handler.recBuf, &kgo.Record{
		Topic: handlerTestTopic, Partition: 0, Key: []byte("k1"), Value: []byte("v1"), Offset: 0,
	})

	commitErr := errors.New("commit failed")
	cl := &mockKafkaClient{commitErr: commitErr}

	err := handler.flush(cl)
	require.ErrorIs(t, err, commitErr)
	assert.Contains(t, err.Error(), "failed to commit records")
	assert.Equal(t, 1, cl.getAllowRebalanceCount())
}
