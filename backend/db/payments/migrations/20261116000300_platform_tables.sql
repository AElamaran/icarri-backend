-- payments database · platform: outbox, dedupe, audit, change log

-- =============================================================================
-- platform (payments copy)
-- =============================================================================

CREATE TABLE platform.outbox_events (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    module               text        NOT NULL DEFAULT 'payments',
    aggregate_type       text        NOT NULL,
    aggregate_id         uuid        NOT NULL,
    event_type           text        NOT NULL,                    -- payment.succeeded, payout.paid…
    event_version        smallint    NOT NULL DEFAULT 1,
    ordering_key         text,
    payload              jsonb       NOT NULL,
    actor_user_id        uuid        DEFAULT platform.current_actor(),
    trace_id             text        DEFAULT nullif(current_setting('app.trace_id', true), ''),
    occurred_at          timestamptz NOT NULL DEFAULT now(),
    published_at         timestamptz,
    publish_attempts     integer     NOT NULL DEFAULT 0,
    last_error           text
);
COMMENT ON TABLE platform.outbox_events IS 'Transactional outbox of the Payments service.';
CREATE INDEX outbox_events_unpublished_idx ON platform.outbox_events (occurred_at) WHERE published_at IS NULL;
CREATE INDEX outbox_events_aggregate_idx ON platform.outbox_events (aggregate_type, aggregate_id, occurred_at);
CREATE INDEX outbox_events_occurred_brin ON platform.outbox_events USING brin (occurred_at);

CREATE TABLE platform.processed_events (
    consumer             text        NOT NULL,
    event_id             uuid        NOT NULL,
    processed_at         timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (consumer, event_id)
);
COMMENT ON TABLE platform.processed_events IS 'Consumer-side dedupe for events the Payments service reacts to (booking.completed, booking.cancelled…).';
CREATE INDEX processed_events_brin ON platform.processed_events USING brin (processed_at);

CREATE TABLE platform.audit_log (
    id                   bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    occurred_at          timestamptz NOT NULL DEFAULT now(),
    actor_user_id        uuid        DEFAULT platform.current_actor(),
    actor_kind           text        NOT NULL DEFAULT coalesce(nullif(current_setting('app.actor_kind', true), ''), 'SYSTEM'),
    actor_roles          text[]      NOT NULL DEFAULT '{}',
    actor_ip             inet,
    action               text        NOT NULL,                    -- payout.approve, refund.create, commission_rule.create…
    target_type          text        NOT NULL,
    target_id            text        NOT NULL,
    outcome              text        NOT NULL DEFAULT 'SUCCESS',
    reason               text,
    before_data          jsonb,
    after_data           jsonb,
    request_id           text        DEFAULT nullif(current_setting('app.request_id', true), ''),
    trace_id             text        DEFAULT nullif(current_setting('app.trace_id', true), ''),
    CONSTRAINT audit_log_actor_kind_chk CHECK (actor_kind IN ('CUSTOMER', 'DRIVER', 'STAFF', 'SYSTEM')),
    CONSTRAINT audit_log_outcome_chk CHECK (outcome IN ('SUCCESS', 'DENIED', 'FAILED'))
);
COMMENT ON TABLE platform.audit_log IS 'Append-only log of every finance and admin action on money, including denied attempts. Kept 7 years.';
CREATE INDEX audit_log_target_idx ON platform.audit_log (target_type, target_id, occurred_at DESC);
CREATE INDEX audit_log_actor_idx ON platform.audit_log (actor_user_id, occurred_at DESC);
CREATE INDEX audit_log_occurred_brin ON platform.audit_log USING brin (occurred_at);

CREATE TABLE platform.change_log (
    id                   bigint      GENERATED ALWAYS AS IDENTITY,
    occurred_at          timestamptz NOT NULL DEFAULT now(),
    table_name           text        NOT NULL,
    row_pk               text        NOT NULL,
    operation            text        NOT NULL,
    changed_columns      text[],
    old_values           jsonb,
    new_values           jsonb,
    actor_kind           text        NOT NULL,
    actor_user_id        uuid,
    request_id           text,
    trace_id             text,
    txid                 bigint      NOT NULL DEFAULT txid_current(),
    PRIMARY KEY (id, occurred_at),
    CONSTRAINT change_log_operation_chk CHECK (operation IN ('INSERT', 'UPDATE', 'DELETE'))
) PARTITION BY RANGE (occurred_at);
COMMENT ON TABLE platform.change_log IS 'Row-level data history for money tables, written by trigger. Monthly partitions, kept 7 years.';
CREATE INDEX change_log_row_idx ON platform.change_log (table_name, row_pk, occurred_at DESC);
CREATE INDEX change_log_actor_idx ON platform.change_log (actor_user_id, occurred_at DESC);
SELECT platform.ensure_monthly_partitions('platform.change_log', 3);
CREATE TABLE platform.change_log_default PARTITION OF platform.change_log DEFAULT;

-- Triggers ------------------------------------------------------------------

CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON platform.audit_log FOR EACH ROW EXECUTE FUNCTION platform.forbid_change();

CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON platform.change_log FOR EACH ROW EXECUTE FUNCTION platform.forbid_change();
