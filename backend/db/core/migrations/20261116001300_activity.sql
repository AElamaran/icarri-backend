-- core database · activity read model

-- =============================================================================
-- activity — Home screen "Recent Activity". A read model projected from
-- domain events, so Home is one indexed query with no cross-module joins,
-- and it can be rebuilt at any time by replaying events.
-- =============================================================================

CREATE TABLE activity.feed_items (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id              uuid        NOT NULL,                    -- ref: identity.users
    source_event_id      uuid        NOT NULL,                    -- ref: platform.outbox_events (idempotent projection)
    item_type            text        NOT NULL,                    -- BOOKING_CONFIRMED, RIDE_ACCEPTED, TRIP_COMPLETED, PAYMENT_RECEIVED…
    title_key            text        NOT NULL,                    -- i18n key, rendered in si / ta / en by the app
    title_params         jsonb       NOT NULL DEFAULT '{}',       -- {"from":"Colombo","to":"Kandy","seat":"6"}
    subject_type         text        NOT NULL,                    -- BOOKING, TRIP, RIDE_REQUEST, PAYMENT
    subject_id           uuid        NOT NULL,
    action_kind          text,                                    -- TRACK, VIEW_RECEIPT, RATE (drives the "Track ›" button)
    occurred_at          timestamptz NOT NULL,
    dismissed_at         timestamptz,
    created_at           timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT feed_items_event_key UNIQUE (user_id, source_event_id),
    CONSTRAINT feed_items_action_chk CHECK (action_kind IN ('TRACK', 'VIEW', 'VIEW_RECEIPT', 'RATE', 'PAY'))
);
COMMENT ON TABLE activity.feed_items IS 'Per-user activity feed for the Home tab. Derived data: safe to truncate and rebuild from events.';
CREATE INDEX feed_items_user_idx ON activity.feed_items (user_id, occurred_at DESC, id DESC) WHERE dismissed_at IS NULL; -- Home: latest N, then cursor
