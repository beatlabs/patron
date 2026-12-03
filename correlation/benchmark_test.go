package correlation

import (
	"context"
	"testing"
)

func BenchmarkIDFromContext_Hit(b *testing.B) {
	ctx := ContextWithID(context.Background(), "bench-correlation-id")

	b.ReportAllocs()
	for b.Loop() {
		if id := IDFromContext(ctx); id == "" {
			b.Fatal("expected non-empty correlation ID")
		}
	}
}

func BenchmarkIDFromContext_Miss(b *testing.B) {
	ctx := context.Background()

	b.ReportAllocs()
	for b.Loop() {
		if id := IDFromContext(ctx); id == "" {
			b.Fatal("expected generated correlation ID")
		}
	}
}
