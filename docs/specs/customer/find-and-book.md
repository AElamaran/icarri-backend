# BOOK: Find a ride and book a seat

- **Status:** Built: search, ride details, seat map, booking, my bookings, cancel, pay, rating
  (BOOK-18, reviews module) and SOS. `conversation_id` is null until chat; the SOS note isn't stored
  yet (open question 7).
- **Area:** customer
- **Prototype screens:** Rides → Find a Ride (search, results), Ride Details, Select Your Seat, Ride Tracking, Payment
- **Modules:** trips, reviews, chat; payments (for paying)

## Goal

A customer finds a posted trip between two places on a date, books one or more seats (choosing the
seat on vans and buses), follows the trip, pays at the end and rates the driver.

## Endpoints

| Method | Path | Purpose |
|---|---|---|
| GET | /v1/ref/places?query= | Place autocomplete for From / To |
| GET | /v1/ref/vehicle-types | Vehicle filter options (with seat_selection) |
| GET | /v1/customer/trips | Search trips |
| GET | /v1/customer/trips/{tripId} | Ride Details |
| GET | /v1/customer/trips/{tripId}/seats | Seat map |
| POST | /v1/customer/bookings | Book seats |
| GET | /v1/customer/bookings | My bookings (`scope=upcoming` or `past`) |
| GET | /v1/customer/bookings/{bookingId} | Booking and tracking view |
| POST | /v1/customer/bookings/{bookingId}/cancel | Cancel |
| POST | /v1/customer/bookings/{bookingId}/pay | Complete trip & pay |
| POST | /v1/customer/bookings/{bookingId}/rating | Rate the driver |
| POST | /v1/customer/bookings/{bookingId}/sos | Raise an SOS |

## Rules

- **Search** returns `SCHEDULED` trips departing at least 15 minutes from now on the given date
  (Asia/Colombo), from and to the given places (a trip matches when its origin or destination place is
  the given place or within it, e.g. a suburb of Colombo), with at least `seats` seats available
  (default 1), optionally of one vehicle type. Ordered by departure time, keyset paged. The caller's
  own trips are excluded.
- A result shows vehicle type, vehicle name, departure, route labels, price per seat, seats available /
  total, and the driver card (name, rating, verified).
- **Ride Details** adds the plate number and `seat_selection`.
- **Seat map** lists every seat with `seat_no`, `label`, `row`, `col` and `state`: `AVAILABLE`,
  `TAKEN` or `UNAVAILABLE`. It never says who took a seat.
- **Booking:** `trip_id`; `seat_nos` when the trip has seat selection, otherwise `seat_count`; optional
  pickup / drop-off; optional `payment_method` (`WALLET`, `CASH` or `BANK_TRANSFER`, default `CASH`;
  it can be changed when paying). Requires an `Idempotency-Key`. Limits: up to 6 seats per booking
  (configurable). A customer can't book their own trip, or a trip that has departed or is cancelled.
- The booking is created `CONFIRMED` with `payment_status: PENDING` (no prepayment; see the open
  question in [phase-1-map](../phase-1-map.md)). Fare = price per seat × seats, in cents. A chat
  conversation for the booking is opened.
- **Status steps** shown in tracking: `CONFIRMED` (Confirmed) → `DRIVER_EN_ROUTE` (On the way) →
  `DRIVER_ARRIVED` (Arrived) → `ONBOARD` → `COMPLETED`; or `CANCELLED` / `NO_SHOW`.
- **Driver contact:** the driver's phone number is included only while the booking is active
  (`CONFIRMED` to `ONBOARD`).
- **Cancel:** allowed in `CONFIRMED`, `DRIVER_EN_ROUTE` and `DRIVER_ARRIVED`; seats are released at once;
  no fee in Phase 1.
- **Pay:** allowed in `ONBOARD` or `COMPLETED` while `payment_status` is `PENDING` or `FAILED`. The
  customer may change the method. `WALLET` charges the wallet at once → `PAID` (insufficient balance →
  409 `insufficient_funds`, nothing changes). `CASH` / `BANK_TRANSFER` → `CASH_DUE` until the driver
  confirms receipt. Paying an `ONBOARD` booking also completes it. Requires an `Idempotency-Key`.
- A customer whose `cash_payment_allowed` is false (after repeated cash no-shows) must pay by wallet.
- **Rating:** once per booking, 1–5 stars, optional comment up to 1,000 characters, within 7 days of completion.
- **SOS:** while the booking is active; records an alert with the location for the support team.

## Acceptance criteria

- **BOOK-01** Given trips Colombo → Kandy tomorrow (a van with 6 of 15 seats, and a car that is full), when a customer searches Colombo → Kandy for tomorrow, then only the van is returned with `seats_available: 6`.
- **BOOK-02** Given `vehicle_type=CAR`, then only car trips are returned.
- **BOOK-03** Given a trip departing in 10 minutes, then it is not in search results and booking it returns 409 `invalid_state`.
- **BOOK-04** Given a van trip with seat 6 free, when the customer books `seat_nos: [6]`, then 201, status `CONFIRMED`, fare = price per seat, and the seat map shows seat 6 `TAKEN`.
- **BOOK-05** Given seat 6 already taken, when another customer books seat 6, then 409 `seat_unavailable` and nothing is created.
- **BOOK-06** Given two customers booking the last seat at the same moment, then exactly one succeeds.
- **BOOK-07** Given a car trip (no seat selection) with 2 seats left, when booking `seat_count: 3`, then 409 `insufficient_seats`; `seat_count: 2` succeeds and the trip shows 0 available.
- **BOOK-08** Given a seat-selection trip, when booking with `seat_count` instead of `seat_nos`, then 422 `validation_failed`.
- **BOOK-09** Given the same `Idempotency-Key` sent twice with the same body, then the same booking is returned and only one exists; with a different body, then 409 `idempotency_key_reused`.
- **BOOK-10** Given a driver booking their own trip, then 409 `invalid_state`.
- **BOOK-11** Given another customer's booking id, when getting, cancelling or paying it, then 404 `not_found`.
- **BOOK-12** Given a confirmed booking, when the customer cancels, then status `CANCELLED`, `cancelled_by: CUSTOMER`, and the seats are available again.
- **BOOK-13** Given an `ONBOARD` booking of Rs. 850 and a wallet of Rs. 3,450, when paying by `WALLET`, then `payment_status: PAID`, status `COMPLETED`, and the wallet shows Rs. 2,600.
- **BOOK-14** Given a wallet of Rs. 500 and a fare of Rs. 850, when paying by `WALLET`, then 409 `insufficient_funds` and the booking and wallet are unchanged.
- **BOOK-15** Given an `ONBOARD` booking, when paying by `CASH`, then `payment_status: CASH_DUE` until the driver confirms.
- **BOOK-16** Given a `CONFIRMED` booking (not yet onboard), when paying, then 409 `invalid_state`.
- **BOOK-17** Given a booking in `CONFIRMED`, then the response includes the driver's phone; in `COMPLETED`, it does not.
- **BOOK-18** Given a completed booking, when rating 5 stars, then 201; a second rating returns 409 `conflict`; rating a cancelled booking returns 409 `invalid_state`.
- **BOOK-19** Given a driver-mode-only user (no CUSTOMER role), when searching, then 403 `forbidden`.

## Data

`trips.trips`, `trip_seats`, `bookings`, `booking_seats`, `booking_status_history`, `sos_alerts`,
`reviews.ratings`, `chat.conversations`; the Payments service for wallet charges. No schema change.

## Out of scope

Live map and ETA (Realtime service), trip share links, discounts and offers, card payments.
