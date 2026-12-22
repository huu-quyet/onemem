package retrieve

import (
	"testing"
	"time"
)

func BenchmarkParseTimeRange(b *testing.B) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	for range b.N {
		ParseTimeRange("which database does the orchard gateway service use for its session store", now)
	}
}
