# ADM: Admin portal operations

- **Status:** Built: staff sign-in; driver review (drivers, vehicles and their documents, suspend and
  reinstate, file download links); users (search, overview, suspend, reactivate); trip and booking
  lookup and cancelling a trip; the SOS queue; payouts, account verification, refunds and commission
  rules; places and vehicle types; the audit log. Each write has a permission check and an audit
  entry (finance actions in the payments database, with the money); the audit log shows both
  databases' entries as one list, newest first.
  Suspension and logout also end access tokens at once (every signed-in request checks the session).
- **Area:** admin
- **Prototype screens:** none (the prototype covers the user apps); built in icarri-web `apps/admin`
- **Modules:** identity, profile, fleet, trips, payments (via the Core API)

## Goal

Staff approve drivers and vehicles, help users, handle SOS alerts, approve payouts and maintain
reference data, with every action recorded in the audit log.

## Endpoints

| Method | Path | Purpose | Permission |
|---|---|---|---|
| POST | /v1/admin/auth/otp/request, /v1/admin/auth/otp/verify | Staff sign-in | staff role |
| POST | /v1/admin/auth/token/refresh, /v1/admin/auth/logout | Staff session | staff role |
| GET | /v1/admin/me | Staff profile and permissions | staff role |
| GET | /v1/admin/drivers?status= | Driver review queue / search | `kyc.review` |
| GET | /v1/admin/drivers/{userId} | Driver with documents and vehicles | `kyc.review` |
| POST | /v1/admin/drivers/{userId}/approve, /reject, /suspend, /reinstate | Decide | `kyc.review` |
| GET | /v1/admin/vehicles?status= | Vehicle review queue | `kyc.review` |
| POST | /v1/admin/vehicles/{vehicleId}/approve, /reject | Decide | `kyc.review` |
| GET | /v1/admin/files/{fileId}/download | Short-lived link to a document file | `kyc.review` |
| GET | /v1/admin/users?query= | Find users by phone or name | `user.suspend` |
| GET | /v1/admin/users/{userId} | User overview | `user.suspend` |
| POST | /v1/admin/users/{userId}/suspend, /reactivate | Suspend / reactivate | `user.suspend` |
| GET | /v1/admin/trips?ref=, /v1/admin/bookings?ref= | Look up by reference | any staff |
| POST | /v1/admin/trips/{tripId}/cancel | Cancel a trip as staff | `user.suspend` |
| GET | /v1/admin/sos-alerts?status= | SOS queue | `sos.handle` |
| POST | /v1/admin/sos-alerts/{alertId}/acknowledge, /resolve | Handle | `sos.handle` |
| GET | /v1/admin/payouts?status= | Payout queue | `payout.approve` |
| POST | /v1/admin/payouts/{payoutId}/approve, /mark-sent, /mark-paid, /mark-failed | Process | `payout.approve` |
| POST | /v1/admin/payout-accounts/{accountId}/verify | Verify a bank account | `payout.approve` |
| POST | /v1/admin/bookings/{bookingId}/refund | Refund a wallet payment to the wallet | `payout.approve` |
| GET / POST | /v1/admin/commission-rules | View / schedule commission rates | `payout.approve` |
| GET / POST / PATCH | /v1/admin/places, /v1/admin/vehicle-types | Reference data | `role.grant` (super admin) |
| GET | /v1/admin/audit-log | Who did what, filterable | `audit.view` |

## Rules

- **Staff sign-in** uses the same phone + code flow (bypassed for now), but only users with a staff
  role (SUPPORT, FINANCE, ADMIN, SUPER_ADMIN) get in. Staff tokens have audience `admin` and last 10
  minutes; refresh tokens last 12 hours. User tokens never work on `/v1/admin/*`, and staff tokens
  never work on user endpoints.
- **Permissions** come from roles (`identity.role_permissions`); each endpoint checks its permission
  code. The seeded permissions are `kyc.review`, `user.suspend`, `sos.handle`, `audit.view`,
  `payout.approve` and `role.grant`.
- **Every write** records `platform.audit_log` (actor, action, subject, reason, request id) and needs a
  `reason` for rejections, suspensions, cancellations, refunds and failed payouts.
- **Approving a driver** needs every required document approved; approving a vehicle needs its
  documents approved. Approval sets `approved_at` / `approved_by`; the driver can then go online.
- **Suspending** a user revokes their sessions; a suspended driver is taken offline.
- **Payouts:** a staff member can't approve their own payout or be both approvers; above Rs. 50,000 a
  second approver is required. `mark-paid` needs the bank reference.
- **Refunds** credit the customer's wallet for a wallet-paid booking, at most once and at most the amount paid.
  The platform bears the refund (it comes out of platform revenue); the driver's earning stands. A
  claw-back from the driver would need its own rule (open question).
- **Payout money:** nothing moves until `mark-sent`, which moves the amount from the driver's earnings
  to the payout clearing account; `mark-paid` settles clearing against the platform bank account;
  `mark-failed` after sending reverses the posting, so the amount is available again.
- Lists are keyset paged; searches by phone use the blind index (exact number), never a scan of decrypted values.

## Acceptance criteria

- **ADM-01** Given a customer with no staff role, when they verify on `/v1/admin/auth/otp/verify`, then 403 `forbidden`.
- **ADM-02** Given a user access token, when calling any `/v1/admin/*` endpoint, then 401 `unauthenticated`; a staff token on `/v1/customer/home` also gets 401.
- **ADM-03** Given a SUPPORT agent, when approving a driver, then 403 `forbidden` (no `kyc.review`).
- **ADM-04** Given a driver with an approved NIC but a pending licence, when an ADMIN approves the driver, then 409 `documents_not_approved`.
- **ADM-05** Given all documents approved, when approving, then the driver is `APPROVED` and the audit log has the action with the staff id and request id.
- **ADM-06** Given a rejection without a reason, then 422 `validation_failed`.
- **ADM-07** Given a suspended user, then their refresh token fails and their open shift is closed.
- **ADM-08** Given a Rs. 60,000 payout approved once, when the same person approves again, then 409 `second_approver_required`; a different FINANCE user's approval moves it to `APPROVED`.
- **ADM-09** Given an open SOS alert, when acknowledged and then resolved with notes, then its status is `RESOLVED` with both timestamps and staff ids.
- **ADM-10** Given a wallet-paid booking of Rs. 850, when refunded twice, then the wallet is credited once and the second call returns 409 `conflict`.
- **ADM-11** Given a phone number search, then matching is exact on the blind index and results show only phone hints.

## Data

All modules' tables through their own modules; `platform.audit_log`. No schema change.

## Out of scope

Staff account management screens (use the seed or SQL for now), the TOTP second factor (open
question 6), dashboards and reports, chat moderation.
