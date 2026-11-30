# HOME: Home screens and recent activity

- **Status:** Built (activity module). Recent Activity is read from `activity.feed_items`, which the
  outbox relay fills from events within seconds ([JOBS](background-jobs.md) lists the item types).
- **Area:** shared (customer and driver modes)
- **Prototype screens:** Home (welcome, role, wallet, service tiles, Recent Activity, header icons)
- **Modules:** activity, trips, dispatch, payments (via the Core API)

## Goal

Home opens with one request per mode and shows what matters now: the wallet, the live trip or
request, and recent activity.

## Endpoints

| Method | Path | Purpose |
|---|---|---|
| GET | /v1/customer/home | Customer Home in one call |
| GET | /v1/driver/home | Driver Home in one call |
| GET | /v1/me/activity | Recent activity, paged (both modes) |

## Rules

- **Customer home:** `greeting_name`, `wallet.balance`, `active_booking` (the next or current booking
  card, or null), `active_ride_request` (or null), `recent_activity` (latest 5),
  `unread_notification_count` (null until the Notifications service exists).
- **Driver home:** the same plus `online` (an open shift), `today` and `this_week` earnings
  (`gross`, `net`, `trip_count`), `next_trip` (the next posted trip or null), `pending_offer_count`.
  Driver home needs the DRIVER role only, so a driver still in onboarding sees it with
  `driver_status` and a call to finish onboarding.
- Activity items carry `type`, `title_key` + `title_params` (the app renders the text in si / ta / en),
  `subject` (`type`, `id`), `action` (`TRACK`, `VIEW`, `VIEW_RECEIPT`, `RATE`, `PAY` or null) and
  `occurred_at`. They are built from events, so they can appear a moment after the action.
- If the Payments service is unavailable, Home still returns, with `wallet` null and a
  `degraded: ["wallet"]` hint, so Home never fails because of one part.

## Acceptance criteria

- **HOME-01** Given a customer with a confirmed booking tomorrow, then `active_booking` shows it with `action: TRACK`.
- **HOME-02** Given a customer with no bookings and no requests, then `active_booking` and `active_ride_request` are null and `recent_activity` is empty.
- **HOME-03** Given a customer, when they call `/v1/driver/home`, then 403 `forbidden`.
- **HOME-04** Given a driver still onboarding, when they call `/v1/driver/home`, then 200 with `driver_status: ONBOARDING`.
- **HOME-05** Given an online driver with 2 pending offers, then `online: true` and `pending_offer_count: 2`.
- **HOME-06** Given 30 activity items, when paging `/v1/me/activity?limit=20`, then 20 items and a `next_cursor`; the next page returns the remaining 10 and no cursor.
- **HOME-07** Given the Payments service is down, then Home returns 200 with `wallet: null` and `degraded` includes `wallet`.

## Data

Reads `activity.feed_items`, `trips.bookings`, `trips.trips`, `dispatch.ride_requests`,
`dispatch.driver_shifts`, `dispatch.ride_request_offers`; the wallet and earnings come from the
Payments service. No schema change.
