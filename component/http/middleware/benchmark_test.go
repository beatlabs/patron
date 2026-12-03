package middleware

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/beatlabs/patron/component/http/auth/apikey"
	"github.com/beatlabs/patron/correlation"
	"github.com/beatlabs/patron/encoding"
	"github.com/beatlabs/patron/observability/log"
)

func BenchmarkLoggingTracing(b *testing.B) {
	payload := bytes.Repeat([]byte(`{"error":"internal failure"}`), 8)
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write(payload)
	})

	discardLogger := slog.New(slog.DiscardHandler)

	cases := []struct {
		name string
		cfg  string
	}{
		{name: "NoPayloadCapture", cfg: ""},
		{name: "ErrorPayloadCapture", cfg: "500"},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			statusLogger, err := NewStatusCodeLoggerHandler(tc.cfg)
			if err != nil {
				b.Fatalf("failed to create status code logger: %v", err)
			}
			mw, err := NewLoggingTracing("/bench", statusLogger)
			if err != nil {
				b.Fatalf("failed to create logging tracing middleware: %v", err)
			}
			h := mw(next)

			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/bench", nil)
			req.Header.Set(correlation.HeaderID, "bench-correlation-id")
			req = req.WithContext(log.WithContext(req.Context(), discardLogger))

			b.ReportAllocs()
			for b.Loop() {
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusInternalServerError {
					b.Fatalf("unexpected status code: %d", rec.Code)
				}
			}
		})
	}
}

func BenchmarkCompression(b *testing.B) {
	payload1KB := bytes.Repeat([]byte("patron-http-compression-benchmark-"), 32)
	payload16KB := bytes.Repeat(payload1KB, 16)

	mw, err := NewCompression(6)
	if err != nil {
		b.Fatalf("failed to create compression middleware: %v", err)
	}

	cases := []struct {
		name           string
		acceptEncoding string
		payload        []byte
		wantStatus     int
		wantEncoding   string
	}{
		{
			name:           "Identity",
			acceptEncoding: "",
			payload:        payload1KB,
			wantStatus:     http.StatusOK,
			wantEncoding:   identityHeader,
		},
		{
			name:           "Gzip_1KB",
			acceptEncoding: gzipHeader,
			payload:        payload1KB,
			wantStatus:     http.StatusOK,
			wantEncoding:   gzipHeader,
		},
		{
			name:           "Gzip_16KB",
			acceptEncoding: gzipHeader,
			payload:        payload16KB,
			wantStatus:     http.StatusOK,
			wantEncoding:   gzipHeader,
		},
		{
			name:           "Deflate_1KB",
			acceptEncoding: deflateHeader,
			payload:        payload1KB,
			wantStatus:     http.StatusOK,
			wantEncoding:   deflateHeader,
		},
		{
			name:           "FallbackIdentity_br",
			acceptEncoding: "br",
			payload:        payload1KB,
			wantStatus:     http.StatusOK,
			wantEncoding:   identityHeader,
		},
		{
			name:           "NotAcceptable_br",
			acceptEncoding: "br,identity;q=0",
			payload:        payload1KB,
			wantStatus:     http.StatusNotAcceptable,
			wantEncoding:   "",
		},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(tc.payload)
			}))

			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/bench", nil)
			if tc.acceptEncoding != "" {
				req.Header.Set(encoding.AcceptEncodingHeader, tc.acceptEncoding)
			}

			b.ReportAllocs()
			for b.Loop() {
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != tc.wantStatus {
					b.Fatalf("unexpected status code: got %d, want %d", rec.Code, tc.wantStatus)
				}
				if gotEnc := rec.Header().Get(encoding.ContentEncodingHeader); gotEnc != tc.wantEncoding {
					b.Fatalf("unexpected content encoding: got %q, want %q", gotEnc, tc.wantEncoding)
				}
			}
		})
	}
}

func BenchmarkRecovery(b *testing.B) {
	h := NewRecovery()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/bench", nil)

	b.ReportAllocs()
	for b.Loop() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("unexpected status code: %d", rec.Code)
		}
	}
}

func BenchmarkInjectObservability(b *testing.B) {
	h := NewInjectObservability()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	b.Run("ExistingID", func(b *testing.B) {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/bench", nil)
		req.Header.Set(correlation.HeaderID, "bench-correlation-id")

		b.ReportAllocs()
		for b.Loop() {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				b.Fatalf("unexpected status code: %d", rec.Code)
			}
		}
	})

	b.Run("MissingID", func(b *testing.B) {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/bench", nil)

		b.ReportAllocs()
		for b.Loop() {
			req.Header.Del(correlation.HeaderID)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				b.Fatalf("unexpected status code: %d", rec.Code)
			}
		}
	})
}

type benchAPIKeyValidator struct {
	expected string
}

func (v benchAPIKeyValidator) Validate(key string) (bool, error) {
	return key == v.expected, nil
}

func BenchmarkAuth(b *testing.B) {
	auth, err := apikey.New(benchAPIKeyValidator{expected: "bench-secret-key"})
	if err != nil {
		b.Fatalf("failed to create apikey authenticator: %v", err)
	}
	h := NewAuth(auth)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/bench", nil)
	req.Header.Set("Authorization", "Apikey bench-secret-key")

	b.ReportAllocs()
	for b.Loop() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("unexpected status code: %d", rec.Code)
		}
	}
}
