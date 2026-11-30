package idempotency_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/dbtest"
	"github.com/icarri/icarri-backend/internal/platform/idempotency"
)

// TestPurgeAgainstPostgres: the platform.purge job deletes expired keys and keeps live ones.
func TestPurgeAgainstPostgres(t *testing.T) {
	pool := dbtest.Core(t)
	store := idempotency.NewPGStore(pool)
	ctx := context.Background()
	user := uuid.New()
	expired := idempotency.Key{UserID: user, Scope: "POST /v1/customer/bookings", Value: "old"}
	live := idempotency.Key{UserID: user, Scope: "POST /v1/customer/bookings", Value: "new"}
	if _, err := store.Begin(ctx, expired, []byte("h"), -time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Begin(ctx, live, []byte("h"), time.Hour); err != nil {
		t.Fatal(err)
	}
	if n, err := store.Purge(ctx, time.Now(), 100000); err != nil || n < 1 {
		t.Fatalf("purge: %d %v", n, err)
	}
	var left []string
	rows, err := pool.Query(ctx, `SELECT idem_key FROM platform.idempotency_keys WHERE user_id = $1`, user)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatal(err)
		}
		left = append(left, k)
	}
	if len(left) != 1 || left[0] != "new" {
		t.Fatalf("left: %v", left)
	}
}
