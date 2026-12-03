package http

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/beatlabs/patron/correlation"
	"github.com/beatlabs/patron/encoding"
	"github.com/beatlabs/patron/reliability/circuitbreaker"
)

type benchRoundTripperFunc func(*http.Request) (*http.Response, error)

func (f benchRoundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func BenchmarkClient_Do_Plain(b *testing.B) {
	payload := []byte(`{"status":"ok","items":[1,2,3]}`)
	rt := benchRoundTripperFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader(payload)),
			Request:    req,
		}, nil
	})

	cl, err := New(WithTransport(rt))
	if err != nil {
		b.Fatalf("failed to create client: %v", err)
	}

	ctx := correlation.ContextWithID(context.Background(), "bench-correlation-id")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://service.local/items", nil)
	if err != nil {
		b.Fatalf("failed to create request: %v", err)
	}

	b.ReportAllocs()
	for b.Loop() {
		rsp, err := cl.Do(req)
		if err != nil {
			b.Fatalf("request failed: %v", err)
		}
		_, err = io.Copy(io.Discard, rsp.Body)
		if err != nil {
			b.Fatalf("failed to drain response body: %v", err)
		}
		if err := rsp.Body.Close(); err != nil {
			b.Fatalf("failed to close response body: %v", err)
		}
	}
}

func BenchmarkClient_Do_Gzip(b *testing.B) {
	plain := bytes.Repeat([]byte(`{"status":"ok","message":"patron-http-client-gzip-benchmark"}`), 16)
	var compressedBuf bytes.Buffer
	gz := gzip.NewWriter(&compressedBuf)
	if _, err := gz.Write(plain); err != nil {
		b.Fatalf("failed to compress payload: %v", err)
	}
	if err := gz.Close(); err != nil {
		b.Fatalf("failed to close gzip writer: %v", err)
	}
	compressed := compressedBuf.Bytes()

	rt := benchRoundTripperFunc(func(req *http.Request) (*http.Response, error) {
		hdr := make(http.Header)
		hdr.Set(encoding.ContentEncodingHeader, encodingGzip)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     hdr,
			Body:       io.NopCloser(bytes.NewReader(compressed)),
			Request:    req,
		}, nil
	})

	cl, err := New(WithTransport(rt))
	if err != nil {
		b.Fatalf("failed to create client: %v", err)
	}

	ctx := correlation.ContextWithID(context.Background(), "bench-correlation-id")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://service.local/items", nil)
	if err != nil {
		b.Fatalf("failed to create request: %v", err)
	}

	// Verify full decompression before timing.
	verifyRsp, err := cl.Do(req)
	if err != nil {
		b.Fatalf("verification request failed: %v", err)
	}
	got, err := io.ReadAll(verifyRsp.Body)
	_ = verifyRsp.Body.Close()
	if err != nil {
		b.Fatalf("failed to read decompressed body: %v", err)
	}
	if !bytes.Equal(got, plain) {
		b.Fatalf("decompressed payload mismatch: got %d bytes, want %d bytes", len(got), len(plain))
	}

	b.ReportAllocs()
	for b.Loop() {
		rsp, err := cl.Do(req)
		if err != nil {
			b.Fatalf("request failed: %v", err)
		}
		n, err := io.Copy(io.Discard, rsp.Body)
		if err != nil {
			b.Fatalf("failed to read decompressed body: %v", err)
		}
		if err := rsp.Body.Close(); err != nil {
			b.Fatalf("failed to close response body: %v", err)
		}
		if n != int64(len(plain)) {
			b.Fatalf("unexpected decompressed length: got %d, want %d", n, len(plain))
		}
	}
}

func BenchmarkClient_Do_CircuitBreaker(b *testing.B) {
	payload := []byte(`{"status":"ok"}`)
	rt := benchRoundTripperFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader(payload)),
			Request:    req,
		}, nil
	})

	cbSetting := circuitbreaker.Setting{
		FailureThreshold:           5,
		RetryTimeout:               time.Second,
		RetrySuccessThreshold:      1,
		MaxRetryExecutionThreshold: 1,
	}

	cl, err := New(WithTransport(rt), WithCircuitBreaker("bench-http-client", cbSetting))
	if err != nil {
		b.Fatalf("failed to create client: %v", err)
	}

	ctx := correlation.ContextWithID(context.Background(), "bench-correlation-id")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://service.local/items", nil)
	if err != nil {
		b.Fatalf("failed to create request: %v", err)
	}

	b.ReportAllocs()
	for b.Loop() {
		rsp, err := cl.Do(req)
		if err != nil {
			b.Fatalf("request failed: %v", err)
		}
		_, err = io.Copy(io.Discard, rsp.Body)
		if err != nil {
			b.Fatalf("failed to drain response body: %v", err)
		}
		if err := rsp.Body.Close(); err != nil {
			b.Fatalf("failed to close response body: %v", err)
		}
	}
}
