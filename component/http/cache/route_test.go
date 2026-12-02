package cache

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResponseReadWriter_Header(t *testing.T) {
	rw := newResponseReadWriter()
	rw.Header().Set("key", "value")
	assert.Equal(t, "value", rw.Header().Get("key"))
}

func TestResponseReadWriter_StatusCode(t *testing.T) {
	rw := newResponseReadWriter()
	rw.WriteHeader(http.StatusContinue)
	assert.Equal(t, http.StatusContinue, rw.statusCode)
}

func TestResponseReadWriter_ReadWrite(t *testing.T) {
	rw := newResponseReadWriter()
	str := "body"
	i, err := rw.Write([]byte(str))
	require.NoError(t, err)

	r := make([]byte, i)
	j, err := rw.Read(r)
	require.NoError(t, err)

	assert.Equal(t, i, j)
	assert.Equal(t, str, string(r))
}

func TestResponseReadWriter_ReadWriteAll(t *testing.T) {
	rw := newResponseReadWriter()
	str := "body"
	i, err := rw.Write([]byte(str))
	require.NoError(t, err)

	b, err := rw.ReadAll()
	require.NoError(t, err)

	assert.Len(t, b, i)
	assert.Equal(t, str, string(b))
}

func TestResponseReadWriter_ReadAllEmpty(t *testing.T) {
	rw := newResponseReadWriter()

	b, err := rw.ReadAll()
	require.NoError(t, err)

	assert.Empty(t, b)
	assert.Empty(t, string(b))
}

func TestHandler(t *testing.T) {
	tc := newTestingCache()
	tc.instant = func() int64 { return 1 }
	rc, errs := NewRouteCache(tc, Age{Min: time.Second, Max: 10 * time.Second})
	require.Empty(t, errs)

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/cached?key=value", nil)
	rec := httptest.NewRecorder()

	err := Handler(rec, req, rc, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Test", "value")
		_, writeErr := w.Write([]byte("payload"))
		assert.NoError(t, writeErr)
	}))

	require.NoError(t, err)
	assert.Equal(t, "payload", rec.Body.String())
	assert.Equal(t, "value", rec.Header().Get("X-Test"))
}

func TestHTTPExecutor(t *testing.T) {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/cached", nil)
	exec := httpExecutor(httptest.NewRecorder(), req, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Test", "value")
		_, err := w.Write([]byte("payload"))
		assert.NoError(t, err)
	})

	got := exec(10, "key")

	require.NoError(t, got.Err)
	assert.Equal(t, []byte("payload"), got.Response.Bytes)
	assert.Equal(t, "value", got.Response.Header.Get("X-Test"))
	assert.Equal(t, http.StatusOK, got.Response.StatusCode)
	assert.Equal(t, int64(10), got.LastValid)
	assert.NotEmpty(t, got.Etag)
}

func TestResponseReadWriter_MultiWrite(t *testing.T) {
	rw := newResponseReadWriter()
	n1, err := rw.Write([]byte("hello "))
	require.NoError(t, err)
	assert.Equal(t, 6, n1)

	n2, err := rw.Write([]byte("world"))
	require.NoError(t, err)
	assert.Equal(t, 5, n2)

	b, err := rw.ReadAll()
	require.NoError(t, err)
	assert.Equal(t, "hello world", string(b))
	assert.Equal(t, http.StatusOK, rw.statusCode)
}

func TestHandler_MultiWrite(t *testing.T) {
	tc := newTestingCache()
	tc.instant = func() int64 { return 1 }
	origNow := NowSeconds
	NowSeconds = func() int64 { return 1 }
	t.Cleanup(func() { NowSeconds = origNow })

	rc, errs := NewRouteCache(tc, Age{Min: time.Second, Max: 10 * time.Second})
	require.Empty(t, errs)

	calls := 0
	hnd := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_, err := w.Write([]byte("hello "))
		assert.NoError(t, err)
		_, err = w.Write([]byte("world"))
		assert.NoError(t, err)
	})

	// First request (cache miss)
	req1 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/multi", nil)
	rec1 := httptest.NewRecorder()
	require.NoError(t, Handler(rec1, req1, rc, hnd))
	assert.Equal(t, http.StatusOK, rec1.Code)
	assert.Equal(t, "hello world", rec1.Body.String())
	assert.Equal(t, 1, calls)

	// Second request (cache hit)
	req2 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/multi", nil)
	rec2 := httptest.NewRecorder()
	require.NoError(t, Handler(rec2, req2, rc, hnd))
	assert.Equal(t, http.StatusOK, rec2.Code)
	assert.Equal(t, "hello world", rec2.Body.String())
	assert.Equal(t, 1, calls)
}

func TestHandler_ErrorResponsesNotCached(t *testing.T) {
	tc := newTestingCache()
	tc.instant = func() int64 { return 1 }
	origNow := NowSeconds
	NowSeconds = func() int64 { return 1 }
	t.Cleanup(func() { NowSeconds = origNow })

	rc, errs := NewRouteCache(tc, Age{Min: time.Second, Max: 10 * time.Second})
	require.Empty(t, errs)

	calls := 0
	hnd := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		http.Error(w, "boom", http.StatusInternalServerError)
	})

	for i := 1; i <= 2; i++ {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/error", nil)
		rec := httptest.NewRecorder()
		require.NoError(t, Handler(rec, req, rc, hnd))
		assert.Equal(t, http.StatusInternalServerError, rec.Code)
		assert.Equal(t, "boom\n", rec.Body.String())
		assert.Equal(t, i, calls)
		assert.Empty(t, rec.Header().Get(HeaderCacheControl))
	}
	assert.Equal(t, 0, tc.setCount)
}

func TestHandler_StatusCodeCacheability(t *testing.T) {
	origNow := NowSeconds
	NowSeconds = func() int64 { return 1 }
	t.Cleanup(func() { NowSeconds = origNow })

	tests := []struct {
		name       string
		statusCode int
		body       string
		cacheable  bool
	}{
		{name: "200 OK", statusCode: http.StatusOK, body: "ok", cacheable: true},
		{name: "203 Non-Authoritative Information", statusCode: http.StatusNonAuthoritativeInfo, body: "non-auth", cacheable: true},
		{name: "204 No Content", statusCode: http.StatusNoContent, body: "", cacheable: true},
		{name: "206 Partial Content", statusCode: http.StatusPartialContent, body: "part", cacheable: true},
		{name: "300 Multiple Choices", statusCode: http.StatusMultipleChoices, body: "choices", cacheable: true},
		{name: "301 Moved Permanently", statusCode: http.StatusMovedPermanently, body: "moved", cacheable: true},
		{name: "308 Permanent Redirect", statusCode: http.StatusPermanentRedirect, body: "redirect", cacheable: true},
		{name: "201 Created", statusCode: http.StatusCreated, body: "created", cacheable: false},
		{name: "202 Accepted", statusCode: http.StatusAccepted, body: "accepted", cacheable: false},
		{name: "302 Found", statusCode: http.StatusFound, body: "found", cacheable: false},
		{name: "307 Temporary Redirect", statusCode: http.StatusTemporaryRedirect, body: "temp", cacheable: false},
		{name: "404 Not Found", statusCode: http.StatusNotFound, body: "not found", cacheable: false},
		{name: "500 Internal Server Error", statusCode: http.StatusInternalServerError, body: "error", cacheable: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tc := newTestingCache()
			tc.instant = func() int64 { return 1 }
			rc, errs := NewRouteCache(tc, Age{Min: time.Second, Max: 10 * time.Second})
			require.Empty(t, errs)

			calls := 0
			hnd := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls++
				w.WriteHeader(tt.statusCode)
				if tt.body != "" {
					_, err := w.Write([]byte(tt.body))
					assert.NoError(t, err)
				}
			})

			for range 2 {
				req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/status", nil)
				rec := httptest.NewRecorder()
				require.NoError(t, Handler(rec, req, rc, hnd))
				assert.Equal(t, tt.statusCode, rec.Code)
				assert.Equal(t, tt.body, rec.Body.String())
				if !tt.cacheable {
					assert.Empty(t, rec.Header().Get(HeaderCacheControl))
				}
			}

			if tt.cacheable {
				assert.Equal(t, 1, calls)
				assert.Equal(t, 1, tc.setCount)
			} else {
				assert.Equal(t, 2, calls)
				assert.Equal(t, 0, tc.setCount)
			}
		})
	}
}

func TestHandler_EmptyAndMultiValueHeaders(t *testing.T) {
	tc := newTestingCache()
	tc.instant = func() int64 { return 1 }
	origNow := NowSeconds
	NowSeconds = func() int64 { return 1 }
	t.Cleanup(func() { NowSeconds = origNow })

	rc, errs := NewRouteCache(tc, Age{Min: time.Second, Max: 10 * time.Second})
	require.Empty(t, errs)

	hnd := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header()["X-Empty"] = []string{}
		w.Header().Add("Set-Cookie", "a=1")
		w.Header().Add("Set-Cookie", "b=2")
		w.Header().Add("Vary", "Accept-Encoding")
		w.Header().Add("Vary", "Origin")
		_, err := w.Write([]byte("ok"))
		assert.NoError(t, err)
	})

	for range 2 {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/headers", nil)
		rec := httptest.NewRecorder()
		require.NotPanics(t, func() {
			require.NoError(t, Handler(rec, req, rc, hnd))
		})
		assert.Equal(t, http.StatusOK, rec.Code)
		assert.Equal(t, "ok", rec.Body.String())
		assert.Equal(t, []string{"a=1", "b=2"}, rec.Header().Values("Set-Cookie"))
		assert.Equal(t, []string{"Accept-Encoding", "Origin"}, rec.Header().Values("Vary"))
	}
}
