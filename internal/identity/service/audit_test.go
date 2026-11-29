package service

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/icarri/icarri-backend/internal/platform/audit"
)

// fakeLog is an audit log whose entries all share one instant, the hard case for merging.
type fakeLog struct{ ids []int64 }

func (f fakeLog) read(_ context.Context, _ audit.Filter, before *audit.Cursor, limit int, at time.Time) []audit.Stored {
	var out []audit.Stored
	for _, id := range slices.Backward(f.ids) {
		s := audit.Stored{ID: id, OccurredAt: at, ActorKind: "STAFF", Action: "x"}
		if before != nil && !(at.Before(before.At) || at.Equal(before.At) && (before.AtInclusive || id < before.ID)) {
			continue
		}
		if len(out) < limit {
			out = append(out, s)
		}
	}
	return out
}

// TestAuditLogMergesTies pages one and two entries at a time through two logs whose entries all
// share an instant: the Core API's come first, then the Payments service's, each once.
func TestAuditLogMergesTies(t *testing.T) {
	at := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	core, payments := fakeLog{ids: []int64{1, 2, 3}}, fakeLog{ids: []int64{7, 8}}
	l := &AuditLog{sources: []source{
		{name: "core", rank: 1, read: func(ctx context.Context, f audit.Filter, b *audit.Cursor, n int) ([]audit.Stored, error) {
			return core.read(ctx, f, b, n, at), nil
		}},
		{name: "payments", rank: 0, read: func(ctx context.Context, f audit.Filter, b *audit.Cursor, n int) ([]audit.Stored, error) {
			return payments.read(ctx, f, b, n, at), nil
		}},
	}}
	want := []int64{3, 2, 1, 8, 7}
	for _, size := range []int{1, 2, 10} {
		var got []int64
		cursor := ""
		for range 10 {
			page, next, err := l.Entries(context.Background(), audit.Filter{}, size, cursor)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range page {
				got = append(got, e.ID)
			}
			if next == "" {
				break
			}
			cursor = next
		}
		if !slices.Equal(got, want) {
			t.Fatalf("pages of %d: %v, want %v", size, got, want)
		}
	}
	if _, _, err := l.Entries(context.Background(), audit.Filter{}, 1, "garbage"); err == nil {
		t.Fatal("a bad cursor was accepted")
	}
}
