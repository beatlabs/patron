package kafka

import (
	"fmt"
	"strconv"
	"testing"

	"github.com/twmb/franz-go/pkg/kgo"
)

func BenchmarkDeduplicateRecords(b *testing.B) {
	sizes := []int{100, 1000}

	for _, size := range sizes {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			records := makeBenchRecords(size)

			// Verify last-record-wins and unkeyed preservation before timing.
			got := deduplicateRecords(records)
			verifyDeduplicatedRecords(b, records, got)

			b.ReportAllocs()
			for b.Loop() {
				out := deduplicateRecords(records)
				if len(out) != len(got) {
					b.Fatalf("unexpected deduplicated length: got %d, want %d", len(out), len(got))
				}
			}
		})
	}
}

func makeBenchRecords(size int) []*kgo.Record {
	topics := []string{"orders", "payments"}
	records := make([]*kgo.Record, size)
	for i := range size {
		var key []byte
		// Leave 10% of records unkeyed; key the remaining 90% with duplicates across (topic, partition, key).
		if i%10 != 0 {
			key = fmt.Appendf(nil, "key-%d", i%16)
		}
		records[i] = &kgo.Record{
			Topic:     topics[i%len(topics)],
			Partition: int32(i % 4), //nolint:gosec // i%4 is always in [0, 3]
			Offset:    int64(i),
			Key:       key,
			Value:     []byte("payload"),
		}
	}
	return records
}

func verifyDeduplicatedRecords(b *testing.B, input, output []*kgo.Record) {
	b.Helper()

	type benchDedupKey struct {
		topic     string
		partition int32
		key       string
	}

	wantLatest := make(map[benchDedupKey]int64)
	wantUnkeyed := 0
	for _, rec := range input {
		if len(rec.Key) == 0 {
			wantUnkeyed++
			continue
		}
		wantLatest[benchDedupKey{topic: rec.Topic, partition: rec.Partition, key: string(rec.Key)}] = rec.Offset
	}

	wantLen := wantUnkeyed + len(wantLatest)
	if len(output) != wantLen {
		b.Fatalf("deduplicated length mismatch: got %d, want %d", len(output), wantLen)
	}

	gotUnkeyed := 0
	for _, rec := range output {
		if len(rec.Key) == 0 {
			gotUnkeyed++
			continue
		}
		k := benchDedupKey{topic: rec.Topic, partition: rec.Partition, key: string(rec.Key)}
		if wantOffset, ok := wantLatest[k]; !ok || rec.Offset != wantOffset {
			b.Fatalf("unexpected record for %+v: got offset %d, want %d", k, rec.Offset, wantOffset)
		}
	}
	if gotUnkeyed != wantUnkeyed {
		b.Fatalf("unkeyed record count mismatch: got %d, want %d", gotUnkeyed, wantUnkeyed)
	}
}
