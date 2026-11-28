package ratelimit

import (
	"context"
	"testing"
	"time"
)

func TestMemoryWindow(t *testing.T) {
	now := time.Date(2026, 9, 3, 1, 0, 0, 0, time.UTC)
	m := NewMemory()
	m.Now = func() time.Time { return now }
	ctx := context.Background()

	for i := 1; i <= 3; i++ {
		if n, _, _ := m.Hit(ctx, "otp:phone:abc", time.Hour); n != i {
			t.Fatalf("hit %d counted %d", i, n)
		}
	}
	if n, ra, _ := m.Count(ctx, "otp:phone:abc"); n != 3 || ra != time.Hour {
		t.Fatalf("count %d retry %v", n, ra)
	}
	now = now.Add(time.Hour)
	if n, _, _ := m.Count(ctx, "otp:phone:abc"); n != 0 {
		t.Fatalf("window should have ended, count %d", n)
	}
	if n, _, _ := m.Hit(ctx, "otp:phone:abc", time.Hour); n != 1 {
		t.Fatalf("new window starts at 1, got %d", n)
	}
}
