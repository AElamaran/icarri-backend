// Package dispatch is the Core API module for on-demand ride requests: driver
// shifts (online or offline), ride requests, offers to nearby drivers, and
// matching.
//
// Database: dispatch schema (driver_shifts, ride_requests,
// ride_request_offers, ride_request_status_history).
//
// HTTP: /v1/customer/ride-requests/*, /v1/driver/shifts/*,
// /v1/driver/offers/*.
//
// It is the first candidate to become its own service when matching load
// grows, so keep its public API narrow and talk to other modules through
// events where possible.
package dispatch
