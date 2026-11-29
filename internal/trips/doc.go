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
// Rules: in Phase 1 a booking is CONFIRMED at once and paid at the end of the
// ride (specs BOOK and TRIP): by wallet through the Payments service (charged
// first, with the request's idempotency key, then recorded here), or by cash
// that the driver confirms. HELD and EXPIRED are kept for prepaid bookings.
// The database prevents double-booking a seat, overselling and overlapping
// trips (unique, check and exclusion constraints); application locks on the
// trip row only make the answers clearer, never the safety.
//
// Driver and passenger cards (trips.user_cards) are copied from the profile
// module when a driver posts or a customer books, so search results and
// passenger lists need no call per row.
package trips
