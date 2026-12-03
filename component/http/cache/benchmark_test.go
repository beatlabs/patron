package cache

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

const benchItemPattern = "GET /bench/items/{id}"

func BenchmarkHandler_Hit(b *testing.B) {
	tc := newTestingCache()
	tc.instant = func() int64 { return NowSeconds() }

	rc, errs := NewRouteCache(tc, Age{Min: 10 * time.Second, Max: 60 * time.Second})
	if len(errs) > 0 {
		b.Fatalf("failed to create route cache: %v", errs)
	}

	payload := []byte(`{"id":"42","status":"ok"}`)
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	})

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/bench/items/42", nil)
	req.Pattern = benchItemPattern

	// Warm the cache and verify the cached response.
	warmRec := httptest.NewRecorder()
	if err := Handler(warmRec, req, rc, next); err != nil {
		b.Fatalf("warmup failed: %v", err)
	}
	if warmRec.Code != http.StatusOK || !bytes.Equal(warmRec.Body.Bytes(), payload) {
		b.Fatalf("unexpected warmup response: status=%d body=%q", warmRec.Code, warmRec.Body.String())
	}

	hitRec := httptest.NewRecorder()
	if err := Handler(hitRec, req, rc, next); err != nil {
		b.Fatalf("hit verification failed: %v", err)
	}
	if hitRec.Code != http.StatusOK || !bytes.Equal(hitRec.Body.Bytes(), payload) {
		b.Fatalf("unexpected hit response: status=%d body=%q", hitRec.Code, hitRec.Body.String())
	}
	if tc.setCount != 1 {
		b.Fatalf("expected 1 cache store after warmup+hit, got %d", tc.setCount)
	}

	b.ReportAllocs()
	for b.Loop() {
		rec := httptest.NewRecorder()
		if err := Handler(rec, req, rc, next); err != nil {
			b.Fatalf("handler failed: %v", err)
		}
		if rec.Code != http.StatusOK {
			b.Fatalf("unexpected status code: %d", rec.Code)
		}
	}
}

func BenchmarkHandler_Miss(b *testing.B) {
	const keyCount = 64

	tc := newTestingCache()
	tc.instant = func() int64 { return NowSeconds() }

	rc, errs := NewRouteCache(tc, Age{Min: 10 * time.Second, Max: 60 * time.Second})
	if len(errs) > 0 {
		b.Fatalf("failed to create route cache: %v", errs)
	}

	payload := []byte(`{"status":"ok"}`)
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	})

	ctx := context.Background()
	reqs := make([]*http.Request, keyCount)
	keys := make([]string, keyCount)
	for i := range keyCount {
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/bench/items/"+strconv.Itoa(i), nil)
		req.Pattern = benchItemPattern
		reqs[i] = req
		keys[i] = toCacheHandlerRequest(req).getKey()
	}

	// Verify miss and store behavior before timing.
	verifyRec := httptest.NewRecorder()
	if err := Handler(verifyRec, reqs[0], rc, next); err != nil {
		b.Fatalf("miss verification failed: %v", err)
	}
	if verifyRec.Code != http.StatusOK || !bytes.Equal(verifyRec.Body.Bytes(), payload) {
		b.Fatalf("unexpected miss response: status=%d body=%q", verifyRec.Code, verifyRec.Body.String())
	}
	if tc.setCount != 1 {
		b.Fatalf("expected 1 cache store on miss, got %d", tc.setCount)
	}

	b.ReportAllocs()
	i := 0
	for b.Loop() {
		idx := i % keyCount
		_ = tc.Remove(ctx, keys[idx])
		rec := httptest.NewRecorder()
		if err := Handler(rec, reqs[idx], rc, next); err != nil {
			b.Fatalf("handler failed: %v", err)
		}
		if rec.Code != http.StatusOK {
			b.Fatalf("unexpected status code: %d", rec.Code)
		}
		i++
	}
}
