package http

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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/beatlabs/patron/encoding"
	"github.com/beatlabs/patron/reliability/circuitbreaker"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m,
		goleak.IgnoreTopFunction("go.opencensus.io/stats/view.(*worker).start"),
		goleak.IgnoreTopFunction("google.golang.org/grpc/internal/grpcsync.(*CallbackSerializer).run"),
		goleak.IgnoreTopFunction("go.opentelemetry.io/otel/sdk/metric.(*PeriodicReader).run"),
		goleak.IgnoreTopFunction("go.opentelemetry.io/otel/sdk/trace.(*batchSpanProcessor).processQueue"),
	)
}

func TestTracedClient_Do(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintln(w, "Hello, client")
	}))
	defer ts.Close()
	c, err := New()
	require.NoError(t, err)
	cb, err := New(WithCircuitBreaker("test", circuitbreaker.Setting{}))
	require.NoError(t, err)
	ct, err := New(WithTransport(&http.Transport{}))
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL, nil)
	require.NoError(t, err)
	reqErr, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "", nil)
	require.NoError(t, err)
	reqErr.Header.Set(encoding.AcceptEncodingHeader, "gzip")
	u, err := req.URL.Parse(ts.URL)
	require.NoError(t, err)
	opName := http.MethodGet + " " + u.Scheme + "://" + u.Host
	opNameError := "HTTP GET"

	type args struct {
		c   Client
		req *http.Request
	}
	tests := []struct {
		name        string
		args        args
		wantErr     bool
		wantOpName  string
		wantCounter int
	}{
		{name: "response", args: args{c: c, req: req}, wantErr: false, wantOpName: opName, wantCounter: 1},
		{name: "response with circuit breaker", args: args{c: cb, req: req}, wantErr: false, wantOpName: opName, wantCounter: 1},
		{name: "response with custom transport", args: args{c: ct, req: req}, wantErr: false, wantOpName: opName, wantCounter: 1},
		{name: "error", args: args{c: cb, req: reqErr}, wantErr: true, wantOpName: opNameError, wantCounter: 0},
		{name: "error with circuit breaker", args: args{c: cb, req: reqErr}, wantErr: true, wantOpName: opNameError, wantCounter: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rsp, err := tt.args.c.Do(tt.args.req)
			if tt.wantErr {
				require.Error(t, err)
				assert.Nil(t, rsp)
			} else {
				require.NoError(t, err)
				assert.NotNil(t, rsp)
				require.NoError(t, rsp.Body.Close())
			}
		})
	}
}

func TestTracedClient_Do_Redirect(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://google.com", http.StatusSeeOther)
	}))
	defer ts.Close()
	c, err := New(WithCheckRedirect(func(_ *http.Request, _ []*http.Request) error {
		return errors.New("stop redirects")
	}))
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL, nil)
	require.NoError(t, err)

	res, err := c.Do(req)
	defer require.NoError(t, res.Body.Close())

	require.Errorf(t, err, "stop redirects")
	assert.NotNil(t, res)
	assert.Equal(t, http.StatusSeeOther, res.StatusCode)
}

type trackingRoundTripper struct {
	bodyClosed bool
}

func (rt *trackingRoundTripper) RoundTrip(_ *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusSeeOther,
		Header:     http.Header{"Location": []string{"https://example.com"}},
		Body: &closeTrackReadCloser{
			Reader: strings.NewReader("redirect"),
			onClose: func() {
				rt.bodyClosed = true
			},
		},
	}, nil
}

type closeTrackReadCloser struct {
	io.Reader
	onClose func()
}

func (c *closeTrackReadCloser) Close() error {
	if c.onClose != nil {
		c.onClose()
	}
	return nil
}

func TestTracedClient_Do_RedirectWithCircuitBreaker(t *testing.T) {
	rt := &trackingRoundTripper{}
	c, err := New(
		WithTransport(rt),
		WithCircuitBreaker("redirect-cb", circuitbreaker.Setting{}),
		WithCheckRedirect(func(_ *http.Request, _ []*http.Request) error {
			return errors.New("stop redirects")
		}),
	)
	require.NoError(t, err)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://example.com", nil)
	require.NoError(t, err)

	res, err := c.Do(req)
	require.ErrorContains(t, err, "stop redirects")
	assert.NotNil(t, res)
	assert.Equal(t, http.StatusSeeOther, res.StatusCode)
	assert.True(t, rt.bodyClosed)
	require.NoError(t, res.Body.Close())
}

func TestNew(t *testing.T) {
	type args struct {
		oo []OptionFunc
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{name: "success", args: args{oo: []OptionFunc{
			WithTimeout(time.Second),
			WithCircuitBreaker("test", circuitbreaker.Setting{}),
			WithTransport(&http.Transport{}),
			WithCheckRedirect(func(_ *http.Request, _ []*http.Request) error { return nil }),
		}}, wantErr: false},
		{name: "failure, invalid timeout", args: args{oo: []OptionFunc{WithTimeout(0 * time.Second)}}, wantErr: true},
		{name: "failure, invalid circuit breaker", args: args{[]OptionFunc{WithCircuitBreaker("", circuitbreaker.Setting{})}}, wantErr: true},
		{name: "failure, invalid transport", args: args{[]OptionFunc{WithTransport(nil)}}, wantErr: true},
		{name: "failure, invalid check redirect", args: args{[]OptionFunc{WithCheckRedirect(nil)}}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := New(tt.args.oo...)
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

func TestDecompress(t *testing.T) {
	const msg = "hello, client!"
	ts1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, msg)
	}))
	defer ts1.Close()

	ts2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var b bytes.Buffer
		cw := gzip.NewWriter(&b)
		_, err := cw.Write([]byte(msg))
		if err != nil {
			return
		}
		err = cw.Close()
		if err != nil {
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		_, err = fmt.Fprint(w, b.String())
		if err != nil {
			return
		}
	}))
	defer ts2.Close()

	ts3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var b bytes.Buffer
		cw, _ := zlib.NewWriterLevel(&b, 8)
		_, err := cw.Write([]byte(msg))
		if err != nil {
			return
		}
		err = cw.Close()
		if err != nil {
			return
		}
		w.Header().Set("Content-Encoding", "deflate")
		_, err = fmt.Fprint(w, b.String())
		if err != nil {
			return
		}
	}))
	defer ts3.Close()

	c, err := New()
	require.NoError(t, err)

	tests := []struct {
		name string
		url  string
	}{
		{"no compression", ts1.URL},
		{encodingGzip, ts2.URL},
		{encodingDeflate, ts3.URL},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, tt.url, nil)
			require.NoError(t, err)
			rsp, err := c.Do(req)
			require.NoError(t, err)

			b, err := io.ReadAll(rsp.Body)
			require.NoError(t, err)
			require.Equal(t, msg, string(b))
			require.NoError(t, rsp.Body.Close())
		})
	}
}

func TestTracedClient_Do_DecompressError(t *testing.T) {
	// Server claims gzip but sends garbage — transport auto-decompression is
	// disabled so our decompress() call in Do() sees the invalid body.
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write([]byte("not valid gzip"))
	}))
	defer ts.Close()

	c, err := New(WithTransport(&http.Transport{DisableCompression: true}))
	require.NoError(t, err)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL, nil)
	require.NoError(t, err)

	rsp, err := c.Do(req)
	require.Error(t, err)
	if rsp != nil {
		_ = rsp.Body.Close()
	}
	assert.Nil(t, rsp)
}

func TestTracedClient_Do_DecompressHeaders(t *testing.T) {
	const msg = "hello, patron headers!"

	makeServer := func(enc string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			var b bytes.Buffer
			switch enc {
			case encodingGzip:
				cw := gzip.NewWriter(&b)
				_, _ = cw.Write([]byte(msg))
				_ = cw.Close()
			case encodingDeflate:
				cw, _ := zlib.NewWriterLevel(&b, 8)
				_, _ = cw.Write([]byte(msg))
				_ = cw.Close()
			}
			w.Header().Set(encoding.ContentEncodingHeader, enc)
			w.Header().Set(encoding.ContentLengthHeader, strconv.Itoa(b.Len()))
			_, _ = w.Write(b.Bytes())
		}))
	}

	c, err := New(WithTransport(&http.Transport{DisableCompression: true}))
	require.NoError(t, err)

	for _, enc := range []string{encodingGzip, encodingDeflate} {
		t.Run(enc, func(t *testing.T) {
			ts := makeServer(enc)
			defer ts.Close()

			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL, nil)
			require.NoError(t, err)

			rsp, err := c.Do(req)
			require.NoError(t, err)
			defer func() { require.NoError(t, rsp.Body.Close()) }()

			assert.Empty(t, rsp.Header.Get(encoding.ContentEncodingHeader))
			assert.Empty(t, rsp.Header.Get(encoding.ContentLengthHeader))
			assert.Equal(t, int64(-1), rsp.ContentLength)
			assert.True(t, rsp.Uncompressed)

			data, err := io.ReadAll(rsp.Body)
			require.NoError(t, err)
			assert.Equal(t, msg, string(data))
		})
	}
}

func TestDecompressUnit(t *testing.T) {
	const msg = "hello, patron!"

	t.Run("gzip success", func(t *testing.T) {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		_, err := w.Write([]byte(msg))
		require.NoError(t, err)
		require.NoError(t, w.Close())

		rc, decompressed, err := decompress("gzip", io.NopCloser(&b))
		require.NoError(t, err)
		assert.True(t, decompressed)
		data, err := io.ReadAll(rc)
		require.NoError(t, err)
		assert.Equal(t, msg, string(data))
		require.NoError(t, rc.Close())
	})

	t.Run("gzip invalid data", func(t *testing.T) {
		rc, decompressed, err := decompress("gzip", io.NopCloser(strings.NewReader("not gzip")))
		require.Error(t, err)
		assert.False(t, decompressed)
		assert.Nil(t, rc)
	})

	t.Run("unknown encoding passthrough", func(t *testing.T) {
		rc, decompressed, err := decompress("br", io.NopCloser(strings.NewReader(msg)))
		require.NoError(t, err)
		assert.False(t, decompressed)
		data, err := io.ReadAll(rc)
		require.NoError(t, err)
		assert.Equal(t, msg, string(data))
	})

	t.Run("gzip double close and pooled reuse", func(t *testing.T) {
		for i := range 5 {
			payload := fmt.Sprintf("pooled-gzip-payload-%d", i)
			var b bytes.Buffer
			w := gzip.NewWriter(&b)
			_, err := w.Write([]byte(payload))
			require.NoError(t, err)
			require.NoError(t, w.Close())

			closeCount := 0
			body := &closeTrackReadCloser{
				Reader: &b,
				onClose: func() {
					closeCount++
				},
			}

			rc, decompressed, err := decompress(encodingGzip, body)
			require.NoError(t, err)
			assert.True(t, decompressed)

			data, err := io.ReadAll(rc)
			require.NoError(t, err)
			assert.Equal(t, payload, string(data))

			require.NoError(t, rc.Close())
			require.NoError(t, rc.Close())
			assert.Equal(t, 1, closeCount)

			buf := make([]byte, 4)
			_, err = rc.Read(buf)
			require.ErrorIs(t, err, io.ErrClosedPipe)
		}
	})
}

func TestBodylessResponseEncoding(t *testing.T) {
	for _, tc := range []struct {
		method string
		status int
	}{{http.MethodHead, 200}, {http.MethodGet, 304}, {http.MethodGet, 204}} {
		t.Run(tc.method+strconv.Itoa(tc.status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Encoding", "gzip")
				w.WriteHeader(tc.status)
			}))
			defer srv.Close()
			cl, err := New()
			require.NoError(t, err)
			req, err := http.NewRequestWithContext(t.Context(), tc.method, srv.URL, nil)
			require.NoError(t, err)
			req.Header.Set("Accept-Encoding", "gzip")
			rsp, err := cl.Do(req)
			require.NoError(t, err)
			require.NoError(t, rsp.Body.Close())
			assert.Equal(t, tc.status, rsp.StatusCode)
			assert.Equal(t, "gzip", rsp.Header.Get("Content-Encoding"))
			assert.False(t, rsp.Uncompressed)
		})
	}
}
