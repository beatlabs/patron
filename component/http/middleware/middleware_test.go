package middleware

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	httpcache "github.com/beatlabs/patron/component/http/cache"
	"github.com/beatlabs/patron/correlation"
	"github.com/beatlabs/patron/encoding"
	"github.com/beatlabs/patron/observability/trace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"golang.org/x/time/rate"
)

const (
	internalServerError     = "Internal Server Error\n"
	middlewareEmptyTestCase = "empty"
)

type stubAuthenticator struct {
	success bool
	err     error
}

func (mo stubAuthenticator) Authenticate(_ *http.Request) (bool, error) {
	if mo.err != nil {
		return false, mo.err
	}
	return mo.success, nil
}

// A middleware generator that tags resp for assertions.
func tagMiddleware(tag string) Func {
	return func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(tag))
			// next
			h.ServeHTTP(w, r)
		})
	}
}

// Panic middleware to test recovery middleware.
func panicMiddleware(v any) Func {
	return func(_ http.Handler) http.Handler {
		return http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
			panic(v)
		})
	}
}

func getMockLimiter(allow bool) *rate.Limiter {
	if allow {
		return rate.NewLimiter(1, 1)
	}
	return rate.NewLimiter(1, 0)
}

func TestMiddlewareChain(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	})

	r, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "/test", nil)
	require.NoError(t, err)

	t1 := tagMiddleware("t1\n")
	t2 := tagMiddleware("t2\n")
	t3 := tagMiddleware("t3\n")

	type args struct {
		next http.Handler
		mws  []Func
	}
	tests := []struct {
		name         string
		args         args
		expectedCode int
		expectedBody string
	}{
		{"middleware 1,2,3 and finish", args{next: handler, mws: []Func{t1, t2, t3}}, 202, "t1\nt2\nt3\n"},
		{"middleware 1,2 and finish", args{next: handler, mws: []Func{t1, t2}}, 202, "t1\nt2\n"},
		{"no middleware and finish", args{next: handler, mws: []Func{}}, 202, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rc := httptest.NewRecorder()
			rw := newResponseWriter(rc, true, nil)
			tt.args.next = Chain(tt.args.next, tt.args.mws...)
			tt.args.next.ServeHTTP(rw, r)
			assert.Equal(t, tt.expectedCode, rw.Status())
			assert.Equal(t, tt.expectedBody, rc.Body.String())
		})
	}
}

func TestMiddlewares(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	})

	r, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "/test", nil)
	require.NoError(t, err)

	loggingTracingMiddleware, err := NewLoggingTracing("/index", StatusCodeLoggerHandler{})
	require.NoError(t, err)
	rateLimitingWithLimitMiddleware, err := NewRateLimiting(getMockLimiter(true))
	require.NoError(t, err)
	rateLimitingWithoutLimitMiddlware, err := NewRateLimiting(getMockLimiter(false))
	require.NoError(t, err)

	type args struct {
		next http.Handler
		mws  []Func
	}

	tests := []struct {
		name         string
		args         args
		expectedCode int
		expectedBody string
	}{
		{"auth middleware success", args{next: handler, mws: []Func{NewAuth(&stubAuthenticator{success: true})}}, 202, ""},
		{"auth middleware false", args{next: handler, mws: []Func{NewAuth(&stubAuthenticator{success: false})}}, 401, "Unauthorized\n"},
		{"auth middleware error", args{next: handler, mws: []Func{NewAuth(&stubAuthenticator{err: errors.New("auth error")})}}, 500, internalServerError},
		{"tracing middleware", args{next: handler, mws: []Func{loggingTracingMiddleware}}, 202, ""},
		{"rate limiting middleware", args{next: handler, mws: []Func{rateLimitingWithLimitMiddleware}}, 202, ""},
		{"rate limiting middleware error", args{next: handler, mws: []Func{rateLimitingWithoutLimitMiddlware}}, 429, "Requests greater than limit\n"},
		{"recovery middleware from panic 1", args{next: handler, mws: []Func{NewRecovery(), panicMiddleware("error")}}, 500, internalServerError},
		{"recovery middleware from panic 2", args{next: handler, mws: []Func{NewRecovery(), panicMiddleware(errors.New("error"))}}, 500, internalServerError},
		{"recovery middleware from panic 3", args{next: handler, mws: []Func{NewRecovery(), panicMiddleware(-1)}}, 500, internalServerError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rc := httptest.NewRecorder()
			rw := newResponseWriter(rc, true, nil)
			tt.args.next = Chain(tt.args.next, tt.args.mws...)
			tt.args.next.ServeHTTP(rw, r)
			assert.Equal(t, tt.expectedCode, rw.Status())
			assert.Equal(t, tt.expectedBody, rc.Body.String())
		})
	}
}

func TestNewLoggingTracing(t *testing.T) {
	type args struct {
		path             string
		statusCodeLogger StatusCodeLoggerHandler
	}
	tests := map[string]struct {
		args        args
		expectedErr string
	}{
		"empty path should return error":          {args: args{path: "", statusCodeLogger: StatusCodeLoggerHandler{}}, expectedErr: "path cannot be empty"},
		"valid path should succeed without error": {args: args{path: "/path", statusCodeLogger: StatusCodeLoggerHandler{}}, expectedErr: ""},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			loggingTracingMiddleware, err := NewLoggingTracing(tt.args.path, tt.args.statusCodeLogger)
			if tt.expectedErr != "" {
				require.EqualError(t, err, tt.expectedErr)
				assert.Nil(t, loggingTracingMiddleware)
			} else {
				require.NoError(t, err)
				assert.NotNil(t, loggingTracingMiddleware)
			}
		})
	}
}

// TestSpanLogError tests whether an HTTP handler with a tracing middleware adds a log event in case of we return an error.
func TestSpanLogError(t *testing.T) {
	// Setup tracing
	exp := tracetest.NewInMemoryExporter()
	tracePublisher := trace.Setup("test", nil, exp)

	successHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	errorHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, err := w.Write([]byte("foo"))
		assert.NoError(t, err)
	})

	r, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "/test", nil)
	require.NoError(t, err)

	type args struct {
		next http.Handler
		mws  []Func
	}
	loggingTracingMiddleware, err := NewLoggingTracing("/index", StatusCodeLoggerHandler{})
	require.NoError(t, err)

	tests := []struct {
		name         string
		args         args
		expectedCode int
		expectedBody string
	}{
		{
			"tracing middleware - error",
			args{next: errorHandler, mws: []Func{loggingTracingMiddleware}},
			http.StatusInternalServerError, "foo",
		},
		{
			"tracing middleware - success",
			args{next: successHandler, mws: []Func{loggingTracingMiddleware}},
			http.StatusOK, "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer exp.Reset()

			rc := httptest.NewRecorder()
			rw := newResponseWriter(rc, true, nil)
			tt.args.next = Chain(tt.args.next, tt.args.mws...)
			tt.args.next.ServeHTTP(rw, r)
			assert.Equal(t, tt.expectedCode, rw.Status())
			assert.Equal(t, tt.expectedBody, rc.Body.String())

			require.NoError(t, tracePublisher.ForceFlush(context.Background()))

			snaps := exp.GetSpans().Snapshots()
			assert.Len(t, snaps, 1)
		})
	}
}

func TestResponseWriter(t *testing.T) {
	rc := httptest.NewRecorder()
	rw := newResponseWriter(rc, true, nil)

	_, err := rw.Write([]byte("test"))
	require.NoError(t, err)
	rw.WriteHeader(http.StatusAccepted)

	assert.Equal(t, http.StatusAccepted, rw.status, "status expected 202 but got %d", rw.status)
	assert.Len(t, rw.Header(), 1, "Header count expected to be 1")
	assert.True(t, rw.statusHeaderWritten, "expected to be true")
	assert.Equal(t, "test", rc.Body.String(), "body expected to be test but was %s", rc.Body.String())
}

func TestResponseWriterPayloadCapture(t *testing.T) {
	t.Run("does not capture when disabled", func(t *testing.T) {
		rc := httptest.NewRecorder()
		rw := newResponseWriter(rc, false, nil)
		_, err := rw.Write([]byte("hello world"))
		require.NoError(t, err)
		assert.Equal(t, "hello world", rc.Body.String())
		assert.Empty(t, rw.responsePayload.Bytes())
	})

	t.Run("does not capture when status does not match predicate", func(t *testing.T) {
		scl, err := NewStatusCodeLoggerHandler("500")
		require.NoError(t, err)
		rc := httptest.NewRecorder()
		rw := newResponseWriter(rc, true, scl.shouldLog)
		rw.WriteHeader(http.StatusOK)
		_, err = rw.Write([]byte("ok body"))
		require.NoError(t, err)
		assert.Equal(t, "ok body", rc.Body.String())
		assert.Empty(t, rw.responsePayload.Bytes())
	})

	t.Run("captures and caps payload at maxResponsePayloadBytes when status matches", func(t *testing.T) {
		scl, err := NewStatusCodeLoggerHandler("500")
		require.NoError(t, err)
		rc := httptest.NewRecorder()
		rw := newResponseWriter(rc, true, scl.shouldLog)
		rw.WriteHeader(http.StatusInternalServerError)

		largeBody := bytes.Repeat([]byte("a"), maxResponsePayloadBytes+1024)
		n, err := rw.Write(largeBody)
		require.NoError(t, err)
		assert.Equal(t, len(largeBody), n)
		// Second write after buffer is already full must still pass through without growing payload.
		n2, err := rw.Write([]byte("more"))
		require.NoError(t, err)
		assert.Equal(t, 4, n2)
		assert.Equal(t, len(largeBody)+4, rc.Body.Len())
		assert.Equal(t, maxResponsePayloadBytes, rw.responsePayload.Len())
	})
}

func TestNewCompressionMiddleware(t *testing.T) {
	type args struct {
		deflateLevel int
	}
	tests := map[string]struct {
		args                  args
		compressionTypeHeader string
		expectedErr           string
	}{
		"less than min level should return error":               {args: args{deflateLevel: -3}, expectedErr: "invalid compression level -3: want value in range [-2, 9]"},
		"greater than max level should return error":            {args: args{deflateLevel: 10}, expectedErr: "invalid compression level 10: want value in range [-2, 9]"},
		"deflate - level in range should succeed without error": {args: args{deflateLevel: 1}, compressionTypeHeader: deflateHeader, expectedErr: ""},
		"gzip - level in range should succeed without error":    {args: args{deflateLevel: 1}, compressionTypeHeader: gzipHeader, expectedErr: ""},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			compressionMiddleware, err := NewCompression(tt.args.deflateLevel)
			if tt.expectedErr != "" {
				require.EqualError(t, err, tt.expectedErr)
				assert.Nil(t, compressionMiddleware)
				return
			}

			handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Add("Content-Length", "123")
				w.WriteHeader(http.StatusAccepted)
				_, _ = w.Write([]byte("hello"))
			})
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "/test", nil)
			require.NoError(t, err)

			req.Header.Set("Accept-Encoding", tt.compressionTypeHeader)

			rc := httptest.NewRecorder()
			compressionMiddleware(handler).ServeHTTP(rc, req)
			actual := rc.Header().Get("Content-Encoding")
			assert.Equal(t, tt.compressionTypeHeader, actual)
			assert.Equal(t, encoding.AcceptEncodingHeader, rc.Header().Get("Vary"))

			cl := rc.Header().Get("Content-Length")
			assert.Empty(t, cl)
		})
	}
}

func TestNewCompressionMiddlewareServer(t *testing.T) {
	compressionMiddleware, err := NewCompression(8)
	require.NoError(t, err)

	tests := []struct {
		cm               Func
		status           int
		acceptEncoding   string
		expectedEncoding string
	}{
		{
			status:           200,
			acceptEncoding:   gzipHeader,
			expectedEncoding: gzipHeader,
			cm:               compressionMiddleware,
		},
		{
			status:           201,
			acceptEncoding:   gzipHeader,
			expectedEncoding: gzipHeader,
			cm:               compressionMiddleware,
		},
		{
			status:           204,
			acceptEncoding:   gzipHeader,
			expectedEncoding: "",
			cm:               compressionMiddleware,
		},
		{
			status:           304,
			acceptEncoding:   gzipHeader,
			expectedEncoding: "",
			cm:               compressionMiddleware,
		},
		{
			status:           404,
			acceptEncoding:   gzipHeader,
			expectedEncoding: gzipHeader,
			cm:               compressionMiddleware,
		},
		{
			status:           200,
			acceptEncoding:   deflateHeader,
			expectedEncoding: deflateHeader,
			cm:               compressionMiddleware,
		},
		{
			status:           201,
			acceptEncoding:   deflateHeader,
			expectedEncoding: deflateHeader,
			cm:               compressionMiddleware,
		},
		{
			status:           204,
			acceptEncoding:   deflateHeader,
			expectedEncoding: "",
			cm:               compressionMiddleware,
		},
		{
			status:           304,
			acceptEncoding:   deflateHeader,
			expectedEncoding: "",
			cm:               compressionMiddleware,
		},
		{
			status:           404,
			acceptEncoding:   deflateHeader,
			expectedEncoding: deflateHeader,
			cm:               compressionMiddleware,
		},
	}

	for _, tt := range tests {
		t.Run(fmt.Sprintf("%d - %s", tt.status, tt.expectedEncoding), func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				if bodyAllowedForStatus(tt.status) {
					_, _ = w.Write([]byte("hello"))
				}
			})

			compressionMiddleware := tt.cm
			assert.NotNil(t, compressionMiddleware)
			s := httptest.NewServer(compressionMiddleware(handler))
			defer s.Close()

			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, s.URL, nil)
			require.NoError(t, err)
			req.Header.Set("Accept-Encoding", tt.acceptEncoding)

			resp, err := s.Client().Do(req)
			require.NoError(t, err)
			assert.Equal(t, tt.expectedEncoding, resp.Header.Get("Content-Encoding"))
			require.NoError(t, resp.Body.Close())
		})
	}
}

func TestNewCompressionMiddleware_Ignore(t *testing.T) {
	var ceh string // accept-encoding, content type

	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte("hello"))
	})
	middleware, err := NewCompression(8, "/metrics")
	require.NoError(t, err)
	require.NotNil(t, middleware)

	// check if the route actually ignored
	req1, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "/metrics", nil)
	require.NoError(t, err)
	req1.Header.Set("Accept-Encoding", gzipHeader)

	rc1 := httptest.NewRecorder()
	middleware(handler).ServeHTTP(rc1, req1)

	ceh = rc1.Header().Get("Content-Encoding")
	assert.NotNil(t, ceh)
	assert.Empty(t, ceh)

	// check if other routes remains untouched
	req2, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "/alive", nil)
	require.NoError(t, err)
	req2.Header.Set("Accept-Encoding", gzipHeader)

	rc2 := httptest.NewRecorder()
	middleware(handler).ServeHTTP(rc2, req2)

	ceh = rc2.Header().Get("Content-Encoding")
	assert.NotNil(t, ceh)
	assert.Equal(t, gzipHeader, ceh)
}

func TestNewCompressionMiddleware_Headers(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("hello"))
	})
	middleware, err := NewCompression(8, "/metrics")
	require.NoError(t, err)

	tests := map[string]struct {
		cm               Func
		statusCode       int
		encodingExpected string
		varyExpected     string
	}{
		gzipHeader:            {cm: middleware, statusCode: http.StatusOK, encodingExpected: gzipHeader, varyExpected: encoding.AcceptEncodingHeader},
		deflateHeader:         {cm: middleware, statusCode: http.StatusOK, encodingExpected: deflateHeader, varyExpected: encoding.AcceptEncodingHeader},
		"gzip, *":             {cm: middleware, statusCode: http.StatusOK, encodingExpected: gzipHeader, varyExpected: encoding.AcceptEncodingHeader},
		"deflate, *":          {cm: middleware, statusCode: http.StatusOK, encodingExpected: deflateHeader, varyExpected: encoding.AcceptEncodingHeader},
		"invalid, gzip, *":    {cm: middleware, statusCode: http.StatusOK, encodingExpected: gzipHeader, varyExpected: encoding.AcceptEncodingHeader},
		"invalid, deflate, *": {cm: middleware, statusCode: http.StatusOK, encodingExpected: deflateHeader, varyExpected: encoding.AcceptEncodingHeader},
		"invalid":             {cm: middleware, statusCode: http.StatusOK, encodingExpected: identityHeader},
		"br":                  {cm: middleware, statusCode: http.StatusOK, encodingExpected: identityHeader},
		"zstd":                {cm: middleware, statusCode: http.StatusOK, encodingExpected: identityHeader},
		"gzip;q=0":            {cm: middleware, statusCode: http.StatusOK, encodingExpected: identityHeader},
		"identity;q=0":        {cm: middleware, statusCode: http.StatusNotAcceptable, encodingExpected: ""},
		"br, identity;q=0":    {cm: middleware, statusCode: http.StatusNotAcceptable, encodingExpected: ""},
		"*;q=0":               {cm: middleware, statusCode: http.StatusNotAcceptable, encodingExpected: ""},
		"invalid, *":          {cm: middleware, statusCode: http.StatusOK, encodingExpected: ""},
		"identity":            {cm: middleware, statusCode: http.StatusOK, encodingExpected: identityHeader},
		"gzip, identity":      {cm: middleware, statusCode: http.StatusOK, encodingExpected: gzipHeader, varyExpected: encoding.AcceptEncodingHeader},
		"*":                   {cm: middleware, statusCode: http.StatusOK, encodingExpected: ""},
		"":                    {cm: middleware, statusCode: http.StatusOK, encodingExpected: identityHeader},
		"not present":         {cm: middleware, statusCode: http.StatusOK, encodingExpected: identityHeader},
	}

	for encodingName, tt := range tests {
		t.Run(fmt.Sprintf("%q: compression middleware acts according the Accept-Encoding header", encodingName), func(t *testing.T) {
			require.NotNil(t, tt.cm)
			// given
			req1, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "/alive", nil)
			require.NoError(t, err)
			if encodingName != "not present" {
				req1.Header.Set("Accept-Encoding", encodingName)
			}

			// when
			rc1 := httptest.NewRecorder()
			tt.cm(handler).ServeHTTP(rc1, req1)

			// then
			assert.Equal(t, tt.statusCode, rc1.Code)

			contentEncodingHeader := rc1.Header().Get("Content-Encoding")
			assert.Equal(t, tt.encodingExpected, contentEncodingHeader)
			assert.Equal(t, tt.varyExpected, rc1.Header().Get("Vary"))
		})
	}
}

func TestNewCompressionMiddleware_HEADAndEmptyBody(t *testing.T) {
	cm, err := NewCompression(6)
	require.NoError(t, err)

	t.Run("HEAD skips compression without ErrBodyNotAllowed", func(t *testing.T) {
		handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
		s := httptest.NewServer(cm(handler))
		defer s.Close()

		req, err := http.NewRequestWithContext(context.Background(), http.MethodHead, s.URL, nil)
		require.NoError(t, err)
		req.Header.Set("Accept-Encoding", gzipHeader)

		resp, err := s.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Empty(t, resp.Header.Get("Content-Encoding"))
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assert.Empty(t, body)
	})

	t.Run("empty body does not write gzip trailer or Content-Encoding", func(t *testing.T) {
		handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "/empty", nil)
		require.NoError(t, err)
		req.Header.Set("Accept-Encoding", gzipHeader)

		rc := httptest.NewRecorder()
		cm(handler).ServeHTTP(rc, req)

		assert.Equal(t, http.StatusOK, rc.Code)
		assert.Empty(t, rc.Header().Get("Content-Encoding"))
		assert.Empty(t, rc.Body.Bytes())
	})

	t.Run("preserves existing Vary header without duplicating Accept-Encoding", func(t *testing.T) {
		handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Add("Vary", "Origin")
			_, _ = w.Write([]byte("hello"))
		})
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "/vary", nil)
		require.NoError(t, err)
		req.Header.Set("Accept-Encoding", gzipHeader)

		rc := httptest.NewRecorder()
		cm(handler).ServeHTTP(rc, req)

		assert.Equal(t, []string{"Origin", encoding.AcceptEncodingHeader}, rc.Header().Values("Vary"))
	})

	t.Run("does not duplicate Accept-Encoding when already present in Vary", func(t *testing.T) {
		handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Vary", "Origin, accept-encoding")
			_, _ = w.Write([]byte("hello"))
		})
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "/vary-dup", nil)
		require.NoError(t, err)
		req.Header.Set("Accept-Encoding", gzipHeader)

		rc := httptest.NewRecorder()
		cm(handler).ServeHTTP(rc, req)

		assert.Equal(t, []string{"Origin, accept-encoding"}, rc.Header().Values("Vary"))
	})

	t.Run("ignores duplicate WriteHeader calls and falls back on invalid compression level", func(t *testing.T) {
		for _, enc := range []string{gzipHeader, deflateHeader} {
			rc := httptest.NewRecorder()
			dw := &dynamicCompressionResponseWriter{
				ResponseWriter: rc,
				Encoding:       enc,
				deflateLevel:   99,
			}
			dw.WriteHeader(http.StatusCreated)
			dw.WriteHeader(http.StatusBadRequest)
			_, err := dw.Write([]byte("plain"))
			require.NoError(t, err)
			require.NoError(t, dw.Close())

			assert.Equal(t, http.StatusCreated, rc.Code)
			assert.Empty(t, rc.Header().Get("Content-Encoding"))
			assert.Equal(t, "plain", rc.Body.String())
		}
	})

	t.Run("gzip respects configured deflateLevel", func(t *testing.T) {
		payload := []byte(strings.Repeat("patron compression level test payload ", 200))
		handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(payload)
		})

		cmNoComp, err := NewCompression(gzip.NoCompression)
		require.NoError(t, err)
		cmBestComp, err := NewCompression(gzip.BestCompression)
		require.NoError(t, err)

		req1, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "/level", nil)
		require.NoError(t, err)
		req1.Header.Set("Accept-Encoding", gzipHeader)
		rc1 := httptest.NewRecorder()
		cmNoComp(handler).ServeHTTP(rc1, req1)

		req2, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "/level", nil)
		require.NoError(t, err)
		req2.Header.Set("Accept-Encoding", gzipHeader)
		rc2 := httptest.NewRecorder()
		cmBestComp(handler).ServeHTTP(rc2, req2)

		assert.Greater(t, rc1.Body.Len(), rc2.Body.Len())

		for _, rc := range []*httptest.ResponseRecorder{rc1, rc2} {
			gr, err := gzip.NewReader(rc.Body)
			require.NoError(t, err)
			decompressed, err := io.ReadAll(gr)
			require.NoError(t, err)
			require.NoError(t, gr.Close())
			assert.Equal(t, payload, decompressed)
		}
	})
}

func TestSelectEncoding(t *testing.T) {
	tests := []struct {
		optionalName string
		given        string
		expected     string
		isErr        bool
	}{
		{given: "", expected: "identity", optionalName: "is empty but present, only identity"},

		{given: "*", expected: "*"},
		{given: "identity;q=0, *;q=1", expected: gzipHeader},
		{given: "*, gzip;q=0, identity;q=0", expected: deflateHeader},
		{given: "*, gzip;q=0, deflate;q=0, identity;q=0", isErr: true},
		{given: "*, gzip;q=0.5, deflate;q=0, identity;q=0", expected: gzipHeader},
		{given: gzipHeader, expected: gzipHeader},
		{given: deflateHeader, expected: deflateHeader},

		{given: "whatever", expected: identityHeader, optionalName: "whatever, not supported falls back to identity"},
		{given: "br", expected: identityHeader, optionalName: "br falls back to identity"},
		{given: "zstd", expected: identityHeader, optionalName: "zstd falls back to identity"},
		{given: "gzip;q=0", expected: identityHeader, optionalName: "gzip forbidden falls back to identity"},
		{given: "gzip;q=0, deflate;q=0", expected: identityHeader, optionalName: "all compressed forbidden falls back to identity"},
		{given: "gzip;q=0, deflate;q=0.5", expected: deflateHeader, optionalName: "gzip forbidden selects deflate"},
		{given: "identity;q=0", expected: "", isErr: true, optionalName: "identity forbidden"},
		{given: "br, identity;q=0", expected: "", isErr: true, optionalName: "unsupported and identity forbidden"},
		{given: "*;q=0", expected: "", isErr: true, optionalName: "wildcard forbidden"},
		{given: "br, *;q=0", expected: "", isErr: true, optionalName: "unsupported and wildcard forbidden"},
		{given: "gzip, identity;q=0", expected: gzipHeader, optionalName: "gzip allowed even when identity forbidden"},
		{given: "gzip, , deflate", expected: gzipHeader, optionalName: "empty entry ignored"},
		{given: "whatever, *", expected: "*", optionalName: "whatever, but also a star"},

		{given: "gzip, deflate", expected: gzipHeader},
		{given: "whatever, gzip, deflate", expected: gzipHeader},
		{given: "gzip, whatever, deflate", expected: gzipHeader},
		{given: "gzip, deflate, whatever", expected: gzipHeader},

		{given: "gzip,deflate", expected: gzipHeader},
		{given: "gzip,whatever,deflate", expected: gzipHeader},
		{given: "whatever,gzip,deflate", expected: gzipHeader},
		{given: "gzip,deflate,whatever", expected: gzipHeader},

		{given: "deflate, gzip", expected: deflateHeader},
		{given: "whatever, deflate, gzip", expected: deflateHeader},
		{given: "deflate, whatever, gzip", expected: deflateHeader},
		{given: "deflate, gzip, whatever", expected: deflateHeader},

		{given: "deflate, gzip", expected: deflateHeader},
		{given: "whatever,deflate,gzip", expected: deflateHeader},
		{given: "deflate,whatever,gzip", expected: deflateHeader},
		{given: "deflate,gzip,whatever", expected: deflateHeader},

		{given: "gzip;q=1.0, deflate;q=1.0", expected: gzipHeader, optionalName: "equal weights"},
		{given: "deflate;q=1.0, gzip;q=1.0", expected: deflateHeader, optionalName: "equal weights 2"},

		{given: "gzip;q=1.0, deflate;q=0.5", expected: gzipHeader},
		{given: "gzip;q=1.0, deflate;q=0.5, *;q=0.2", expected: gzipHeader},
		{given: "deflate;q=1.0, gzip;q=0.5", expected: deflateHeader},
		{given: "deflate;q=1.0, gzip;q=0.5, *;q=0.2", expected: deflateHeader},

		{given: "gzip;q=0.5, deflate;q=1.0", expected: deflateHeader},
		{given: "gzip;q=0.5, deflate;q=1.0, *;q=0.2", expected: deflateHeader},
		{given: "deflate;q=0.5, gzip;q=1.0", expected: gzipHeader},
		{given: "deflate;q=0.5, gzip;q=1.0, *;q=0.2", expected: gzipHeader},

		{given: "whatever;q=1.0, *;q=0.2", expected: "*"},

		{given: "deflate, gzip;q=1.0", expected: deflateHeader},
		{given: "deflate, gzip;q=0.5", expected: deflateHeader},

		{given: "deflate;q=0.5, gzip", expected: gzipHeader},

		{given: "deflate;q=0.5, gzip;q=-0.5", expected: deflateHeader},
		{given: "deflate;q=0.5, gzip;q=1.5", expected: gzipHeader},
		{given: "  gzip  ", expected: gzipHeader, optionalName: "trimmed single gzip"},
		{given: "  deflate  ", expected: deflateHeader, optionalName: "trimmed single deflate"},
		{given: "  identity  ", expected: identityHeader, optionalName: "trimmed single identity"},
		{given: "  *  ", expected: anythingHeader, optionalName: "trimmed wildcard"},
		{given: "GZIP", expected: gzipHeader, optionalName: "uppercase gzip"},
		{given: "Deflate;q=0.8, GZIP;q=0.9", expected: gzipHeader, optionalName: "mixed case weighted"},
		{given: "gzip;q=NaN, deflate;q=0.5", expected: gzipHeader, optionalName: "NaN weight defaults to 1.0"},
		{given: "gzip;q=0.5=1, deflate;q=0.5", expected: gzipHeader, optionalName: "malformed weight defaults to 1.0"},
		{given: "gzip;q=0.5;extra=1, deflate;q=0.4", expected: gzipHeader, optionalName: "extra semicolon param ignored"},
	}

	for _, tt := range tests {
		t.Run(fmt.Sprintf("encoding %q is parsed as %s ; error is expected: %t ; %s", tt.given, tt.expected, tt.isErr, tt.optionalName), func(t *testing.T) {
			// when
			result, err := parseAcceptEncoding(tt.given)

			// then
			assert.Equal(t, tt.isErr, err != nil)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestSupported(t *testing.T) {
	tests := []struct {
		algorithm   string
		isSupported bool
	}{
		{algorithm: gzipHeader, isSupported: true},
		{algorithm: deflateHeader, isSupported: true},
		{algorithm: "*", isSupported: true},
		{algorithm: "something else", isSupported: false},
	}

	for _, tt := range tests {
		t.Run(fmt.Sprintf("%q check results in %t", tt.algorithm, tt.isSupported), func(t *testing.T) {
			// when
			result := !notSupportedCompression(tt.algorithm)

			// then
			assert.Equal(t, result, tt.isSupported)
		})
	}
}

func TestParseWeights(t *testing.T) {
	tests := []struct {
		priorityStr string
		expected    float64
	}{
		{priorityStr: "q=1.0", expected: 1.0},
		{priorityStr: "q=0.5", expected: 0.5},
		{priorityStr: "q=-0.5", expected: 0.0},
		{priorityStr: "q=1.5", expected: 1.0},
		{priorityStr: "q=", expected: 1.0},
		{priorityStr: "", expected: 1.0},
	}

	for _, tt := range tests {
		t.Run(fmt.Sprintf("for given priority: %q, expect %f", tt.priorityStr, tt.expected), func(t *testing.T) {
			// when
			result := parseWeight(tt.priorityStr)

			// then
			assert.Equal(t, tt.expected, result) //nolint: testifylint
		})
	}
}

func TestCompressionPoolReuseAndSafety(t *testing.T) {
	t.Run("pooled gzip and deflate writers reuse cleanly across requests", func(t *testing.T) {
		cm, err := NewCompression(gzip.DefaultCompression)
		require.NoError(t, err)

		for _, enc := range []string{gzipHeader, deflateHeader} {
			for i := range 5 {
				payload := fmt.Sprintf("request-payload-%s-%d-%s", enc, i, strings.Repeat("x", 128))
				handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, writeErr := w.Write([]byte(payload))
					assert.NoError(t, writeErr)
				})

				req, reqErr := http.NewRequestWithContext(context.Background(), http.MethodGet, "/reuse", nil)
				require.NoError(t, reqErr)
				req.Header.Set(encoding.AcceptEncodingHeader, enc)

				rc := httptest.NewRecorder()
				cm(handler).ServeHTTP(rc, req)

				assert.Equal(t, enc, rc.Header().Get(encoding.ContentEncodingHeader))

				var decompressed []byte
				if enc == gzipHeader {
					gr, grErr := gzip.NewReader(rc.Body)
					require.NoError(t, grErr)
					decompressed, err = io.ReadAll(gr)
					require.NoError(t, err)
					require.NoError(t, gr.Close())
				} else {
					fr, frErr := zlib.NewReader(rc.Body)
					require.NoError(t, frErr)
					decompressed, err = io.ReadAll(fr)
					require.NoError(t, err)
					require.NoError(t, fr.Close())
				}
				assert.Equal(t, payload, string(decompressed))
			}
		}
	})

	t.Run("double Close is safe and idempotent", func(t *testing.T) {
		for _, enc := range []string{gzipHeader, deflateHeader} {
			rc := httptest.NewRecorder()
			dw := &dynamicCompressionResponseWriter{
				ResponseWriter: rc,
				Encoding:       enc,
				deflateLevel:   gzip.DefaultCompression,
			}
			_, err := dw.Write([]byte("hello double close"))
			require.NoError(t, err)
			require.NoError(t, dw.Close())
			require.NoError(t, dw.Close())
		}
	})

	t.Run("failing write does not return dirty writer to pool", func(t *testing.T) {
		for _, enc := range []string{gzipHeader, deflateHeader} {
			dw := &dynamicCompressionResponseWriter{
				ResponseWriter: &failWriter{},
				Encoding:       enc,
				deflateLevel:   gzip.DefaultCompression,
			}
			_, writeErr := dw.Write(bytes.Repeat([]byte("a"), 64*1024))
			closeErr := dw.Close()
			assert.True(t, writeErr != nil || closeErr != nil)
			require.NoError(t, dw.Close())

			// Subsequent request using the same compression level must still succeed cleanly.
			rc := httptest.NewRecorder()
			dw2 := &dynamicCompressionResponseWriter{
				ResponseWriter: rc,
				Encoding:       enc,
				deflateLevel:   gzip.DefaultCompression,
			}
			const expected = "clean after error"
			_, err := dw2.Write([]byte(expected))
			require.NoError(t, err)
			require.NoError(t, dw2.Close())

			if enc == gzipHeader {
				gr, grErr := gzip.NewReader(rc.Body)
				require.NoError(t, grErr)
				got, readErr := io.ReadAll(gr)
				require.NoError(t, readErr)
				require.NoError(t, gr.Close())
				assert.Equal(t, expected, string(got))
			} else {
				fr, frErr := zlib.NewReader(rc.Body)
				require.NoError(t, frErr)
				got, readErr := io.ReadAll(fr)
				require.NoError(t, readErr)
				require.NoError(t, fr.Close())
				assert.Equal(t, expected, string(got))
			}
		}
	})
}

func TestIsConnectionReset(t *testing.T) {
	tests := map[string]struct {
		err      error
		expected bool
	}{
		"Broken pipe": {
			err:      errors.New("blah broken pipe blah"),
			expected: true,
		},
		"connection reset": {
			err:      errors.New("blah connection reset blah"),
			expected: true,
		},
		"read: connection reset": {
			err:      errors.New("blah read: connection reset blah"),
			expected: false,
		},
		"b00m random error": {
			err:      errors.New("blah b00m random error blah"),
			expected: false,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			// when
			result := isErrConnectionReset(tt.err)

			// then
			assert.Equal(t, tt.expected, result)
		})
	}
}

type failWriter struct{}

func (fw *failWriter) Header() http.Header {
	return http.Header{}
}

func (fw *failWriter) Write([]byte) (int, error) {
	return 0, errors.New("foo")
}

func (fw *failWriter) WriteHeader(_ int) {
}

func TestSetResponseWriterStatusOnResponseFailWrite(t *testing.T) {
	failWriter := &failWriter{}
	failDynamicCompressionResponseWriter := &dynamicCompressionResponseWriter{
		ResponseWriter: failWriter,
		deflateLevel:   6,
	}

	tests := []struct {
		Name           string
		ResponseWriter *responseWriter
	}{
		{
			Name:           "Failing responseWriter with http.responseWriter",
			ResponseWriter: newResponseWriter(failWriter, false, nil),
		},
		{
			Name:           "Failing responseWriter with http.responseWriter",
			ResponseWriter: newResponseWriter(failDynamicCompressionResponseWriter, false, nil),
		},
	}

	for _, test := range tests {
		t.Run(test.Name, func(t *testing.T) {
			_, err := test.ResponseWriter.Write([]byte(`"foo":"bar"`))
			require.Error(t, err)
			assert.Equal(t, http.StatusOK, test.ResponseWriter.status)
		})
	}
}

func TestNewInjectObservability(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	middleware := NewInjectObservability()
	assert.NotNil(t, middleware)

	// check if the route actually ignored
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "/metrics", nil)
	require.NoError(t, err)

	rc := httptest.NewRecorder()
	middleware(handler).ServeHTTP(rc, req)

	assert.Equal(t, 200, rc.Code)
}

func TestNewCaching(t *testing.T) {
	tests := map[string]struct {
		cache       *httpcache.RouteCache
		expectedErr string
	}{
		"nil cache should return error":              {cache: nil, expectedErr: "route cache cannot be nil"},
		"non-nil cache should succeed without error": {cache: &httpcache.RouteCache{}, expectedErr: ""},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			cachingMiddleware, err := NewCaching(tt.cache)
			if tt.expectedErr != "" {
				require.EqualError(t, err, tt.expectedErr)
				assert.Nil(t, cachingMiddleware)
				return
			}
			require.NoError(t, err)
			assert.NotNil(t, cachingMiddleware)

			handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })

			// check if the route is actually ignored
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "/metrics", nil)
			require.NoError(t, err)

			rc := httptest.NewRecorder()
			cachingMiddleware(handler).ServeHTTP(rc, req)

			assert.Equal(t, 200, rc.Code)
		})
	}
}

func TestNewAppVersion(t *testing.T) {
	type args struct {
		name    string
		version string
	}
	tests := map[string]struct {
		args        args
		expectedErr string
	}{
		"empty name should return error":                      {args: args{name: "", version: "version"}, expectedErr: "app name cannot be empty"},
		"empty version should return error":                   {args: args{name: "appName", version: ""}, expectedErr: "app version cannot be empty"},
		"valid name and version should succeed without error": {args: args{name: "name", version: "1.0"}, expectedErr: ""},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			appNameVersionMiddleware, err := NewAppNameVersion(tt.args.name, tt.args.version)
			if tt.expectedErr != "" {
				require.EqualError(t, err, tt.expectedErr)
				assert.Nil(t, appNameVersionMiddleware)
				return
			}

			require.NoError(t, err)
			assert.NotNil(t, appNameVersionMiddleware)
			handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })

			// check if the route actually ignored
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "/api", nil)
			require.NoError(t, err)
			rc := httptest.NewRecorder()

			appNameVersionMiddleware(handler).ServeHTTP(rc, req)

			assert.Equal(t, tt.args.version, rc.Header().Get(appVersionHeader))
			assert.Equal(t, tt.args.name, rc.Header().Get(appNameHeader))
		})
	}
}

func Test_getOrSetCorrelationID(t *testing.T) {
	t.Parallel()
	withID := http.Header{correlation.HeaderID: []string{"123"}}
	withoutID := http.Header{correlation.HeaderID: []string{}}
	withEmptyID := http.Header{correlation.HeaderID: []string{""}}
	missingHeader := http.Header{}
	type args struct {
		hdr http.Header
	}
	tests := map[string]struct {
		args args
	}{
		"with id":        {args: args{hdr: withID}},
		"without id":     {args: args{hdr: withoutID}},
		"with empty id":  {args: args{hdr: withEmptyID}},
		"missing Header": {args: args{hdr: missingHeader}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.NotEmpty(t, getOrSetCorrelationID(tt.args.hdr))
			assert.NotEmpty(t, tt.args.hdr[correlation.HeaderID][0])
		})
	}
}

func TestCompressionPreservesEncoding(t *testing.T) {
	mw, err := NewCompression(1)
	require.NoError(t, err)
	for _, accept := range []string{"br, gzip", "br, identity"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		r.Header.Set("Accept-Encoding", accept)
		mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Encoding", "br")
			w.Header().Set("Content-Length", "3")
			_, err := w.Write([]byte("abc"))
			assert.NoError(t, err)
		})).ServeHTTP(w, r)
		assert.Equal(t, "br", w.Header().Get("Content-Encoding"))
		assert.Equal(t, "3", w.Header().Get("Content-Length"))
		assert.Equal(t, "abc", w.Body.String())
	}
}
