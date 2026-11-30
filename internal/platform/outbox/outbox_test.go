package outbox_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/dbtest"
	"github.com/icarri/icarri-backend/internal/platform/outbox"
)

type consumer struct {
	name string
	seen map[string]int
	fail map[string]bool
}

func (c *consumer) Name() string { return c.name }
func (c *consumer) Handle(_ context.Context, e outbox.Event) error {
	if c.fail[e.Type] {
		return errors.New("not today")
	}
	c.seen[e.Type]++
	return nil
}

// TestRelay: each consumer gets an event once; a failing event counts an attempt, doesn't hold up
// the next, is retried, and is given up after MaxAttempts (JOB-01, JOB-02).
func TestRelay(t *testing.T) {
	store := &outbox.Memory{}
	a := &consumer{name: "a", seen: map[string]int{}, fail: map[string]bool{}}
	b := &consumer{name: "b", seen: map[string]int{}, fail: map[string]bool{"bad.event": true}}
	relay := outbox.NewRelay(db.NoTx{}, store, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), a, b)
	ctx := context.Background()
	store.Add("trips", "booking", uuid.New(), "bad.event", []byte(`{}`))
	store.Add("trips", "booking", uuid.New(), "good.event", []byte(`{}`))
	pending, _ := store.Pending(ctx, outbox.MaxAttempts, 10)
	bad := pending[0].ID

	for i := 0; i < 2; i++ {
		if err := relay.Run(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if a.seen["good.event"] != 1 || b.seen["good.event"] != 1 {
		t.Fatalf("delivered once: %v %v", a.seen, b.seen)
	}
	if n, reason := store.Attempts(bad); n != 2 || reason != "b failed" {
		t.Fatalf("JOB-02 attempts: %d %q", n, reason)
	}
	if left := store.Unpublished(); len(left) != 1 || left[0] != "bad.event" {
		t.Fatalf("unpublished: %v", left)
	}
	b.fail["bad.event"] = false
	if err := relay.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if len(store.Unpublished()) != 0 || b.seen["bad.event"] != 1 {
		t.Fatalf("retried: %v %v", store.Unpublished(), b.seen)
	}

	store.Add("trips", "booking", uuid.New(), "hopeless.event", []byte(`{}`))
	b.fail["hopeless.event"] = true
	for i := 0; i < outbox.MaxAttempts+2; i++ {
		_ = relay.Run(ctx)
	}
	if b.seen["hopeless.event"] != 0 {
		t.Fatal("delivered")
	}
	if p, _ := store.Pending(ctx, outbox.MaxAttempts, 10); len(p) != 0 {
		t.Fatalf("given up after %d attempts: %v", outbox.MaxAttempts, p)
	}
}

// TestPGStoreAgainstPostgres runs the relay's queries on a real database as msr_core_app.
func TestPGStoreAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	store := outbox.NewPGStore(pool)
	ctx := context.Background()
	var id uuid.UUID
	if err := pool.QueryRow(ctx, `
		INSERT INTO platform.outbox_events (module, aggregate_type, aggregate_id, event_type, payload)
		VALUES ('trips', 'booking', $1, 'booking.confirmed', '{"booking_id": "x"}') RETURNING id`, uuid.New()).Scan(&id); err != nil {
		t.Fatal(err)
	}
	pending, err := store.Pending(ctx, outbox.MaxAttempts, 100000)
	if err != nil || !hasEvent(pending, id) {
		t.Fatalf("pending: %v %v", pending, err)
	}
	if err := store.MarkFailed(ctx, id, "a failed"); err != nil {
		t.Fatal(err)
	}
	if p, _ := store.Pending(ctx, 1, 100000); hasEvent(p, id) {
		t.Fatal("past its attempts")
	}
	tx := db.Pool{Pool: pool}
	if err := tx.InTx(ctx, func(ctx context.Context) error {
		first, err := store.Claim(ctx, "test.consumer", id)
		if err != nil || !first {
			t.Errorf("claim: %v %v", first, err)
		}
		if again, err := store.Claim(ctx, "test.consumer", id); err != nil || again {
			t.Errorf("claim again: %v %v", again, err)
		}
		return store.MarkPublished(ctx, id)
	}); err != nil {
		t.Fatal(err)
	}
	if p, _ := store.Pending(ctx, outbox.MaxAttempts, 100000); hasEvent(p, id) {
		t.Fatal("still pending after publishing")
	}
	if n, err := store.Purge(ctx, time.Now().Add(15*24*time.Hour), 100000); err != nil || n < 2 {
		t.Fatalf("purge: %d %v", n, err)
	}
}

func hasEvent(events []outbox.Event, id uuid.UUID) bool {
	for _, e := range events {
		if e.ID == id {
			return true
		}
	}
	return false
}
