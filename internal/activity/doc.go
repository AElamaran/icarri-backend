// Package activity is the Core API module for the Home screen's "Recent
// Activity" list. It is a read model: it is built from events (bookings,
// payments, payouts, reviews), never written by a user request.
//
// Database: activity schema (feed_items).
//
// HTTP: /v1/customer/activity and /v1/driver/activity, keyset paginated.
//
// Rules: a feed item can be rebuilt from its source events at any time, so it
// must never be the only copy of anything.
package activity
