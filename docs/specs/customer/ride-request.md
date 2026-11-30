# REQ: On-demand ride requests (customer requests, nearby drivers respond)

- **Status:** Built. The `dispatch.sweep` job (every 5 s) expires offers, passes them to the next
  drivers and ends requests past 10 minutes; a poll (the customer's request, or a nearby driver's
  offers) still does the same at once.
- **Area:** customer and driver
- **Prototype screens:** Rides → "Can't find a match? Request a ride now", my request card; driver Incoming Ride Requests
- **Modules:** dispatch, trips

## Goal

When no posted trip fits, a customer asks nearby online drivers for a ride. Drivers see the request,
quote and accept, or reject. The first acceptance turns it into a trip and a booking.

## Endpoints

| Method | Path | Purpose |
|---|---|---|
| POST | /v1/customer/ride-requests | Send a request to nearby drivers |
| GET | /v1/customer/ride-requests/{requestId} | Request status (my request card) |
| POST | /v1/customer/ride-requests/{requestId}/cancel | Cancel while searching |
| GET | /v1/driver/offers | Requests offered to me |
| POST | /v1/driver/offers/{offerId}/accept | Accept, with my quote |
| POST | /v1/driver/offers/{offerId}/reject | Reject |

## Rules

- **Request:** vehicle type, pickup and drop-off (label + coordinates, optional place id), passengers
  (default 1, up to the type's capacity), optional `offered_fare`, optional `scheduled_for` (null =
  as soon as possible, at most 7 days ahead), `payment_method` (default `CASH`). Needs an
  `Idempotency-Key`. One active request per customer.
- The request searches for 10 minutes (`expires_at`). Offers go to up to 5 nearest online drivers
  within 3 km of the pickup (configurable), with a matching approved vehicle on their shift and no
  live trip. Each offer waits 60 seconds; when an offer is rejected or expires, the next nearest driver
  gets one. If no driver accepts in time, the request ends `NO_DRIVER_FOUND`.
- **Accept:** the driver sends `quoted_fare` unless the customer offered a fare, in which case
  accepting agrees to it. The first acceptance wins: the request becomes `ACCEPTED`, other offers are
  `WITHDRAWN`, and an `ON_DEMAND` trip plus a `CONFIRMED` booking are created for the customer at the
  agreed fare. From then on, the customer follows it with the booking endpoints
  ([BOOK](find-and-book.md)) and the driver with the trip endpoints ([TRIP](../driver/post-and-run-trips.md)).
- **Status labels:** `SEARCHING` "Waiting for a driver…", `ACCEPTED` "Driver accepted — tracking
  started", `NO_DRIVER_FOUND` "No driver available right now", plus `CANCELLED` and `EXPIRED`.
- The customer sees the driver card and quote only after acceptance. Drivers see the customer's first
  name and initial, pickup, drop-off, passengers, distance to pickup, offered fare and payment method,
  never the phone number before accepting.

## Acceptance criteria

- **REQ-01** Given an online driver 1 km away with an approved car, when a customer requests a car, then the request is `SEARCHING` and that driver's `/v1/driver/offers` lists it.
- **REQ-02** Given a driver 5 km away, or offline, or with a van, then they get no offer for a car request.
- **REQ-03** Given a customer with a request still searching, when they create another, then 409 `active_request_exists`.
- **REQ-04** Given no `offered_fare`, when the driver accepts without `quoted_fare`, then 422 `validation_failed`; with `quoted_fare: 120000`, then the request is `ACCEPTED`, the agreed fare is Rs. 1,200, and the customer's request shows `booking_id`.
- **REQ-05** Given two drivers accepting the same request at once, then one wins and the other gets 409 `offer_unavailable`.
- **REQ-06** Given a driver rejects, then the next nearest eligible driver receives an offer.
- **REQ-07** Given no acceptance within 10 minutes, then the request is `NO_DRIVER_FOUND` and pending offers are `EXPIRED`.
- **REQ-08** Given a searching request, when the customer cancels, then it is `CANCELLED` and offers are `WITHDRAWN`; cancelling an accepted request returns 409 `invalid_state` (cancel the booking instead).
- **REQ-09** Given another driver's offer id, when accepting it, then 404 `not_found`.
- **REQ-10** Given a driver who is not approved, when listing offers, then 403 `driver_not_approved`.

## Data

`dispatch.ride_requests`, `ride_request_offers`, `ride_request_status_history`, `driver_shifts`;
`trips.trips` (kind `ON_DEMAND`), `trips.bookings`. No schema change.

## Out of scope

Pushing offers to drivers instantly (drivers poll every 10 seconds until the Realtime service lands),
customer approval of quotes (open question 3), surge pricing.
