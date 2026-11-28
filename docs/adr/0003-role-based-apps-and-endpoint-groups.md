# 0003. Role-based apps, endpoints grouped by role, separate admin portal

- **Status:** Accepted
- **Date:** 2026-11-29

## Context

The architecture plan listed separate customer and driver apps. Many people are both customers and
drivers, and a driver whose phone app fails must be able to keep working from a browser. Staff tools
carry far higher risk than user tools.

## Decision

- **One mobile app and one user web app**, both role-based: after sign-in, `GET /v1/me` says which
  modes the user has; customer screens for customers, driver screens for approved drivers, and a
  switch for users with both. The web app offers the same features and behaviour as the mobile app.
- **The admin portal is a separate web app** with a separate staff sign-in and stricter session rules.
- **Endpoints are grouped by role, not by app:** `/v1/auth/*` and `/v1/me/*` (shared; the user's own
  profile, wallet, activity and chat), `/v1/ref/*` (read-only reference data such as places and vehicle
  types), `/v1/customer/*`, `/v1/driver/*`, `/v1/admin/*`. Mobile and web call the same endpoints.
- **The server decides access** on every request: role for each group, plus an approved driver
  profile for `/v1/driver/*` (except onboarding). The caller's identity comes from the session, never
  from the request body or path.

## Consequences

- Each response is shaped for one audience; a customer response cannot leak driver-only data.
- Business logic is written once and serves both apps.
- The database's client value `CUSTOMER_WEB` means "the user web app" (customers and drivers). The
  label is kept so the schema does not change.

## Alternatives considered

- **Separate customer and driver apps:** two store listings and two code bases for one person's needs.
- **One endpoint set with role checks inside each handler:** easy to get wrong and leak data across roles.
- **Per-app endpoints (backend-for-frontend):** duplicates logic; only worth it if apps diverge a lot.
