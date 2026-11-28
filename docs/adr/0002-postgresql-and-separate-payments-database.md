# 0002. PostgreSQL 16 + PostGIS, with money in a separate database

- **Status:** Accepted
- **Date:** 2026-11-29

## Context

Bookings need strong consistency (no double-booked seats), location search needs geospatial
queries, and money needs an auditable ledger that ordinary application bugs cannot corrupt.

## Decision

- **Core database:** PostgreSQL 16 + PostGIS on Cloud SQL, one schema per module, audit columns and
  triggers, a change log and append-only status histories.
- **Payments database:** a separate PostgreSQL database with a double-entry ledger (escrow, earnings,
  payouts). Only the Payments service has credentials for it; the Core API calls Payments over
  connect-go (gRPC-compatible).
- Invariants live in the database (constraints and triggers) and each has a rule test.

## Consequences

- A bug or breach in the Core API cannot change balances directly.
- A booking that takes money is a saga (hold seats → hold funds → confirm, or release), with
  idempotency keys, a transactional outbox, consumer de-duplication and nightly reconciliation.
- Two databases to back up and migrate; both use the same tooling (Atlas) and conventions.

## Alternatives considered

- **One database for everything:** simpler joins, but money would share failure and access with every feature.
- **A NoSQL store:** loses the transactions and constraints the booking and ledger rules depend on.
