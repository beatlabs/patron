package router

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	patronhttp "github.com/beatlabs/patron/component/http"
)

func BenchmarkRouter_ServeHTTP(b *testing.B) {
	route, err := patronhttp.NewRoute("GET /users/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("user:" + id)) //nolint:gosec // benchmark response written to httptest.ResponseRecorder
	})
	if err != nil {
		b.Fatalf("failed to create route: %v", err)
	}

	mux, err := New(WithRoutes(route))
	if err != nil {
		b.Fatalf("failed to create router: %v", err)
	}

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/users/42", nil)

	// Verify routing, path param extraction, and response body before timing
	// so recovery middleware cannot mask a failure.
	verifyRec := httptest.NewRecorder()
	mux.ServeHTTP(verifyRec, req)
	if verifyRec.Code != http.StatusOK || verifyRec.Body.String() != "user:42" {
		b.Fatalf("unexpected response: status=%d body=%q", verifyRec.Code, verifyRec.Body.String())
	}

	b.ReportAllocs()
	for b.Loop() {
		req.Header = make(http.Header)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != "user:42" {
			b.Fatalf("unexpected response: status=%d body=%q", rec.Code, rec.Body.String())
		}
	}
}
