# JOBS: Background jobs

- **Status:** Built in part. Built: the runner, the outbox relay with the activity projector, the
  dispatch sweep, chat closing and purges. Next step: weekly payouts and anonymising deleted accounts.
- **Area:** platform (Core API and Payments)
- **Prototype screens:** Home → Recent Activity; no screens of their own
- **Modules:** platform (jobs, outbox), activity, dispatch, chat; next: payments, identity, profile

## Goal

Time-based rules happen on time even when nobody is looking, and Recent Activity fills from events.
See [ADR 0008](../../adr/0008-background-jobs-in-process-with-advisory-locks.md) for how jobs run.

## Jobs

| Job | Every | What it does |
|---|---|---|
| `outbox.relay` (core) | 2 s | Hands unpublished outbox events, oldest first, to the consumers; marks them published |
| `dispatch.sweep` | 5 s | Refreshes searching ride requests (expire offers, offer the next drivers, end after 10 minutes); closes shifts silent for 3 minutes |
| `chat.close` | 1 min | Closes conversations past `closes_at`; deletes messages older than 180 days |
| `platform.purge` (core) | 1 h | Deletes published outbox rows older than 7 days, processed events older than 14 days, expired idempotency keys |
| `payouts.weekly` (payments) | next step | Mondays: a payout request for each driver with enough available earnings |
| `identity.anonymise` | next step | Anonymises accounts 30 days after a deletion request |

## Rules

- A job runs on one instance at a time (advisory lock); runs are idempotent and batched (at most 200
  rows per batch), so a cut-short run continues next time.
- The relay processes each event in its own transaction: each consumer claims it in
  `platform.processed_events` and writes its result in the same transaction, so an event is applied
  once per consumer. A failing event gets `publish_attempts + 1` and `last_error` (a code, never
  personal data), is retried on later runs, and after 10 attempts is left for investigation and logged.
- Activity items are built from the event and the current booking or trip details; the payload
  carries ids only. Money goes in `title_params` as `amount_cents` and `currency`, and the app
  formats it. Dates are Sri Lanka dates (`date`: `2026-09-03`).
- Items per event:

| Event | Customer gets | Driver gets |
|---|---|---|
| `booking.confirmed` (seat booking) | `BOOKING_CONFIRMED`, TRACK | `SEAT_BOOKED` on the trip, VIEW |
| `booking.confirmed` (from a ride request) | `RIDE_ACCEPTED`, TRACK | — |
| `booking.cancelled` (by the customer) | `BOOKING_CANCELLED`, VIEW | `PASSENGER_CANCELLED` on the trip, VIEW |
| `trip.cancelled` | `TRIP_CANCELLED` for each cancelled booking, VIEW | `TRIP_CANCELLED` on the trip, VIEW |
| `booking.no_show` | `BOOKING_NO_SHOW`, VIEW | — |
| `trip.completed` | `RIDE_COMPLETED` for each completed booking, RATE | `TRIP_COMPLETED` on the trip, VIEW |
| `booking.payment_paid`, `booking.cash_collected` | `PAYMENT_MADE`, VIEW_RECEIPT | `PAYMENT_RECEIVED` (cash only), no action |
| `ride_request.no_driver_found` | `NO_DRIVER_FOUND` on the request, no action | — |

  `title_key` is `activity.` plus the type in lower case (`activity.booking_confirmed`). Params:
  `from`, `to`, `date`, and where they apply `seats`, `name` (the other party as on bookings),
  `amount_cents`, `currency`, `passengers`. Other events (posted, boarding, departed, ratings,
  payouts) add no items yet.
- Every run uses the SYSTEM actor, so history rows and the change log show it.

## Acceptance criteria

- **JOB-01** Given a seat booking, when the relay runs, then the customer has `BOOKING_CONFIRMED` with action TRACK and the driver `SEAT_BOOKED`; running it again adds nothing.
- **JOB-02** Given a consumer that fails on an event, then the event stays unpublished with one more attempt and a `last_error`; later events still go through, and it is retried on the next run.
- **JOB-03** Given two instances, when both start a job at once, then only one runs it.
- **JOB-04** Given a searching request past its 10 minutes that nobody polls, when the sweep runs, then it is `NO_DRIVER_FOUND` and the customer's activity says so.
- **JOB-05** Given an online driver with no heartbeat for 3 minutes, when the sweep runs, then the shift is closed (`HEARTBEAT_TIMEOUT`).
- **JOB-06** Given an open conversation past `closes_at`, when `chat.close` runs, then it is `CLOSED` with `closed_at`.
- **JOB-07** Given a completed trip, when the relay runs, then each completed passenger has `RIDE_COMPLETED` with action RATE and the driver has `TRIP_COMPLETED` with `passengers`.
- **JOB-08** Given `JOBS_ENABLED=false`, then the program serves requests and runs no jobs.

## Data

`platform.outbox_events`, `platform.processed_events`, `platform.idempotency_keys`,
`activity.feed_items`, `dispatch.ride_requests`, `dispatch.ride_request_offers`,
`dispatch.driver_shifts`, `chat.conversations`, `chat.messages`. No schema change.

## Out of scope

Pub/Sub, the Notifications service, Payments events in Recent Activity (payouts, top-ups: they need
the Payments outbox to reach the Core API), rating items.
