// Package activity is the Core API module for Home: Home for each mode in one
// call (put together from trips, dispatch, profile and the Payments service),
// and the "Recent Activity" list. Recent Activity is a read model built from
// events (bookings, trips, payments, ride requests), never written by a user
// request: the outbox relay hands events to the Projector, which adds items.
//
// Database: activity schema (feed_items).
//
// HTTP: /v1/customer/home, /v1/driver/home, /v1/me/activity (keyset paginated).
//
// Rules: a feed item can be rebuilt from its source events at any time, so it
// must never be the only copy of anything.
package activity
