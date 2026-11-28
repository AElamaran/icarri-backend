-- payments database · extensions, schemas

-- =============================================================================
-- Multi Service Ride (Icarri) — PAYMENTS & WALLET database, Phase 1
-- Separate database, separate credentials. The core API has no access; it
-- talks to the Payments service over gRPC and listens to its events.
--
-- Double-entry ledger: every money movement is one journal transaction with
-- two or more entries whose debits equal credits. Entries are append-only;
-- a correction is a new reversing transaction. Amounts are bigint cents.
-- Card numbers never reach us (PayHere hosted checkout + tokens).
--
-- Same cross-cutting audit rules as the core DB: standard audit columns
-- stamped by trigger, row-level change log, status histories, append-only
-- logs, request context in app.* settings.
-- =============================================================================

CREATE EXTENSION IF NOT EXISTS btree_gist;

CREATE SCHEMA ledger;     -- accounts, balances, journal
CREATE SCHEMA payments;   -- charges, refunds, saved methods, earnings, payouts, reconciliation
CREATE SCHEMA platform;   -- outbox, consumer dedupe, audit, change log (same shape as core)
