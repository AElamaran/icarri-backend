-- core database · platform: outbox, idempotency, audit, change log, flags

-- =============================================================================
-- platform — shared kernel: transactional outbox, consumer dedupe,
-- API idempotency, audit log, change log, feature flags, app versions.
-- =============================================================================

CREATE TABLE platform.outbox_events (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(), -- becomes the Pub/Sub message id (consumers dedupe on it)
    module               text        NOT NULL,                    -- trips, dispatch, identity…
    aggregate_type       text        NOT NULL,                    -- booking, trip, ride_request…
    aggregate_id         uuid        NOT NULL,
    event_type           text        NOT NULL,                    -- booking.confirmed
    event_version        smallint    NOT NULL DEFAULT 1,
    ordering_key         text,                                    -- Pub/Sub ordering per trip / booking
    payload              jsonb       NOT NULL,                    -- no raw PII: ids and hints only
    actor_user_id        uuid        DEFAULT platform.current_actor(),
    trace_id             text        DEFAULT nullif(current_setting('app.trace_id', true), ''),
    occurred_at          timestamptz NOT NULL DEFAULT now(),
    published_at         timestamptz,
    publish_attempts     integer     NOT NULL DEFAULT 0,
    last_error           text
);
COMMENT ON TABLE platform.outbox_events IS 'Transactional outbox: written in the same transaction as the business change, published to Pub/Sub by a relay. No lost events, no ghost events. Published rows purged after 7 days.';
CREATE INDEX outbox_events_unpublished_idx ON platform.outbox_events (occurred_at) WHERE published_at IS NULL; -- relay: next batch to publish
CREATE INDEX outbox_events_aggregate_idx ON platform.outbox_events (aggregate_type, aggregate_id, occurred_at); -- debugging: every event for one booking
CREATE INDEX outbox_events_occurred_brin ON platform.outbox_events USING brin (occurred_at);                  -- 7-day purge

CREATE TABLE platform.processed_events (
    consumer             text        NOT NULL,                    -- e.g. activity.feed_projector
    event_id             uuid        NOT NULL,
    processed_at         timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (consumer, event_id)
);
COMMENT ON TABLE platform.processed_events IS 'Consumer-side dedupe: an event is handled at most once per consumer even if Pub/Sub redelivers it. Purged after 14 days.';
CREATE INDEX processed_events_brin ON platform.processed_events USING brin (processed_at);

CREATE TABLE platform.idempotency_keys (
    user_id              uuid        NOT NULL,                    -- ref: identity.users
    scope                text        NOT NULL,                    -- e.g. POST /v1/bookings
    idem_key             text        NOT NULL,
    request_hash         bytea       NOT NULL,                    -- same key + different body = 422
    status               text        NOT NULL DEFAULT 'IN_PROGRESS',
    response_code        smallint,
    response_body        jsonb,
    expires_at           timestamptz NOT NULL,
    created_at           timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, scope, idem_key),
    CONSTRAINT idempotency_keys_status_chk CHECK (status IN ('IN_PROGRESS', 'COMPLETED'))
);
COMMENT ON TABLE platform.idempotency_keys IS 'Stored responses for retried API commands (Idempotency-Key header). Expired rows are purged daily.';
CREATE INDEX idempotency_keys_expiry_idx ON platform.idempotency_keys (expires_at);

CREATE TABLE platform.audit_log (
    id                   bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    occurred_at          timestamptz NOT NULL DEFAULT now(),
    actor_user_id        uuid        DEFAULT platform.current_actor(), -- null = system job
    actor_kind           text        NOT NULL DEFAULT coalesce(nullif(current_setting('app.actor_kind', true), ''), 'SYSTEM'),
    actor_roles          text[]      NOT NULL DEFAULT '{}',
    actor_ip             inet,
    action               text        NOT NULL,                    -- kyc.document.approve, driver.suspend, role.grant…
    target_type          text        NOT NULL,
    target_id            text        NOT NULL,
    outcome              text        NOT NULL DEFAULT 'SUCCESS',
    reason               text,
    before_data          jsonb,                                   -- PII redacted before writing
    after_data           jsonb,
    request_id           text        DEFAULT nullif(current_setting('app.request_id', true), ''),
    trace_id             text        DEFAULT nullif(current_setting('app.trace_id', true), ''),
    CONSTRAINT audit_log_actor_kind_chk CHECK (actor_kind IN ('CUSTOMER', 'DRIVER', 'STAFF', 'SYSTEM')),
    CONSTRAINT audit_log_outcome_chk CHECK (outcome IN ('SUCCESS', 'DENIED', 'FAILED'))
);
COMMENT ON TABLE platform.audit_log IS 'Business-level audit: every staff action and every security-relevant user action, with intent and reason, including denied attempts. Append-only; exported nightly to write-once storage, kept 7 years.';
CREATE INDEX audit_log_target_idx ON platform.audit_log (target_type, target_id, occurred_at DESC);  -- "what happened to this driver?"
CREATE INDEX audit_log_actor_idx ON platform.audit_log (actor_user_id, occurred_at DESC);             -- "what did this staff member do?"
CREATE INDEX audit_log_occurred_brin ON platform.audit_log USING brin (occurred_at);                  -- time-range reviews, nightly export

CREATE TABLE platform.change_log (
    id                   bigint      GENERATED ALWAYS AS IDENTITY,
    occurred_at          timestamptz NOT NULL DEFAULT now(),
    table_name           text        NOT NULL,                    -- schema.table
    row_pk               text        NOT NULL,                    -- primary key value(s), ':'-joined
    operation            text        NOT NULL,
    changed_columns      text[],                                  -- UPDATE only
    old_values           jsonb,                                   -- changed columns only; secrets redacted
    new_values           jsonb,
    actor_kind           text        NOT NULL,
    actor_user_id        uuid,                                    -- ref: identity.users
    request_id           text,
    trace_id             text,
    txid                 bigint      NOT NULL DEFAULT txid_current(), -- groups every row changed by one transaction
    PRIMARY KEY (id, occurred_at),
    CONSTRAINT change_log_operation_chk CHECK (operation IN ('INSERT', 'UPDATE', 'DELETE'))
) PARTITION BY RANGE (occurred_at);
COMMENT ON TABLE platform.change_log IS 'Row-level data history for important tables, written by trigger: who changed which column from what to what, in which request. Monthly partitions, kept 2 years.';
CREATE INDEX change_log_row_idx ON platform.change_log (table_name, row_pk, occurred_at DESC);
CREATE INDEX change_log_actor_idx ON platform.change_log (actor_user_id, occurred_at DESC);
CREATE INDEX change_log_trace_idx ON platform.change_log (trace_id) WHERE trace_id IS NOT NULL;
SELECT platform.ensure_monthly_partitions('platform.change_log', 3);
CREATE TABLE platform.change_log_default PARTITION OF platform.change_log DEFAULT;

CREATE TABLE platform.feature_flags (
    key                  text        PRIMARY KEY,                 -- e.g. rides.on_demand_requests
    description          text        NOT NULL,
    is_enabled           boolean     NOT NULL DEFAULT false,
    rollout              jsonb       NOT NULL DEFAULT '{}',       -- {"percent":10,"places":["colombo"],"roles":["DRIVER"]}
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1
);
COMMENT ON TABLE platform.feature_flags IS 'Turn features on per city, role or percentage without a release; turn a broken feature off in seconds.';

CREATE TABLE platform.client_releases (
    app                  text        NOT NULL,
    platform             text        NOT NULL,
    min_supported_version text       NOT NULL,                    -- older builds are forced to update
    latest_version       text        NOT NULL,
    update_message_key   text,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    PRIMARY KEY (app, platform),
    CONSTRAINT client_releases_app_chk CHECK (app IN ('MOBILE_APP')),   -- one app for customers and drivers
    CONSTRAINT client_releases_platform_chk CHECK (platform IN ('IOS', 'ANDROID'))
);
COMMENT ON TABLE platform.client_releases IS 'Minimum app version per store build, checked at start-up. Lets us retire a buggy native build.';

-- Triggers ------------------------------------------------------------------

CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON platform.feature_flags FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON platform.client_releases FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON platform.feature_flags FOR EACH ROW EXECUTE FUNCTION platform.capture_change('key');
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON platform.client_releases FOR EACH ROW EXECUTE FUNCTION platform.capture_change('app,platform');
CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON platform.audit_log FOR EACH ROW EXECUTE FUNCTION platform.forbid_change();
CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON platform.change_log FOR EACH ROW EXECUTE FUNCTION platform.forbid_change();
