-- payments database · roles, grants, per-role limits

-- =============================================================================
-- PAYMENTS database — roles, grants and per-role safety limits
-- Applied by the migration owner (Atlas) after the schema migrations.
--
--   * Balances change only through journal entries (trigger, SECURITY DEFINER).
--   * Ledger rows are insert-only; money records are never deleted.
--   * The core API has no role here at all.
-- =============================================================================

DO $$
DECLARE r text;
BEGIN
    FOREACH r IN ARRAY ARRAY['msr_payments_app', 'msr_payments_reporting'] LOOP
        IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = r) THEN
            EXECUTE format('CREATE ROLE %I LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT', r);
        END IF;
    END LOOP;
END $$;

REVOKE CREATE ON SCHEMA public FROM PUBLIC;
DO $$ BEGIN EXECUTE format('REVOKE ALL ON DATABASE %I FROM PUBLIC', current_database()); END $$;
DO $$ BEGIN EXECUTE format('GRANT CONNECT ON DATABASE %I TO msr_payments_app, msr_payments_reporting', current_database()); END $$;


-- -----------------------------------------------------------------------------
-- msr_payments_app — Payments & Wallet service
-- -----------------------------------------------------------------------------
GRANT USAGE ON SCHEMA ledger, payments, platform TO msr_payments_app;

GRANT SELECT, INSERT, UPDATE ON ledger.accounts TO msr_payments_app;            -- open / freeze accounts
GRANT SELECT ON ledger.account_balances TO msr_payments_app;                    -- read only: moved by entries
GRANT SELECT, INSERT ON ledger.journal_transactions, ledger.journal_entries TO msr_payments_app;

GRANT SELECT, INSERT, UPDATE ON ALL TABLES IN SCHEMA payments TO msr_payments_app; -- no DELETE on money records
REVOKE INSERT, UPDATE ON payments.payment_intent_status_history, payments.payout_status_history FROM msr_payments_app;
REVOKE UPDATE ON payments.provider_events FROM msr_payments_app;
GRANT UPDATE (processed_at, processing_error, payment_intent_id) ON payments.provider_events TO msr_payments_app;

GRANT SELECT, INSERT, UPDATE, DELETE ON platform.outbox_events, platform.processed_events TO msr_payments_app;
GRANT SELECT, INSERT ON platform.audit_log TO msr_payments_app;
GRANT SELECT ON platform.change_log TO msr_payments_app;

GRANT USAGE ON ALL SEQUENCES IN SCHEMA ledger, payments, platform TO msr_payments_app;

ALTER ROLE msr_payments_app SET statement_timeout = '5s';
ALTER ROLE msr_payments_app SET lock_timeout = '2s';
ALTER ROLE msr_payments_app SET idle_in_transaction_session_timeout = '10s';
ALTER ROLE msr_payments_app SET timezone = 'UTC';


-- -----------------------------------------------------------------------------
-- msr_payments_reporting — finance dashboards and reconciliation exports
-- -----------------------------------------------------------------------------
GRANT USAGE ON SCHEMA ledger, payments, platform TO msr_payments_reporting;
GRANT SELECT ON ALL TABLES IN SCHEMA ledger, payments, platform TO msr_payments_reporting;

ALTER ROLE msr_payments_reporting SET default_transaction_read_only = on;
ALTER ROLE msr_payments_reporting SET statement_timeout = '120s';
ALTER ROLE msr_payments_reporting SET timezone = 'UTC';

ALTER DEFAULT PRIVILEGES IN SCHEMA payments GRANT SELECT, INSERT, UPDATE ON TABLES TO msr_payments_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA ledger, payments, platform GRANT SELECT ON TABLES TO msr_payments_reporting;
ALTER DEFAULT PRIVILEGES IN SCHEMA ledger, payments, platform GRANT USAGE ON SEQUENCES TO msr_payments_app;
