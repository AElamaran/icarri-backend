# TRIP: Driver goes online, posts trips and runs them

- **Status:** Built in part: posting, postings list, trip detail with passengers, start / depart /
  complete / cancel, arrived / onboard / no-show, cash received, and going online with heartbeats
  (TRIP-01 to TRIP-03; a stale shift closes when read, and the `dispatch.sweep` job closes it within seconds), rating passengers and SOS.
- **Area:** driver
- **Prototype screens:** Rides → Post Availability (online switch, post form, Your Active Postings, View Seat Map); Profile → Driver tools
- **Modules:** dispatch, trips, fleet; payments (cash confirmation)

## Goal

An approved driver goes online to receive requests, posts seats on a planned trip, sees who booked,
and moves each passenger and the trip through their statuses until everyone has paid.

## Endpoints

| Method | Path | Purpose |
|---|---|---|
| GET | /v1/driver/shift | Am I online? |
| PUT | /v1/driver/shift | Go online (with vehicle and location) or offline |
| PUT | /v1/driver/shift/location | Location heartbeat while online |
| POST | /v1/driver/trips | Post availability |
| GET | /v1/driver/trips | My trips (`scope=upcoming` or `past`) |
| GET | /v1/driver/trips/{tripId} | Trip with seat map and passengers |
| POST | /v1/driver/trips/{tripId}/start | Start boarding (passengers see "On the way") |
| POST | /v1/driver/trips/{tripId}/depart | Leave with the boarded passengers |
| POST | /v1/driver/trips/{tripId}/complete | Finish the trip |
| POST | /v1/driver/trips/{tripId}/cancel | Cancel the trip |
| POST | /v1/driver/bookings/{bookingId}/arrived | At this passenger's pickup |
| POST | /v1/driver/bookings/{bookingId}/onboard | Passenger is on board |
| POST | /v1/driver/bookings/{bookingId}/no-show | Passenger didn't come |
| POST | /v1/driver/bookings/{bookingId}/payment-received | Cash or bank transfer received |
| POST | /v1/driver/bookings/{bookingId}/rating | Rate the passenger |
| POST | /v1/driver/bookings/{bookingId}/sos | Raise an SOS about a passenger or the trip (an SOS always belongs to a booking) |

## Rules

- All endpoints need an **approved** driver (403 `driver_not_approved` otherwise).
- **Online:** choose one of my approved vehicles and send my location. One open shift at a time.
  While online, send a location heartbeat every 30 seconds; after 3 minutes without one the shift
  closes (`HEARTBEAT_TIMEOUT`). Going offline closes it (`MANUAL`).
- **Post a trip:** vehicle (approved, mine or assigned to me), origin and destination (place id, or
  label + coordinates), departure (at least 30 minutes ahead, at most 60 days), optional estimated
  arrival (otherwise estimated from distance at 40 km/h plus 15 minutes), seats (1 to the vehicle's
  capacity), price per seat (Rs. 50 to Rs. 100,000), optional notes. Needs an `Idempotency-Key`.
  Seats come from the vehicle's seat layout when its type has seat selection; otherwise seats 1..n.
  A driver or vehicle can't have two live trips that overlap in time (409 `trip_overlap`).
- **Postings list** shows route, departure, vehicle, price, `seats_booked` / `seats_total`, balance, and
  a display status: `ACTIVE`, `FULL`, `BOARDING`, `IN_PROGRESS`, `COMPLETED` or `CANCELLED`.
- **Trip detail** shows the seat map plus passengers: first name and initial, seats, pickup, booking
  status, payment method and status, and the phone number while the booking is active.
- **Lifecycle:** `start` is allowed from 60 minutes before departure: trip `SCHEDULED` → `BOARDING`, and
  confirmed bookings → `DRIVER_EN_ROUTE`. Per passenger: `arrived` → `DRIVER_ARRIVED`, `onboard` →
  `ONBOARD`, `no-show` (from `DRIVER_ARRIVED`, or 10 minutes after departure) → `NO_SHOW`. `depart`:
  `BOARDING` → `IN_PROGRESS`, allowed once every booking is `ONBOARD`, `NO_SHOW` or `CANCELLED`.
  `complete`: `IN_PROGRESS` → `COMPLETED`, and `ONBOARD` bookings → `COMPLETED`.
- **Cancel:** before `IN_PROGRESS`, with a reason; all active bookings are cancelled by `DRIVER` and
  the passengers are told (the notification is sent once Notifications exists).
- **Payment received:** for `CASH` or `BANK_TRANSFER` bookings in `CASH_DUE` → `CASH_COLLECTED`; the
  earning is recorded and the platform's commission is added to what the driver owes ([PAY](../shared/wallet-and-earnings.md)).
- **Rating the passenger:** the same rules as customers rating drivers.

## Acceptance criteria

- **TRIP-01** Given an approved driver with an approved van, when they go online with a location, then `GET /v1/driver/shift` shows online with that vehicle.
- **TRIP-02** Given a vehicle that is not approved, when going online with it, then 409 `invalid_state`.
- **TRIP-03** Given an online driver who sends no heartbeat for 3 minutes, then the shift closes with `HEARTBEAT_TIMEOUT` and no new offers reach them.
- **TRIP-04** Given an approved 15-seat van with a seat layout, when posting Colombo → Kandy tomorrow 06:30 at Rs. 850 for 15 seats, then 201 and the trip detail lists 15 seats, all `AVAILABLE`.
- **TRIP-05** Given departure in 20 minutes, then 422 `validation_failed` on `departure_at`.
- **TRIP-06** Given 16 seats on a 15-seat van, then 422 `validation_failed` on `seats_total`.
- **TRIP-07** Given a trip already posted 06:30–10:00, when posting another with the same vehicle at 08:00, then 409 `trip_overlap`.
- **TRIP-08** Given 9 of 15 seats booked, then the postings list shows `seats_booked: 9`, balance 6, status `ACTIVE`; with 15 booked, status `FULL`.
- **TRIP-09** Given a trip 2 hours before departure, when starting it, then 409 `invalid_state`; 30 minutes before, then the trip is `BOARDING` and its confirmed bookings show "On the way".
- **TRIP-10** Given a boarding trip with one passenger still `DRIVER_EN_ROUTE`, when departing, then 409 `invalid_state`; after marking them `ONBOARD`, departing works.
- **TRIP-11** Given an in-progress trip, when completing it, then the trip and its `ONBOARD` bookings are `COMPLETED`.
- **TRIP-12** Given a scheduled trip with 3 bookings, when the driver cancels it, then all 3 bookings are `CANCELLED` with `cancelled_by: DRIVER`.
- **TRIP-13** Given a `CASH_DUE` booking of Rs. 850, when the driver confirms payment received, then it is `CASH_COLLECTED`, the driver's week shows gross Rs. 850, and the driver owes Rs. 127.50 commission (15%).
- **TRIP-14** Given another driver's trip or booking id, when acting on it, then 404 `not_found`.
- **TRIP-15** Given a driver in `ONBOARDING`, when posting a trip, then 403 `driver_not_approved`.

## Data

`dispatch.driver_shifts`, `trips.trips`, `trip_seats`, `bookings`, `booking_seats`, status
histories, `fleet.vehicles`, `fleet.vehicle_drivers`, `fleet.seat_layout_seats`; the Payments service
for earnings. No schema change.

## Out of scope

Editing a posted trip (cancel and post again), recurring trips, live location sharing.
