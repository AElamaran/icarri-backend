# 0005. OTP bypassed in code until the SMS provider is ready

- **Status:** Accepted (temporary)
- **Date:** 2026-11-29

## Context

Sign-in is phone + OTP. The SMS provider is not contracted yet, but the apps and backend must be built
and tested now. The database already has the OTP tables, and the schema must not change.

## Decision

- The endpoints are final now: `POST /v1/auth/otp/request` then `POST /v1/auth/otp/verify`.
- A setting, `AUTH_OTP_MODE`, chooses `bypass` (now) or `sms` (later). In `bypass` mode no SMS is
  sent and no code is generated; verify accepts the fixed code from `AUTH_OTP_BYPASS_CODE` for any
  phone number. Users, sessions and audit records are created exactly as in the real flow.
- **The server refuses to start with `bypass` when `APP_ENV=production`,** and a test proves it.
  Every bypassed sign-in is logged with a warning.

## Consequences

- Apps build the real two-step OTP screens now; turning SMS on later needs no app or schema change.
- Anyone who knows the code can sign in as any phone on a non-production server, so those servers
  must hold test data only.

## Removal

When the SMS provider is ready: implement the `sms` mode (rate limits per phone and IP, hashed codes
in `identity.otp_requests`, expiry, attempt limits), switch the setting, and mark this ADR superseded.
