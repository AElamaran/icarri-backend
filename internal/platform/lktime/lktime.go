// Package lktime is Sri Lanka's time: UTC+05:30 all year (no daylight saving). Business days,
// earnings weeks and document expiry dates are counted in it.
package lktime

import "time"

// Zone is Asia/Colombo. A fixed zone needs no time zone database on the host.
var Zone = time.FixedZone("Asia/Colombo", 5*60*60+30*60)

// Today returns the current date in Sri Lanka as midnight UTC, the same form PostgreSQL `date`
// values and the contract's `format: date` fields decode to, so dates compare directly.
func Today(now time.Time) time.Time {
	return Date(now.In(Zone))
}

// Date drops the time of day, keeping t's calendar date as midnight UTC.
func Date(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}
