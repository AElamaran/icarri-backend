# JOBS: Background jobs

- **Status:** Built: the runner, the outbox relay with the activity projector, the dispatch sweep,
  chat closing, purges, weekly payouts and anonymising deleted accounts. Open: questions 11 and 12
  in the [Phase 1 map](../phase-1-map.md) (personal data in the change log; KYC and bank detail retention).
- **Area:** platform (Core API and Payments)
- **Prototype screens:** Home → Recent Activity; no screens of their own
- **Modules:** platform (jobs, outbox), activity, dispatch, chat, payments, identity (with profile,
  trips, dispatch, chat, reviews and activity for anonymising)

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
| `payouts.weekly` (payments) | 1 h | Settles each week that has ended (from Monday 00:00 Sri Lanka time): a `WEEKLY` payout request, or the money carries over |
| `identity.anonymise` | 10 min | Anonymises accounts whose 30-day deletion grace has passed |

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
- **Weekly payouts:** each driver's week is a settlement, kept up to date as earnings come in. Once
  the week has ended it is settled once. When the available amount (earnings − cash commission owed
  − payouts in progress) is at least the minimum payout (Rs. 1,000) and the bank account is verified
  and past its 48-hour cool-down, a `WEEKLY` payout request for the whole available amount is created
  (`PAYOUT_CREATED`); finance approves, sends and pays it exactly like an early payout, with two
  approvers above Rs. 50,000, and money moves only when it is sent. Otherwise the week is
  `CALCULATED` and the money stays available for next week or an early payout
  (`settlement.carried_over` with the reason). A week is never paid twice (one payout per
  settlement in the database). A driver with no earnings in the week that ended has no settlement
  for it, so money left from earlier weeks waits for an early request or a later week.
- **Anonymising:** 30 days after a deletion request, unless the user signed in again, the account
  becomes `ANONYMISED`: phone and email (with their hints and blind indexes) are cleared, so the
  number can sign up afresh as a new account; device models go. Then each module removes what it
  holds: profile (name becomes "Anonymous", photo, saved addresses, emergency contacts), trips (the
  name on their card, pickup and drop-off on their bookings, their cancel reasons), dispatch (ride
  request places renamed "Removed" and rounded to about 1 km), chat (the text of their messages),
  reviews (their comments; stars stay), activity (their feed). All in one transaction, audited as
  `account.anonymise`. Kept, as business and financial records: bookings, trips, fares, ledger and
  payouts, ratings' stars, SOS alerts, driver and vehicle documents, the payout account (questions 10
  and 12). If another module still holds the account up (it shouldn't, since a pending account
  can't book), it stays pending and the job reports it.

## Acceptance criteria

- **JOB-01** Given a seat booking, when the relay runs, then the customer has `BOOKING_CONFIRMED` with action TRACK and the driver `SEAT_BOOKED`; running it again adds nothing.
- **JOB-02** Given a consumer that fails on an event, then the event stays unpublished with one more attempt and a `last_error`; later events still go through, and it is retried on the next run.
- **JOB-03** Given two instances, when both start a job at once, then only one runs it.
- **JOB-04** Given a searching request past its 10 minutes that nobody polls, when the sweep runs, then it is `NO_DRIVER_FOUND` and the customer's activity says so.
- **JOB-05** Given an online driver with no heartbeat for 3 minutes, when the sweep runs, then the shift is closed (`HEARTBEAT_TIMEOUT`).
- **JOB-06** Given an open conversation past `closes_at`, when `chat.close` runs, then it is `CLOSED` with `closed_at`.
- **JOB-07** Given a completed trip, when the relay runs, then each completed passenger has `RIDE_COMPLETED` with action RATE and the driver has `TRIP_COMPLETED` with `passengers`.
- **JOB-08** Given `JOBS_ENABLED=false`, then the program serves requests and runs no jobs.
- **JOB-09** Given a driver with Rs. 8,500 available and a verified account, when their week has ended and `payouts.weekly` runs (twice), then there is one `WEEKLY` payout request of Rs. 8,500 in the finance queue and the week is `PAYOUT_CREATED`; mid-week nothing happens.
- **JOB-10** Given a driver without a ready bank account, when their week is settled, then no payout is made, the week is `CALCULATED` and the money stays available.
- **JOB-11** Given a deletion request 30 days old, when `identity.anonymise` runs, then the account is `ANONYMISED`, its name, addresses, contacts, messages and comments are gone, the booking and fare remain, and the phone number can sign up as a new account.
- **JOB-12** Given a user who signed in again during the grace period, then the job leaves the account alone.

## Data

`platform.outbox_events`, `platform.processed_events`, `platform.idempotency_keys`,
`activity.feed_items`, `dispatch.ride_requests`, `dispatch.ride_request_offers`,
`dispatch.driver_shifts`, `chat.conversations`, `chat.messages`, `payments.settlements`,
`payments.payouts`, `identity.users`, `identity.devices`, `identity.data_subject_requests`, and the
tables anonymising touches. No schema change.

## Out of scope

Pub/Sub, the Notifications service, relaying the Payments outbox (no consumer yet; payouts and
top-ups in Recent Activity need it to reach the Core API), rating items, removing other users'
activity lines that name an anonymised person (they are derived and could be rebuilt), and cleaning
`platform.change_log` (question 11).
