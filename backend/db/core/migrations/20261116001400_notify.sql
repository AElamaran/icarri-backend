-- core database · notify (Notification service)

-- =============================================================================
-- notify — owned by the Notification service (separate DB role, consumes
-- events only). Preferences, push endpoints, templates, in-app inbox and the
-- per-channel delivery log.
-- =============================================================================

CREATE TABLE notify.preferences (
    user_id              uuid        NOT NULL,                    -- ref: identity.users
    category             text        NOT NULL,
    channel              text        NOT NULL,
    is_enabled           boolean     NOT NULL,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    PRIMARY KEY (user_id, category, channel),
    CONSTRAINT preferences_category_chk CHECK (category IN ('ACCOUNT_SECURITY', 'BOOKING_UPDATES', 'TRIP_STATUS', 'PAYMENTS', 'DRIVER_REQUESTS', 'PROMOTIONS')),
    CONSTRAINT preferences_channel_chk CHECK (channel IN ('PUSH', 'SMS', 'EMAIL', 'IN_APP')),
    CONSTRAINT preferences_security_chk CHECK (category <> 'ACCOUNT_SECURITY' OR is_enabled)
);
COMMENT ON TABLE notify.preferences IS 'Profile → Notification Preferences. Missing row = category default. Security messages cannot be switched off.';

CREATE TABLE notify.push_endpoints (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id              uuid        NOT NULL,                    -- ref: identity.users
    device_id            uuid        NOT NULL,                    -- ref: identity.devices
    app                  text        NOT NULL,
    fcm_token            text        NOT NULL UNIQUE,
    is_active            boolean     NOT NULL DEFAULT true,
    last_success_at      timestamptz,
    invalidated_at       timestamptz,
    created_at           timestamptz NOT NULL DEFAULT now(),      -- registered at
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT push_endpoints_app_chk CHECK (app IN ('CUSTOMER_APP', 'DRIVER_APP'))
);
COMMENT ON TABLE notify.push_endpoints IS 'FCM tokens per device. Deactivated automatically when FCM reports the token invalid.';
CREATE INDEX push_endpoints_user_idx ON notify.push_endpoints (user_id) WHERE is_active;      -- fan-out to a user's devices
CREATE INDEX push_endpoints_device_idx ON notify.push_endpoints (device_id) WHERE is_active;  -- deactivate on sign-out

CREATE TABLE notify.templates (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    code                 text        NOT NULL,                    -- booking.confirmed
    channel              text        NOT NULL,
    locale               text        NOT NULL,
    template_version     integer     NOT NULL,
    subject              text,                                    -- email subject / push title
    body                 text        NOT NULL,
    is_active            boolean     NOT NULL DEFAULT false,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT templates_channel_chk CHECK (channel IN ('PUSH', 'SMS', 'EMAIL', 'IN_APP')),
    CONSTRAINT templates_locale_chk CHECK (locale IN ('en', 'si', 'ta')),
    CONSTRAINT templates_version_key UNIQUE (code, channel, locale, template_version)
);
COMMENT ON TABLE notify.templates IS 'Versioned message templates in Sinhala, Tamil and English. Exactly one active version per code/channel/locale.';
CREATE UNIQUE INDEX templates_active_key ON notify.templates (code, channel, locale) WHERE is_active;

CREATE TABLE notify.notifications (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id              uuid        NOT NULL,                    -- ref: identity.users
    category             text        NOT NULL,
    template_code        text        NOT NULL,
    source_event_id      uuid        NOT NULL,                    -- ref: platform.outbox_events
    title                text        NOT NULL,                    -- rendered in the user's locale
    body                 text        NOT NULL,
    data                 jsonb       NOT NULL DEFAULT '{}',       -- deep link: {"screen":"ride_tracking","booking_id":"…"}
    priority             text        NOT NULL DEFAULT 'NORMAL',
    read_at              timestamptz,
    expires_at           timestamptz,
    created_at           timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT notifications_priority_chk CHECK (priority IN ('HIGH', 'NORMAL', 'LOW')),
    CONSTRAINT notifications_event_key UNIQUE (user_id, source_event_id, template_code)
);
COMMENT ON TABLE notify.notifications IS 'In-app inbox (bell icon). One row per message per user; deliveries record how it was sent. Kept 180 days.';
CREATE INDEX notifications_user_idx ON notify.notifications (user_id, created_at DESC, id DESC); -- inbox (cursor pagination)
CREATE INDEX notifications_unread_idx ON notify.notifications (user_id) WHERE read_at IS NULL;   -- bell badge: tiny index, cheap count

CREATE TABLE notify.deliveries (
    id                   bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    notification_id      uuid        REFERENCES notify.notifications (id), -- null for OTP SMS (never stored in the inbox)
    kind                 text        NOT NULL DEFAULT 'NOTIFICATION',
    channel              text        NOT NULL,
    provider             text        NOT NULL,                    -- SMS_PRIMARY, SMS_BACKUP, FCM, SES
    destination_hint     text        NOT NULL,                    -- masked phone / email / device
    status               text        NOT NULL DEFAULT 'QUEUED',
    attempt_no           smallint    NOT NULL DEFAULT 1,
    provider_message_id  text,
    error_code           text,
    cost_micros          bigint,                                  -- SMS spend tracking and alerts
    sent_at              timestamptz,
    delivered_at         timestamptz,
    failed_at            timestamptz,
    trace_id             text,
    created_at           timestamptz NOT NULL DEFAULT now(),      -- queued at
    CONSTRAINT deliveries_kind_chk CHECK (kind IN ('NOTIFICATION', 'OTP')),
    CONSTRAINT deliveries_otp_chk CHECK ((kind = 'OTP') = (notification_id IS NULL)),
    CONSTRAINT deliveries_channel_chk CHECK (channel IN ('PUSH', 'SMS', 'EMAIL')),
    CONSTRAINT deliveries_status_chk CHECK (status IN ('QUEUED', 'SENT', 'DELIVERED', 'FAILED', 'BOUNCED'))
);
COMMENT ON TABLE notify.deliveries IS 'Every send attempt per channel and provider, with failover and cost. Kept 90 days.';
CREATE INDEX deliveries_notification_idx ON notify.deliveries (notification_id) WHERE notification_id IS NOT NULL;
CREATE INDEX deliveries_failed_idx ON notify.deliveries (created_at) WHERE status = 'FAILED';  -- retry / failover worker
CREATE INDEX deliveries_created_brin ON notify.deliveries USING brin (created_at);             -- SMS cost reports, 90-day purge

-- Triggers ------------------------------------------------------------------

CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON notify.preferences FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON notify.push_endpoints FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON notify.templates FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON notify.preferences FOR EACH ROW EXECUTE FUNCTION platform.capture_change('user_id,category,channel');
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON notify.templates FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');
