// Package dispatch is the Core API module for on-demand ride requests: driver
// shifts (online or offline), ride requests, offers to nearby drivers, and
// matching.
//
// Database: dispatch schema (driver_shifts, ride_requests,
// ride_request_offers, ride_request_status_history).
//
// HTTP: /v1/customer/ride-requests/*, /v1/driver/shift, /v1/driver/shift/location,
// /v1/driver/offers/*.
//
// Rules: an accepted offer becomes an ON_DEMAND trip and its booking through the
// trips module, in the same transaction. Time-based steps (stale shifts, offer and
// request expiry, offering the next driver) run when a request or offers are read,
// until a background worker calls the same refresh on a timer.
//
// It is the first candidate to become its own service when matching load
// grows, so keep its public API narrow and talk to other modules through
// events where possible.
package dispatch
