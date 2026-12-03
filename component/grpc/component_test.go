package grpc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"testing"
	"time"

	"github.com/beatlabs/patron/correlation"
	"github.com/beatlabs/patron/examples"
	"github.com/beatlabs/patron/internal/test"
	patrontrace "github.com/beatlabs/patron/observability/trace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	tracesdk "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/goleak"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
)

const (
	testSuccess      = "success"
	errorRequestName = "ERROR"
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
	_ = os.Setenv("OTEL_BSP_SCHEDULE_DELAY", "100")

	tracePublisher = patrontrace.Setup("test", nil, traceExporter)
}

func TestCreate(t *testing.T) {
	t.Parallel()
	type args struct {
		port int
	}
	tests := map[string]struct {
		args   args
		expErr string
	}{
		testSuccess:    {args: args{port: 60000}},
		"invalid port": {args: args{port: -1}, expErr: "port is invalid: -1"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := New(tt.args.port,
				WithServerOptions(grpc.ConnectionTimeout(1*time.Second)),
				WithReflection())
			if tt.expErr != "" {
				require.EqualError(t, err, tt.expErr)
				assert.Nil(t, got)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.args.port, got.port)
				assert.NotNil(t, got.Server())
			}
		})
	}
}

func freePort(t *testing.T) int {
	t.Helper()

	listenCfg := &net.ListenConfig{}
	lis, err := listenCfg.Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr, ok := lis.Addr().(*net.TCPAddr)
	require.True(t, ok)
	port := addr.Port
	require.NoError(t, lis.Close())

	return port
}

func TestComponent_Run_Unary(t *testing.T) {
	t.Cleanup(func() { traceExporter.Reset() })

	port := freePort(t)
	cmp, err := New(port, WithReflection())
	require.NoError(t, err)
	examples.RegisterGreeterServer(cmp.Server(), &server{})
	ctx, cnl := context.WithCancel(context.Background())
	chDone := make(chan struct{})
	go func() {
		assert.NoError(t, cmp.Run(ctx))
		chDone <- struct{}{}
	}()
	conn, err := grpc.NewClient(fmt.Sprintf("localhost:%d", port), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	c := examples.NewGreeterClient(conn)

	type args struct {
		requestName string
	}
	tests := map[string]struct {
		args   args
		expErr string
	}{
		testSuccess: {args: args{requestName: "TEST"}},
		"error":     {args: args{requestName: errorRequestName}, expErr: "rpc error: code = Unknown desc = ERROR"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Cleanup(func() { traceExporter.Reset() })

			reqCtx := metadata.AppendToOutgoingContext(ctx, correlation.HeaderID, "123")
			r, err := c.SayHello(reqCtx, &examples.HelloRequest{FirstName: tt.args.requestName})

			require.NoError(t, tracePublisher.ForceFlush(ctx))

			if tt.expErr != "" {
				require.EqualError(t, err, tt.expErr)
				assert.Nil(t, r)

				time.Sleep(time.Second)
				spans := traceExporter.GetSpans()
				assert.Len(t, spans, 1)

				expectedSpan := tracetest.SpanStub{
					Name:     "examples.Greeter/SayHello",
					SpanKind: trace.SpanKindServer,
					Status: tracesdk.Status{
						Code:        codes.Error,
						Description: errorRequestName,
					},
				}

				test.AssertSpan(t, expectedSpan, spans[0])
			} else {
				require.NoError(t, err)
				assert.Equal(t, "Hello TEST", r.GetMessage())

				time.Sleep(time.Second)
				spans := traceExporter.GetSpans()
				assert.Len(t, spans, 1)

				expectedSpan := tracetest.SpanStub{
					Name:     "examples.Greeter/SayHello",
					SpanKind: trace.SpanKindServer,
					Status: tracesdk.Status{
						Code: codes.Unset,
					},
				}

				test.AssertSpan(t, expectedSpan, spans[0])
			}
		})
	}
	cnl()
	require.NoError(t, conn.Close())
	<-chDone
}

func TestComponent_Run_Stream(t *testing.T) {
	t.Cleanup(func() { traceExporter.Reset() })

	ctx := context.Background()

	// Metrics monitoring set up
	shutdownProvider, assertCollectMetrics := test.SetupMetrics(ctx, t)
	defer shutdownProvider()

	port := freePort(t)
	cmp, err := New(port, WithReflection())
	require.NoError(t, err)
	examples.RegisterGreeterServer(cmp.Server(), &server{})
	ctx, cnl := context.WithCancel(context.Background())
	chDone := make(chan struct{})
	go func() {
		assert.NoError(t, cmp.Run(ctx))
		chDone <- struct{}{}
	}()

	conn, err := grpc.NewClient(fmt.Sprintf("localhost:%d", port), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	c := examples.NewGreeterClient(conn)

	require.NoError(t, tracePublisher.ForceFlush(ctx))

	type args struct {
		requestName string
	}
	tests := map[string]struct {
		args   args
		expErr string
	}{
		testSuccess: {args: args{requestName: "TEST"}},
		"error":     {args: args{requestName: errorRequestName}, expErr: "rpc error: code = Unknown desc = ERROR"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Cleanup(func() { traceExporter.Reset() })

			reqCtx := metadata.AppendToOutgoingContext(ctx, correlation.HeaderID, "123")
			client, err := c.SayHelloStream(reqCtx, &examples.HelloRequest{FirstName: tt.args.requestName})
			require.NoError(t, err)
			resp, err := client.Recv()

			require.NoError(t, tracePublisher.ForceFlush(ctx))

			if tt.expErr != "" {
				require.EqualError(t, err, tt.expErr)
				assert.Nil(t, resp)

				time.Sleep(time.Second)
				spans := traceExporter.GetSpans()
				assert.Len(t, spans, 1)

				expectedSpan := tracetest.SpanStub{
					Name:     "examples.Greeter/SayHelloStream",
					SpanKind: trace.SpanKindServer,
					Status: tracesdk.Status{
						Code:        codes.Error,
						Description: errorRequestName,
					},
				}

				test.AssertSpan(t, expectedSpan, spans[0])
			} else {
				require.NoError(t, err)
				assert.Equal(t, "Hello TEST", resp.GetMessage())

				time.Sleep(time.Second)
				spans := traceExporter.GetSpans()
				assert.Len(t, spans, 1)

				expectedSpan := tracetest.SpanStub{
					Name:     "examples.Greeter/SayHelloStream",
					SpanKind: trace.SpanKindServer,
					Status: tracesdk.Status{
						Code: codes.Unset,
					},
				}

				test.AssertSpan(t, expectedSpan, spans[0])
			}

			// Metrics
			assertCollectMetrics(1)
			require.NoError(t, client.CloseSend())
		})
	}
	cnl()
	require.NoError(t, conn.Close())
	<-chDone
}

func TestWithShutdownTimeout(t *testing.T) {
	t.Parallel()

	t.Run("default timeout", func(t *testing.T) {
		t.Parallel()
		cmp, err := New(60001)
		require.NoError(t, err)
		assert.Equal(t, defaultShutdownTimeout, cmp.shutdownTimeout)
	})

	t.Run("valid timeout", func(t *testing.T) {
		t.Parallel()
		cmp, err := New(60001, WithShutdownTimeout(5*time.Second))
		require.NoError(t, err)
		assert.Equal(t, 5*time.Second, cmp.shutdownTimeout)
	})

	t.Run("zero timeout", func(t *testing.T) {
		t.Parallel()
		cmp, err := New(60001, WithShutdownTimeout(0))
		require.EqualError(t, err, "shutdown timeout should be a positive number")
		assert.Nil(t, cmp)
	})

	t.Run("negative timeout", func(t *testing.T) {
		t.Parallel()
		cmp, err := New(60001, WithShutdownTimeout(-1*time.Second))
		require.EqualError(t, err, "shutdown timeout should be a positive number")
		assert.Nil(t, cmp)
	})
}

type blockingStreamServer struct {
	examples.UnimplementedGreeterServer
	started chan struct{}
}

func (s *blockingStreamServer) SayHelloStream(_ *examples.HelloRequest, srv examples.Greeter_SayHelloStreamServer) error {
	close(s.started)
	<-srv.Context().Done()
	return srv.Context().Err()
}

func TestComponent_Run_ShutdownTimeoutForcesStop(t *testing.T) {
	t.Cleanup(func() { traceExporter.Reset() })

	port := freePort(t)
	cmp, err := New(port, WithShutdownTimeout(50*time.Millisecond))
	require.NoError(t, err)

	started := make(chan struct{})
	examples.RegisterGreeterServer(cmp.Server(), &blockingStreamServer{started: started})

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() {
		runDone <- cmp.Run(ctx)
	}()

	conn, err := grpc.NewClient(fmt.Sprintf("localhost:%d", port), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	client := examples.NewGreeterClient(conn)
	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()

	stream, err := client.SayHelloStream(streamCtx, &examples.HelloRequest{FirstName: "hang"})
	require.NoError(t, err)

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for stream handler to start")
	}

	cancelAt := time.Now()
	cancel()

	select {
	case err := <-runDone:
		require.NoError(t, err)
		assert.GreaterOrEqual(t, time.Since(cancelAt), 40*time.Millisecond)
	case <-time.After(2 * time.Second):
		t.Fatal("gRPC Run did not exit after shutdown timeout")
	}

	_, err = stream.Recv()
	require.Error(t, err)
}

type server struct {
	examples.UnimplementedGreeterServer
}

func (s *server) SayHello(_ context.Context, in *examples.HelloRequest) (*examples.HelloReply, error) {
	if in.GetFirstName() == errorRequestName {
		return nil, errors.New(errorRequestName)
	}
	return &examples.HelloReply{Message: "Hello " + in.GetFirstName()}, nil
}

func (s *server) SayHelloStream(req *examples.HelloRequest, srv examples.Greeter_SayHelloStreamServer) error {
	if req.GetFirstName() == errorRequestName {
		return errors.New(errorRequestName)
	}

	return srv.Send(&examples.HelloReply{Message: "Hello " + req.GetFirstName()})
}
