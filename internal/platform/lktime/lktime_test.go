package lktime

import (
	"testing"
	"time"
)

func TestToday(t *testing.T) {
	for _, c := range []struct {
		utc  string
		want string
	}{
		{"2026-11-29T18:29:00Z", "2026-11-29"}, // 23:59 in Colombo
		{"2026-11-29T18:30:00Z", "2026-11-30"}, // midnight in Colombo
		{"2026-12-31T20:00:00Z", "2027-01-01"},
	} {
		now, _ := time.Parse(time.RFC3339, c.utc)
		if got := Today(now).Format(time.DateOnly); got != c.want {
			t.Errorf("Today(%s) = %s, want %s", c.utc, got, c.want)
		}
	}
}
