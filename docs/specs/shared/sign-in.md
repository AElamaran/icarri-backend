# AUTH: Sign-in

- **Status:** Built (identity module; OTP bypassed until an SMS provider exists, ADR 0005)
- **Area:** shared
- **Prototype screens:** sign-in (role, mobile number, Send OTP), code entry (Verify & Continue, Resend)
- **Modules:** identity, profile

## Goal

Anyone signs in with their Sri Lankan mobile number and a one-time code. A new user becomes a
customer; one who chose "Driver / Owner" also starts a driver application. Until the SMS provider is
ready, the code is bypassed ([ADR 0005](../../adr/0005-otp-bypass-until-sms-provider.md)).

## Screens and flow

1. Choose "Client" or "Driver / Owner", enter the mobile number, tap **Send OTP via SMS**.
2. Enter the code, tap **Verify & Continue**. The app stores the tokens.
3. **First sign-in only** (`me.profile_complete` is false): ask "What's your name?" and save it with
   `PATCH /v1/me` ([PROF](profile.md)). The prototype skips this, but Home greets the user by name and
   the database requires one. Then open Home in the chosen mode.
3. The app refreshes the access token silently; **Log Out** ends the session on this device.

## Endpoints

| Method | Path | Purpose |
|---|---|---|
| POST | /v1/auth/otp/request | Start sign-in for a phone number |
| POST | /v1/auth/otp/verify | Check the code; create the user if new; return tokens and the profile |
| POST | /v1/auth/token/refresh | Exchange a refresh token for new tokens (rotation) |
| POST | /v1/auth/logout | End this device's session |
| GET | /v1/ref/legal-documents | Current Terms and Privacy Policy versions (public) |

## Rules

- Phone numbers are E.164 Sri Lankan mobiles: `+947` followed by 8 digits. The app normalises
  "077 123 4567" to `+94771234567`; the server rejects anything else.
- `AUTH_OTP_MODE=bypass`: no SMS is sent and the code `AUTH_OTP_BYPASS_CODE` (default `1234`) works for
  every number. `sms` mode comes later; the API does not change.
- Limits (configurable): 5 code requests per phone per hour, 20 per IP per hour; 5 wrong codes per
  phone in 15 minutes locks verification for 15 minutes. These apply in bypass mode too.
- Access token: JWT, 15 minutes, audience `app`. Refresh token: opaque, 30 days, single use. Using a
  refresh token twice revokes the whole session (stolen-token detection).
- Verify records consent to the current Terms and Privacy versions the app sends.
- A new user gets the CUSTOMER role (plus DRIVER with `role: DRIVER`) and `profile_complete: false`.
  Their profile rows (and a driver profile in `ONBOARDING` for drivers) are created when they save
  their name ([PROF](profile.md)). For an existing user, `role` only picks the starting mode.
- Suspended users cannot sign in or refresh.

## Acceptance criteria

- **AUTH-01** Given a valid number, when it requests a code, then 202 is returned with `resend_after_seconds` and `expires_in_seconds`, and no code appears in the response.
- **AUTH-02** Given `+94123`, when it requests a code, then 422 `validation_failed` names the `phone` field.
- **AUTH-03** Given bypass mode and the right code for a new number, when it verifies with `role: CUSTOMER`, then 200 returns tokens, `is_new_user: true`, roles `[CUSTOMER]` and `profile_complete: false`.
- **AUTH-04** Given a new number verified with `role: DRIVER`, then roles are `[CUSTOMER, DRIVER]` and `modes.driver.status` is `ONBOARDING`.
- **AUTH-05** Given an existing user, when they verify again with any `role`, then no role or profile changes and `is_new_user` is false.
- **AUTH-06** Given a wrong code, then 422 `otp_invalid`; after 5 wrong codes in 15 minutes, then 429 `otp_attempts_exceeded` even for the right code.
- **AUTH-07** Given 6 code requests for one number within an hour, then the 6th gets 429 `rate_limited` with `Retry-After`.
- **AUTH-08** Given a valid refresh token, when it is used, then new access and refresh tokens are returned and the old refresh token stops working.
- **AUTH-09** Given a refresh token that was already used, when it is used again, then 401 `session_revoked` and every token of that session stops working.
- **AUTH-10** Given a signed-in device, when it logs out, then its refresh token stops working and other devices stay signed in.
- **AUTH-11** Given a suspended user, when they verify or refresh, then 403 `account_suspended`.
- **AUTH-12** Given `APP_ENV=production` and `AUTH_OTP_MODE=bypass`, when the server starts, then it refuses to start.
- **AUTH-13** Given any sign-in, then logs contain the user id and phone hint only, never the number or code.

## Data

`identity.users`, `identity.user_roles`, `identity.sessions`, `identity.refresh_tokens`,
`identity.devices`, `identity.consent_records`, `profile.user_profiles`, `profile.customer_profiles`,
`profile.driver_profiles`. `identity.otp_requests` is unused in bypass mode. No schema change.

## Out of scope

SMS sending, changing phone number, email sign-in, social sign-in.
