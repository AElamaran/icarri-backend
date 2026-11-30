# Handover guide for app developers (mobile and web)

Everything needed to build the Icarri apps against the API, before and after the backend is running.

## 1. What you get

| What | Where |
|---|---|
| The API contract: every endpoint, request, response, error and example | `contracts/openapi/openapi.yaml` (generated; read-only) |
| Which screen uses which endpoint | `docs/specs/phase-1-map.md` |
| What each feature must do, with numbered acceptance criteria | `docs/specs/` |
| The clickable prototype | `docs/product/prototype.html` |

The contract is the source of truth. If a screen needs something the contract doesn't have, ask the
backend team to change the contract first. Never guess a field.

## 2. Run the mock server (no backend needed)

Needs Node 22+. From the icarri-backend folder:

```bash
npx -y @stoplight/prism-cli@5.16.0 mock contracts/openapi/openapi.yaml -p 4010 -h 0.0.0.0
```

It answers every endpoint with the contract's examples (Ishan's booking on Nimal's van, Colombo →
Kandy, seat 6) and checks your requests: a missing field, a missing token or a missing
`Idempotency-Key` gets the same error the real server would return.

| Tip | How |
|---|---|
| See an error screen | add the header `Prefer: code=409` (or 404, 422, 503, ...) |
| Get varied fake data instead of the fixed examples | start Prism with `-d` |
| Any token works on the mock | send `Authorization: Bearer test` |

## 3. Base URLs

| Situation | Base URL |
|---|---|
| Mock, Android emulator | `http://10.0.2.2:4010` |
| Mock, phone on the same Wi-Fi | `http://<PC IP address>:4010` |
| Local backend, Android emulator | `http://10.0.2.2:8080` |
| Local backend, phone on the same Wi-Fi | `http://<PC IP address>:8080` |

Keep the base URL in config (`EXPO_PUBLIC_API_BASE_URL`), never in code.

## 4. Generate the API client

Generate types and a client from the contract; never hand-write API types. A light, well-supported
choice for both React Native and Next.js:

```bash
npx openapi-typescript <path>/contracts/openapi/openapi.yaml -o src/api/generated/schema.ts
```

Then call the API with `openapi-fetch` using those types. Regenerate whenever the contract changes;
the generated folder is git-ignored in the app repositories.

## 5. Sign-in

1. `POST /v1/auth/otp/request` with `{ "phone": "+94771234567" }`. Normalise what the user types
   ("077 123 4567") to `+947XXXXXXXX` first.
2. `POST /v1/auth/otp/verify` with the phone, the code, `role` (CUSTOMER or DRIVER, from "I am a"),
   the device info and the accepted Terms and Privacy versions (`GET /v1/ref/legal-documents`).
3. **OTP is bypassed for now** on local and test servers (`delivery: "BYPASS"`): the code is **1234**.
   Build the real two-step screens anyway; SMS is switched on later with no app change.
4. **First sign-in only:** if `me.profile_complete` is false, show "What's your name?" and save it
   with `PATCH /v1/me` `{ "full_name": "..." }`. Until then, customer and driver endpoints answer
   403 `profile_incomplete`.
5. Store the tokens in secure storage (`expo-secure-store` on mobile; `HttpOnly` cookies on web).
6. The access token lasts 15 minutes. On a 401, call `POST /v1/auth/token/refresh` **once**, then retry
   the request. Refresh tokens are single use. If the refresh fails, sign the user out.
7. `POST /v1/auth/logout` on Log Out.
8. Logout and suspension take effect at once, not when the access token expires: any signed-in call
   can answer 401 `session_revoked` (sign the user out; don't refresh) or 403 `account_suspended`
   (show the message and sign out; the user can't sign in again until support reactivates them).

## 6. Modes: customer and driver

After sign-in, read `GET /v1/me`:

- `modes.customer` true: customer screens available (Home uses `GET /v1/customer/home`).
- `modes.driver` null: show "Become a driver", which calls `POST /v1/me/driver-application` and opens onboarding.
- `modes.driver.status` not `APPROVED`: show onboarding (`GET /v1/driver/onboarding`), not driver tools.
- `APPROVED`: driver screens available (Home uses `GET /v1/driver/home`).

The switch only changes what the app shows. The server checks every request, so never send a user
id, driver id or role.

### Driver onboarding (documents and vehicles)

1. `GET /v1/driver/onboarding` shows the checklist: NIC, driving licence, vehicle.
2. For each file: `POST /v1/driver/uploads` with `purpose`, `content_type`, `size_bytes`, then `PUT` the
   file's bytes to `upload_url` with exactly the returned `headers`, within 10 minutes. No bearer token
   on the `PUT`: the URL is already signed.
3. Register the uploads: `POST /v1/driver/onboarding/documents` (NIC, licence) or
   `POST /v1/driver/vehicles/{id}/documents` (registration, revenue licence, insurance). Front and back
   are two `upload_ids`; a PDF is one.
4. Add the vehicle with `POST /v1/driver/vehicles`, then submit it: `POST /v1/driver/vehicles/{id}/submit`.
5. Submit the driver: `POST /v1/driver/onboarding/submit`. A 409 `onboarding_incomplete` lists what is
   missing in `errors` (the `field` is the checklist key).

Locally the upload URL points at MinIO on `localhost:9000`. From an Android emulator, ask the backend
developer to set `OBJECT_STORE_PUBLIC_ENDPOINT=10.0.2.2:9000`; from a phone, the computer's LAN address.

### Bookings and trips

- Drive the buttons from `allowed_actions` on bookings, trips and passengers; the server checks
  every step again. A booking is `CONFIRMED` at once and paid at the end (`POST .../pay`).
- `conversation_id` on a booking (and on each passenger) is its chat; it is set once the booking is
  confirmed. `my_rating` is set once the user has rated; show
  the Rate button only when `allowed_actions` has `RATE` (completed in the last 7 days, not rated).
- SOS is offered while a booking is active; show the returned `emergency_number` (119) as well.
- Recent Activity on Home and `/v1/me/activity` fills a few seconds after each action (it is built
  from events). Translate `title_key` in si / ta / en with `title_params`; drive the button from
  `action`. Types and params so far (more types may come; show unknown ones with a generic line):

  | `type` | Who | `title_params` | `action` |
  |---|---|---|---|
  | `BOOKING_CONFIRMED` | customer | from, to, date, seats | TRACK |
  | `RIDE_ACCEPTED` | customer | from, to, date, name | TRACK |
  | `SEAT_BOOKED` | driver | from, to, date, seats, name | VIEW |
  | `BOOKING_CANCELLED` | customer | from, to, date | VIEW |
  | `PASSENGER_CANCELLED` | driver | from, to, date, name | VIEW |
  | `TRIP_CANCELLED` | both | from, to, date | VIEW |
  | `BOOKING_NO_SHOW` | customer | from, to, date | VIEW |
  | `RIDE_COMPLETED` | customer | from, to, date | RATE |
  | `TRIP_COMPLETED` | driver | from, to, date, passengers | VIEW |
  | `PAYMENT_MADE` | customer | from, to, date, amount_cents, currency | VIEW_RECEIPT |
  | `PAYMENT_RECEIVED` | driver | from, to, date, amount_cents, currency, name | VIEW |
  | `NO_DRIVER_FOUND` | customer | from, to | none |

  A person whose account was deleted and anonymised appears as **Anonymous** wherever their name
  was shown (passengers, chat). Weekly payouts appear in the driver's payouts with `kind: WEEKLY`.

  `title_key` is `activity.` plus the type in lower case. `date` is a Sri Lanka date
  (`2026-09-03`); format `amount_cents` as money yourself. RATE is a shortcut: check the booking's
  `allowed_actions` before showing the rating screen.
- Phone numbers appear only while a booking is active; never cache them.
- Driver endpoints for trips need an approved driver: until then they answer 403
  `driver_not_approved`, so show onboarding instead.

### Going online and ride requests

- Drivers: `PUT /v1/driver/shift` to go online with a vehicle and location, then
  `PUT /v1/driver/shift/location` every 30 seconds; after 3 minutes without one the shift closes.
  Poll `GET /v1/driver/offers` every 10 seconds while online; each offer waits 60 seconds.
- Customers: after `POST /v1/customer/ride-requests`, poll `GET /v1/customer/ride-requests/{id}`
  every 5 seconds until it is `ACCEPTED` (then follow `booking_id` with the booking endpoints),
  `NO_DRIVER_FOUND`, `CANCELLED` or `EXPIRED`. Polling is also what moves offers on to the next
  driver until live updates arrive, so keep polling while the screen is open.

### Wallet top-ups and payouts

1. `POST /v1/me/wallet/top-ups` with an `Idempotency-Key` returns `checkout_url` and status `PENDING`.
2. Open `checkout_url` in a browser view. Locally it is a test page with "Pay" and "Fail" (no real
   money); later it is PayHere, with no change for you.
3. When the view closes, poll `GET /v1/me/wallet/top-ups/{id}` until `SUCCEEDED` or `FAILED` (or
   `EXPIRED` after 10 minutes), then refresh `GET /v1/me/wallet`.
4. Drivers: `GET /v1/driver/earnings?week=2026-W36` (default this week), `PUT /v1/driver/payout-account`,
   and `POST /v1/driver/payouts` with an `Idempotency-Key`. Refusals come as `payout_below_minimum`
   (422), `payout_account_unverified` or `payout_above_available` (409) with a message to show.

Amounts are integer cents: `{ "amount_cents": 85000, "currency": "LKR" }` is Rs. 850.00. From an
Android emulator, the backend developer sets `PAYMENTS_PUBLIC_URL=http://10.0.2.2:8090` so the
checkout link opens.

## 7. Headers

| Header | When |
|---|---|
| `Authorization: Bearer <access token>` | every call except `/v1/auth/*` and `/v1/ref/*` |
| `Content-Type: application/json` | requests with a body |
| `Idempotency-Key: <uuid>` | operations marked `x-idempotency: required` (bookings, payments, ride requests, trips, top-ups, payouts) |
| `X-Client: mobile/<version> (<android or ios>)` or `web/<version> (web)` | every call |

**Idempotency key rule:** make one UUID when the user taps the button, reuse it for every retry of
that tap, and make a new one for the next tap. This is what stops a weak network from booking twice.

## 8. Errors

Errors are `application/problem+json`:

```json
{ "type": "about:blank", "title": "That seat was just taken. Please choose another.",
  "status": 409, "code": "seat_unavailable", "request_id": "7f3c9a2e5b1d4c8e9f0a1b2c3d4e5f60" }
```

- Show `title` to the user. Branch on `code`, never on the text.
- 422 has `errors[]` with `field` and `message`: show them next to the inputs.
- 404 also means "not yours".
- 429: wait `Retry-After` seconds. 503: retry with the same idempotency key.
- Log `request_id` and include it in bug reports; the backend finds the request with it.

## 9. Data formats

- **Money:** `{ "amount_cents": 85000, "currency": "LKR" }` is Rs. 850.00. Format it for display; never use floats for arithmetic.
- **Times:** UTC in the API (`2026-09-03T01:00:00Z`); show Asia/Colombo time (6:30 AM).
- **Lists:** pass `next_cursor` back as `cursor` for the next page; null means the last page.
- **Text from the API in three languages:** activity items send `title_key` + `title_params`; render
  them with your translations.

## 10. Polling (until live updates arrive)

| Screen | Call | Every |
|---|---|---|
| My request card while SEARCHING | `GET /v1/customer/ride-requests/{id}` | 5 s |
| Ride Tracking | `GET /v1/customer/bookings/{id}` | 15 s |
| Driver: Incoming Ride Requests while online | `GET /v1/driver/offers` | 10 s |
| Driver: location while online | `PUT /v1/driver/shift/location` | 30 s |
| Open chat | `GET …/messages?after_id=<last id>` | 10 s |

Chat: make one `client_message_id` per message and reuse it when resending; the stored message comes
back, never a duplicate. A chat closes at `closes_at` (24 hours after the trip, or after a cancel or
no-show); then sending is 409 `invalid_state` and reading still works. Mark read with the newest
message id you showed.

Stop polling when the screen is closed or the app is in the background (except the driver's location
heartbeat while online).

## 11. What is served when

`x-stage` on each operation:

| Stage | Meaning |
|---|---|
| `L` | Served by the local backend (most endpoints) |
| `S-notify` | Notification inbox, preferences, push tokens: build the UI against the mock; served later |
| `S-card` | Saved cards: build against the mock; served later |

## 12. Contract changes

Contract changes are pull requests in icarri-backend that list the changed operations. Additions
don't break you. Anything breaking gets a new version and is agreed with you first.

Changes so far:

- **2026-11-29:** every `/v1/me/*` operation and `GET /v1/admin/me` now list 403 (`account_suspended`
  for a suspended account). Additive; handle it like the other 403s.
- **2026-11-30:** `GET /v1/admin/bookings` lists 503: refunded amounts come from the Payments service.
- **2026-11-30:** `GET /v1/admin/audit-log` lists 503 (it merges the Payments service's log).
  `subject_type` values are upper case (`DRIVER`, `PAYOUT`, `SOS_ALERT`, ...).
- **2026-11-30:** `POST /v1/me/deletion-request` lists 503 (it checks with the Payments service for
  money owed).

## 13. Done checklist for a screen

- [ ] Matches the prototype and the spec's acceptance criteria
- [ ] Loading, empty, error and offline states
- [ ] Every error shows `title`; `request_id` is logged
- [ ] Buttons that book or pay send one idempotency key per tap and are disabled while waiting
- [ ] Works against the mock, then against the local backend
