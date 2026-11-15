-- core database · roles, grants, per-role limits

-- =============================================================================
-- CORE database — roles, grants and per-role safety limits
-- Applied by the migration owner (Atlas) after the schema migrations.
--
-- Principles
--   * Least privilege: each service gets only the verbs it needs, nothing else.
--   * No application role owns tables, runs DDL, or can TRUNCATE.
--   * History, change log and audit are written by SECURITY DEFINER triggers;
--     application roles can read them but cannot write, edit or forge them.
--   * Reference data and money-adjacent rows are never deleted by the app.
--   * Timeouts per role, so one slow query or a forgotten transaction can never
--     freeze the database for everyone.
-- Passwords are not set here: login uses Cloud SQL IAM auth (Terraform).
-- =============================================================================

DO $$
DECLARE r text;
BEGIN
    FOREACH r IN ARRAY ARRAY['msr_core_app', 'msr_realtime_app', 'msr_notify_app', 'msr_reporting'] LOOP
        IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = r) THEN
            EXECUTE format('CREATE ROLE %I LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT', r);
        END IF;
    END LOOP;
END $$;

REVOKE CREATE ON SCHEMA public FROM PUBLIC;
DO $$ BEGIN EXECUTE format('REVOKE ALL ON DATABASE %I FROM PUBLIC', current_database()); END $$;
DO $$ BEGIN EXECUTE format('GRANT CONNECT ON DATABASE %I TO msr_core_app, msr_realtime_app, msr_notify_app, msr_reporting', current_database()); END $$;


-- -----------------------------------------------------------------------------
-- msr_core_app — the Core API (modular monolith)
-- -----------------------------------------------------------------------------
GRANT USAGE ON SCHEMA ref, platform, identity, profile, fleet, trips, dispatch, tracking, reviews, chat, activity TO msr_core_app;

-- Reference data: edited by super-admins through the API, never deleted (deactivate instead).
GRANT SELECT, INSERT, UPDATE ON ALL TABLES IN SCHEMA ref TO msr_core_app;

-- Module tables: normal DML.
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA identity, profile, fleet, trips, dispatch, reviews, chat, activity TO msr_core_app;

-- Location history: append only.
GRANT SELECT, INSERT ON ALL TABLES IN SCHEMA tracking TO msr_core_app;

-- Status histories are written only by trigger.
REVOKE INSERT, UPDATE, DELETE ON
    profile.driver_status_history, trips.trip_status_history,
    trips.booking_status_history, dispatch.ride_request_status_history
FROM msr_core_app;

-- Consent and legal versions: insert and read, never edit.
REVOKE UPDATE, DELETE ON identity.consent_records, identity.legal_document_versions FROM msr_core_app;

-- Shared kernel.
GRANT SELECT, INSERT, UPDATE, DELETE ON platform.outbox_events, platform.processed_events, platform.idempotency_keys TO msr_core_app;
GRANT SELECT, INSERT ON platform.audit_log TO msr_core_app;
GRANT SELECT ON platform.change_log TO msr_core_app;
GRANT SELECT, INSERT, UPDATE ON platform.feature_flags, platform.client_releases TO msr_core_app;

GRANT USAGE ON ALL SEQUENCES IN SCHEMA ref, platform, identity, profile, fleet, trips, dispatch, chat TO msr_core_app;

ALTER ROLE msr_core_app SET statement_timeout = '5s';
ALTER ROLE msr_core_app SET lock_timeout = '2s';
ALTER ROLE msr_core_app SET idle_in_transaction_session_timeout = '10s';
ALTER ROLE msr_core_app SET timezone = 'UTC';


-- -----------------------------------------------------------------------------
-- msr_realtime_app — Realtime & Tracking gateway (chat persistence only;
-- location batches go through the Core API)
-- -----------------------------------------------------------------------------
GRANT USAGE ON SCHEMA platform, chat TO msr_realtime_app;
GRANT SELECT ON chat.conversations, chat.conversation_participants TO msr_realtime_app;
GRANT SELECT, INSERT ON chat.messages TO msr_realtime_app;
GRANT UPDATE (last_read_message_id) ON chat.conversation_participants TO msr_realtime_app;  -- column-level: read receipts only
GRANT USAGE ON ALL SEQUENCES IN SCHEMA chat TO msr_realtime_app;

ALTER ROLE msr_realtime_app SET statement_timeout = '2s';
ALTER ROLE msr_realtime_app SET lock_timeout = '1s';
ALTER ROLE msr_realtime_app SET idle_in_transaction_session_timeout = '5s';
ALTER ROLE msr_realtime_app SET timezone = 'UTC';


-- -----------------------------------------------------------------------------
-- msr_notify_app — Notification service
-- -----------------------------------------------------------------------------
GRANT USAGE ON SCHEMA platform, notify TO msr_notify_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA notify TO msr_notify_app;
GRANT SELECT, INSERT, DELETE ON platform.processed_events TO msr_notify_app;
GRANT USAGE ON ALL SEQUENCES IN SCHEMA notify TO msr_notify_app;

ALTER ROLE msr_notify_app SET statement_timeout = '10s';
ALTER ROLE msr_notify_app SET lock_timeout = '2s';
ALTER ROLE msr_notify_app SET idle_in_transaction_session_timeout = '10s';
ALTER ROLE msr_notify_app SET timezone = 'UTC';


-- -----------------------------------------------------------------------------
-- msr_reporting — read replica only. Sees ciphertext, never plaintext PII
-- (it has no KMS key), and cannot see stored API responses.
-- -----------------------------------------------------------------------------
GRANT USAGE ON SCHEMA ref, platform, identity, profile, fleet, trips, dispatch, tracking, reviews, chat, activity, notify TO msr_reporting;
GRANT SELECT ON ALL TABLES IN SCHEMA ref, platform, identity, profile, fleet, trips, dispatch, tracking, reviews, chat, activity, notify TO msr_reporting;
REVOKE SELECT ON platform.idempotency_keys FROM msr_reporting;

ALTER ROLE msr_reporting SET default_transaction_read_only = on;
ALTER ROLE msr_reporting SET statement_timeout = '120s';
ALTER ROLE msr_reporting SET timezone = 'UTC';


-- -----------------------------------------------------------------------------
-- Tables created by future migrations get the same grants automatically.
-- (History tables added later must be REVOKEd explicitly, as above.)
-- -----------------------------------------------------------------------------
ALTER DEFAULT PRIVILEGES IN SCHEMA identity, profile, fleet, trips, dispatch, reviews, chat, activity
    GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO msr_core_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA ref GRANT SELECT, INSERT, UPDATE ON TABLES TO msr_core_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA tracking GRANT SELECT, INSERT ON TABLES TO msr_core_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA notify GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO msr_notify_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA ref, platform, identity, profile, fleet, trips, dispatch, tracking, reviews, chat, activity, notify
    GRANT SELECT ON TABLES TO msr_reporting;
ALTER DEFAULT PRIVILEGES IN SCHEMA ref, platform, identity, profile, fleet, trips, dispatch, chat, notify
    GRANT USAGE ON SEQUENCES TO msr_core_app, msr_notify_app;
