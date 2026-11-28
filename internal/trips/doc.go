// Package trips is the Core API module for scheduled trips and seat bookings.
// Drivers publish trips, customers search, hold and book seats, and both
// follow the trip through to completion. It also serves the Home cards, trip
// share links and SOS alerts.
//
// Database: trips schema (trips, trip_seats, bookings, booking_seats,
// trip_status_history, booking_status_history, user_cards, trip_share_links,
// sos_alerts) and ref.places.
//
// HTTP: /v1/customer/trips/*, /v1/customer/bookings/*, /v1/driver/trips/*.
//
// Rules: a booking that takes money is a saga. Hold the seats (HELD), ask
// Payments to hold the funds with the booking's idempotency key, then mark it
// CONFIRMED, or release the seats on failure or expiry. The database prevents
// double-booking a seat (exclusion and unique constraints); do not rely on
// application locks for it.
package trips
