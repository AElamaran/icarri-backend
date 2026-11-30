# Phase 1 map: prototype screens → endpoints

Phase 1 = **Home, Rides (Drive) and Profile** for customers and drivers, plus the admin portal's
driver approval and operations. Parcels, tickets, vouchers and offers are later phases.

**Delivery stage:**
- **L** means the local backend implements it now (Core API + Payments).
- **S** means the endpoint is in the contract and mock now, but is served once its service lands:
  Notifications (S-notify), Realtime (S-live) or the real PayHere integration (S-card).

Each operation's `x-stage` field in the contract carries the same value.

## Sign-in (both roles) → [AUTH](shared/sign-in.md)

| Prototype element | Endpoint | Stage |
|---|---|---|
| "I am a Client / Driver / Owner", mobile number, **Send OTP via SMS** | `POST /v1/auth/otp/request` | L (bypass) |
| 4-digit code, **Verify & Continue** | `POST /v1/auth/otp/verify` (chosen role, device, consent) | L (bypass) |
| Resend code | `POST /v1/auth/otp/request` again (rate limited) | L |
| *Added:* "What's your name?" after the first sign-in (`me.profile_complete` false) | `PATCH /v1/me` | L |
| "Terms & Privacy Policy" | `GET /v1/ref/legal-documents` | L |
| Staying signed in / sign out | `POST /v1/auth/token/refresh`, `POST /v1/auth/logout` | L |

## Home → [HOME](shared/home-and-activity.md)

| Prototype element | Endpoint | Stage |
|---|---|---|
| Welcome back + name, role, wallet balance, active trip card | `GET /v1/customer/home` or `GET /v1/driver/home` (one call per mode) | L |
| Service tiles (Seat Booking, Parcel, Tickets, Offers) | navigation only | — |
| Recent Activity (with **Track ›**, **Done**) | first items in the home response; more via `GET /v1/me/activity` | L |
| Bell + unread dot | `GET /v1/me/notifications` (unread count also in home) | S-notify |
| Chat icon | `GET /v1/me/conversations` | L (polling); live delivery S-live |

## Rides: Find a Ride (customer) → [BOOK](customer/find-and-book.md), [REQ](customer/ride-request.md)

| Prototype element | Endpoint | Stage |
|---|---|---|
| From / To inputs, swap | `GET /v1/ref/places?query=` (autocomplete) | L |
| Date, Vehicle Type filter | `GET /v1/ref/vehicle-types` | L |
| "N rides found" list (type, route, time, vehicle, price per seat, driver, ★, ✓ Verified, seats left) | `GET /v1/customer/trips?from_place_id&to_place_id&date&vehicle_type` | L |
| Ride Details | `GET /v1/customer/trips/{tripId}` | L |
| Select Your Seat (van, bus) | `GET /v1/customer/trips/{tripId}/seats` | L |
| **Book Seat** / **Confirm Booking** | `POST /v1/customer/bookings` | L |
| "Request a ride now": vehicle chips, pickup, drop-off, **Send Request to Nearby Drivers** | `POST /v1/customer/ride-requests` | L |
| My request card: status, **View Tracking**, **Cancel** | `GET /v1/customer/ride-requests/{id}`, `POST …/{id}/cancel` | L |

## Rides: Post Availability (driver) → [TRIP](driver/post-and-run-trips.md), [REQ](customer/ride-request.md)

| Prototype element | Endpoint | Stage |
|---|---|---|
| You're Online / Offline switch | `PUT /v1/driver/shift`; location heartbeat `PUT /v1/driver/shift/location` | L |
| Post your availability (vehicle, from, to, date & time, seats, price per seat) | `GET /v1/driver/vehicles`, `POST /v1/driver/trips` | L |
| Your Active Postings (status, booked / total, balance) | `GET /v1/driver/trips?scope=upcoming` | L |
| **View Seat Map** | `GET /v1/driver/trips/{tripId}` (seats and passengers) | L |
| Incoming Ride Requests, **Accept** / **Reject** | `GET /v1/driver/offers`, `POST …/{offerId}/accept`, `POST …/{offerId}/reject` | L |
| Running the trip (not drawn in the prototype, needed for its statuses) | `POST /v1/driver/trips/{tripId}/start`, `/depart`, `/complete`, `/cancel`; `POST /v1/driver/bookings/{bookingId}/arrived`, `/onboard`, `/no-show`, `/payment-received` | L |

## Ride Tracking and Payment (customer) → [BOOK](customer/find-and-book.md), [PAY](shared/wallet-and-earnings.md)

| Prototype element | Endpoint | Stage |
|---|---|---|
| Steps Confirmed → On the way → Arrived; driver, vehicle, plate, ★ | `GET /v1/customer/bookings/{bookingId}` | L |
| MAP VIEW, ETA | live location stream | S-live |
| **Call Driver** | driver phone in the booking (active bookings only) | L |
| **Message** | `GET/POST /v1/me/conversations/{id}/messages` | L (polling) |
| **Complete Trip & Pay**: Wallet / Cash / Bank Transfer, **Confirm Payment** | `POST /v1/customer/bookings/{bookingId}/pay` | L |
| **Cancel Ride** | `POST /v1/customer/bookings/{bookingId}/cancel` | L |
| Rate the driver after the trip | `POST /v1/customer/bookings/{bookingId}/rating` | L |
| "Live location shared with your emergency contact" | share link + SMS | S-live, S-notify |

## Profile → [PROF](shared/profile.md), [PAY](shared/wallet-and-earnings.md), [ONB](driver/onboarding-and-vehicles.md)

| Prototype element | Endpoint | Stage |
|---|---|---|
| Initials, name, masked phone, email, ✓ ID Verified, driver ★ | `GET /v1/me` | L |
| Account: Client / Driver-Owner switch | mode switch in the app; first time as a driver: `POST /v1/me/driver-application` then onboarding | L |
| Driver tools: online switch | `PUT /v1/driver/shift` | L |
| Driver Earnings (week: gross, commission, net, trips, next payout) | `GET /v1/driver/earnings?week=` | L |
| **Request Early Payout** | `POST /v1/driver/payouts`; bank account `GET/PUT /v1/driver/payout-account` | L |
| Wallet balance, **Top Up** | `GET /v1/me/wallet`, `POST /v1/me/wallet/top-ups` | L (fake provider), S-card |
| Wallet history | `GET /v1/me/wallet/transactions` | L |
| Payment Methods (saved cards) | `GET /v1/me/payment-methods` | S-card |
| Saved Addresses | `GET/POST/PATCH/DELETE /v1/me/addresses` | L |
| Notification Preferences | `GET/PUT /v1/me/notification-preferences` | S-notify |
| Terms & Privacy Policy | `GET /v1/ref/legal-documents` | L |
| **Log Out** | `POST /v1/auth/logout` | L |
| *Added:* edit profile, emergency contacts, delete account (required by the app stores) | `PATCH /v1/me`, `/v1/me/emergency-contacts`, `POST /v1/me/deletion-request` | L |

## Driver onboarding (not drawn; needed before a driver can post) → [ONB](driver/onboarding-and-vehicles.md)

`GET /v1/driver/onboarding`, document uploads (`POST /v1/driver/uploads` → direct upload →
`POST /v1/driver/onboarding/documents`), `GET/POST /v1/driver/vehicles` with vehicle documents,
`POST /v1/driver/onboarding/submit`. Stage L (MinIO stands in for Cloudflare R2 locally).

## Admin portal → [ADM](admin/operations.md)

Staff sign-in (`/v1/admin/auth/*`), driver and vehicle review queues with approve / reject, user
lookup and suspension, trip and booking lookup, SOS alerts, payout approvals (two-person rule),
commission rules, reference data and the audit log. Stage L.

## Decisions taken from the prototype (change them through the specs)

| Topic | Decision | Why |
|---|---|---|
| When customers pay | **At the end of the trip**, choosing Wallet, Cash or Bank Transfer | The prototype's "Complete Trip & Pay" |
| Cash and bank transfer | The driver confirms receipt; the platform's commission is recorded as owed by the driver and taken from their next payout | Fits `CASH_RECEIVABLE_FROM_DRIVER` in the ledger |
| Commission | 15% (from the prototype), stored in `payments.commission_rules` | Changeable without code |
| Seat selection | Vans and buses pick seats on a map; other vehicles book a seat count | `ref.vehicle_types.seat_selection` |
| On-demand price | The driver quotes when accepting ("Quote on accept"); a customer may offer a fare up front | The prototype's request card |
| Who can drive | Every user can book. Driving needs a driver application approved by staff. | Safety; matches `profile.driver_profiles` |
| Sign-in | OTP bypassed with a fixed code until SMS is ready ([ADR 0005](../adr/0005-otp-bypass-until-sms-provider.md)) | Your decision |

## Open questions for the team (defaults are used until answered)

1. **Prepay to reduce no-shows?** Default: no prepayment, as in the prototype. Alternative: hold the
   fare in the wallet at booking (the schema supports it).
2. **Cancellation fee?** Default: free until departure for scheduled trips; free before a driver
   accepts for on-demand requests.
3. **Should the customer approve a driver's quote** for on-demand rides? Default: no, the first
   accepted quote wins (as in the prototype).
4. **Minimum early payout** amount and fee? Default: Rs. 1,000 minimum, no fee.
5. **Showing phone numbers** between customer and driver during an active booking? Default: yes,
   during active bookings only; masked numbers later.
6. **Staff second sign-in factor** (TOTP app)? Default: OTP only until decided.
7. **Keep the SOS note?** The contract accepts a `note` with an SOS, but `trips.sos_alerts` has no
   column for it and the schema is frozen. Default: the note is accepted and not stored; support sees
   the alert, booking and location. Storing it needs a small migration (a `note` column).
8. **Who bears a staff refund?** Default: the platform (the refund comes out of platform revenue and
   the driver's earning stands). Alternative: claw back the driver's share from their next payout.
9. **Phone search in admin URLs?** `GET /v1/admin/drivers?query=` and `/v1/admin/users?query=` take
   an exact phone number in the query string. Our request log records only the route, but proxies
   may log full URLs. Alternative: a POST search with the number in the body.
10. **Deleting an account that holds money?** A wallet balance or earnings not yet paid out don't
    block a deletion request today. Alternative: refuse until they are paid out, or pay them out as
    part of anonymising. Today the payout account and ledger are kept as financial records.
11. **Personal data in the change log?** `platform.change_log` keeps old and new values of changed
    rows for 2 years, masking only `*_enc`, `*_bidx`, hashes and tokens. Names, address text, hints
    and message-free fields of anonymised users stay there, and the app role can't change that table.
    Proposal (a migration): mask `*_hint` and named personal columns in `platform.redact`, and add a
    `SECURITY DEFINER` function the anonymise job calls to blank an anonymised user's rows in the log.
12. **What is kept after anonymising?** Driver and vehicle documents (KYC files and numbers) and the
    bank account stay, as records of who was paid. Alternative: delete the files and numbers once
    every payout is settled, after a legal retention period.
