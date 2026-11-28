# PROF: Profile, addresses, emergency contacts, account

- **Status:** Ready
- **Area:** shared
- **Prototype screens:** Profile (header, Account switch, Settings, Log Out)
- **Modules:** profile, identity

## Goal

People see and edit who they are, manage saved places and emergency contacts, become a driver, and
can delete their account (required by the app stores).

## Screens and flow

- Profile header: initials, name, masked phone, email, "✓ ID Verified", driver rating for drivers.
- Account switch Client / Driver-Owner: switching modes happens in the app. A user without the
  DRIVER role who taps Driver / Owner starts a driver application and lands on onboarding.
- Settings: Saved Addresses, emergency contacts (used for trip sharing), language.

## Endpoints

| Method | Path | Purpose |
|---|---|---|
| GET | /v1/me | Profile, roles and modes |
| PATCH | /v1/me | Edit name, preferred name, email, language |
| POST | /v1/me/driver-application | Become a driver (starts onboarding) |
| GET / POST | /v1/me/addresses | List / add saved addresses |
| PATCH / DELETE | /v1/me/addresses/{addressId} | Edit / remove one |
| GET / POST | /v1/me/emergency-contacts | List / add contacts |
| DELETE | /v1/me/emergency-contacts/{contactId} | Remove one |
| POST | /v1/me/deletion-request | Ask for the account to be deleted |

## Rules

- `GET /v1/me` returns `modes.customer` (always true for active users) and `modes.driver`: null for
  non-drivers, otherwise `{status, rating_avg, rating_count}`. The app shows the driver switch only
  when `modes.driver` exists, and driver features only when `status` is `APPROVED`.
- "ID Verified" means an approved NIC document (`id_verified: true`).
- Phone and email are returned only as hints (`+94 77 ••• 4567`). Email is stored encrypted.
- Names: 2–120 characters. Language: `en`, `si` or `ta`.
- Up to 10 saved addresses (one per HOME / WORK kind) and up to 3 emergency contacts.
- Deletion: allowed when the user has no active booking, trip, request or unpaid amount; the account
  becomes `PENDING_DELETION`, sessions end, and it is anonymised after 30 days (configurable) unless the
  user signs in again to cancel.

## Acceptance criteria

- **PROF-01** Given a customer, when they get `/v1/me`, then `roles` is `[CUSTOMER]`, `modes.driver` is null, and `phone_hint` is masked.
- **PROF-02** Given an approved driver, then `modes.driver.status` is `APPROVED` with their rating.
- **PROF-03** Given a valid `full_name` and `language: si`, when they PATCH `/v1/me`, then both change and the change is in `platform.change_log` with them as actor.
- **PROF-04** Given `full_name` of 1 character, then 422 `validation_failed`.
- **PROF-05** Given a customer without the DRIVER role, when they POST a driver application, then they get the DRIVER role and `modes.driver.status` is `ONBOARDING`; a second call returns 409 `invalid_state`.
- **PROF-06** Given 3 emergency contacts, when a 4th is added, then 422 `limit_reached`; a duplicate phone returns 409 `conflict`.
- **PROF-07** Given another user's address id, when they PATCH or DELETE it, then 404 `not_found`.
- **PROF-08** Given a second HOME address, then 409 `conflict`.
- **PROF-09** Given an active booking, when they request deletion, then 409 `invalid_state`; with none, then 202, status `PENDING_DELETION`, and all sessions are revoked.

## Data

`profile.user_profiles`, `customer_profiles`, `driver_profiles`, `saved_addresses`,
`emergency_contacts`, `identity.users`, `identity.user_roles`, `identity.data_subject_requests`. No schema change.

## Out of scope

Avatar upload, changing phone number, data export (the request type exists; delivery later).
