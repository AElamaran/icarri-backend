# 0001. Core API as a modular monolith, plus three services

- **Status:** Accepted
- **Date:** 2026-11-29

## Context

A small team must ship seat booking, parcels, tickets, offers and a wallet quickly, and still be able
to scale and split parts later. Most features share users, trips and bookings and change together.
Money, notifications and live tracking have very different risk, load and latency needs.

## Decision

- **Core API:** one Go program built from modules (`internal/identity`, `profile`, `fleet`, `trips`,
  `dispatch`, `tracking`, `reviews`, `chat`, `activity`). Each module owns its schema and exposes a
  small Go API; only its own `internal/repository` package touches its tables.
- **Separate services:** Payments & Wallet (money isolation and audit), Notifications (SMS, push,
  email; event driven), Realtime & Tracking (WebSockets, high connection counts).
- `internal/archtest` enforces the import rules in `go test`, so a boundary cannot be broken by accident.

## Consequences

- One deploy and one database transaction for most features; fast development and simple debugging.
- Module boundaries are real (compiler + tests), so a module such as `dispatch` can become a service
  later by replacing its Go API with a network API.
- Services need network contracts (`contracts/proto`), retries and idempotency; we accept that cost
  only where isolation pays for it.

## Alternatives considered

- **Microservices from day one:** too much operational load for the team size; distributed
  transactions everywhere.
- **Plain monolith without boundaries:** fast at first, but it would turn into a tangle that can't be split.
