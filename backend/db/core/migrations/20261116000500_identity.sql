-- core database · identity module

-- =============================================================================
-- identity — who can sign in, from which device, with which roles.
-- Users are never hard-deleted: PDPA deletion anonymises the row, so every
-- uuid stored elsewhere stays valid forever.
-- =============================================================================

CREATE TABLE identity.users (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    status               text        NOT NULL DEFAULT 'ACTIVE',
    phone_enc            bytea,                                   -- E.164 number, encrypted
    phone_bidx           bytea,                                   -- login lookup
    phone_hint           text,                                    -- +94 77 ••• 4567
    phone_verified_at    timestamptz,
    email_enc            bytea,
    email_bidx           bytea,
    email_hint           text,                                    -- ish•••@mail.com
    email_verified_at    timestamptz,
    preferred_locale     text        NOT NULL DEFAULT 'en',
    last_login_at        timestamptz,
    suspended_reason     text,
    anonymised_at        timestamptz,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,                                    -- self on sign-up, or staff
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT users_status_chk CHECK (status IN ('ACTIVE', 'SUSPENDED', 'PENDING_DELETION', 'ANONYMISED')),
    CONSTRAINT users_locale_chk CHECK (preferred_locale IN ('en', 'si', 'ta')),
    CONSTRAINT users_phone_chk CHECK (status = 'ANONYMISED' OR (phone_enc IS NOT NULL AND phone_bidx IS NOT NULL AND phone_hint IS NOT NULL)),
    CONSTRAINT users_email_pair_chk CHECK ((email_enc IS NULL) = (email_bidx IS NULL)),
    CONSTRAINT users_anonymised_chk CHECK ((status = 'ANONYMISED') = (anonymised_at IS NOT NULL))
);
COMMENT ON TABLE identity.users IS 'One account per human, whatever roles they hold. Holds sign-in identifiers only; names and KYC live in the profile module.';
CREATE UNIQUE INDEX users_phone_bidx_key ON identity.users (phone_bidx) WHERE phone_bidx IS NOT NULL;
CREATE UNIQUE INDEX users_email_bidx_key ON identity.users (email_bidx) WHERE email_bidx IS NOT NULL;

CREATE TABLE identity.roles (
    code                 text        PRIMARY KEY,                 -- CUSTOMER, DRIVER, PARTNER, SUPPORT, FINANCE, ADMIN, SUPER_ADMIN
    name                 text        NOT NULL,
    is_staff             boolean     NOT NULL,                    -- staff roles only reachable through the admin console + SSO
    description          text,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1
);
COMMENT ON TABLE identity.roles IS 'Role catalogue. Customer and driver are self-service roles; staff roles are granted by an admin.';

CREATE TABLE identity.permissions (
    code                 text        PRIMARY KEY,                 -- e.g. trip.post, booking.create, kyc.review, payout.approve
    description          text        NOT NULL,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1
);
COMMENT ON TABLE identity.permissions IS 'Fine-grained permissions checked server-side on every endpoint.';

CREATE TABLE identity.role_permissions (
    role_code            text        NOT NULL REFERENCES identity.roles (code),
    permission_code      text        NOT NULL REFERENCES identity.permissions (code),
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid        DEFAULT platform.current_actor(),
    PRIMARY KEY (role_code, permission_code)
);
COMMENT ON TABLE identity.role_permissions IS 'Which permissions each role grants (many-to-many). Removals are kept in platform.change_log.';

CREATE TABLE identity.user_roles (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id              uuid        NOT NULL REFERENCES identity.users (id),
    role_code            text        NOT NULL REFERENCES identity.roles (code),
    revoked_at           timestamptz,
    revoked_by_user_id   uuid        REFERENCES identity.users (id),
    revoke_reason        text,
    created_at           timestamptz NOT NULL DEFAULT now(),      -- granted at
    created_by           uuid,                                    -- granted by (null = self-service sign-up)
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT user_roles_revoke_chk CHECK ((revoked_at IS NULL) = (revoked_by_user_id IS NULL AND revoke_reason IS NULL) OR revoked_at IS NOT NULL)
);
COMMENT ON TABLE identity.user_roles IS 'Roles held by a user. A person can be both CUSTOMER and DRIVER. Revoked rows are kept as history.';
CREATE UNIQUE INDEX user_roles_active_key ON identity.user_roles (user_id, role_code) WHERE revoked_at IS NULL;

CREATE TABLE identity.external_identities (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id              uuid        NOT NULL REFERENCES identity.users (id),
    provider             text        NOT NULL,
    provider_subject     text        NOT NULL,                    -- stable subject id from the IdP
    email_hint           text,
    last_used_at         timestamptz,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT external_identities_provider_chk CHECK (provider IN ('GOOGLE_WORKSPACE')),
    CONSTRAINT external_identities_subject_key UNIQUE (provider, provider_subject)
);
COMMENT ON TABLE identity.external_identities IS 'SSO links for staff (Google Workspace). Customers and drivers sign in with phone OTP only.';

CREATE TABLE identity.devices (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id              uuid        NOT NULL REFERENCES identity.users (id),
    app                  text        NOT NULL,
    platform             text        NOT NULL,
    fingerprint_hash     bytea       NOT NULL,                    -- hashed device fingerprint (OTP abuse defence)
    model                text,
    os_version           text,
    app_version          text,
    last_seen_at         timestamptz NOT NULL DEFAULT now(),
    blocked_at           timestamptz,
    blocked_reason       text,
    created_at           timestamptz NOT NULL DEFAULT now(),      -- first seen
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT devices_app_chk CHECK (app IN ('MOBILE_APP', 'CUSTOMER_WEB', 'ADMIN_WEB')),   -- one mobile app; screens follow the user's role
    CONSTRAINT devices_platform_chk CHECK (platform IN ('IOS', 'ANDROID', 'WEB')),
    CONSTRAINT devices_fingerprint_key UNIQUE (user_id, app, fingerprint_hash)
);
COMMENT ON TABLE identity.devices IS 'Devices a user has signed in from. Used for session binding, fraud checks and remote sign-out.';

CREATE TABLE identity.sessions (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id              uuid        NOT NULL REFERENCES identity.users (id),
    device_id            uuid        REFERENCES identity.devices (id),
    app                  text        NOT NULL,
    created_ip           inet,
    user_agent           text,
    last_seen_at         timestamptz NOT NULL DEFAULT now(),
    expires_at           timestamptz NOT NULL,                    -- absolute lifetime, e.g. 60 days
    revoked_at           timestamptz,
    revoke_reason        text,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT sessions_app_chk CHECK (app IN ('MOBILE_APP', 'CUSTOMER_WEB', 'ADMIN_WEB')),
    CONSTRAINT sessions_revoke_reason_chk CHECK (revoke_reason IN ('LOGOUT', 'TOKEN_REUSE', 'ADMIN', 'USER_SUSPENDED', 'PHONE_CHANGED', 'EXPIRED')),
    CONSTRAINT sessions_revoke_chk CHECK ((revoked_at IS NULL) = (revoke_reason IS NULL))
);
COMMENT ON TABLE identity.sessions IS 'A signed-in session on one device. Access JWTs (15 min) are minted from it; revoking it signs the device out.';
CREATE INDEX sessions_user_active_idx ON identity.sessions (user_id) WHERE revoked_at IS NULL;      -- "sign out all devices", token refresh
CREATE INDEX sessions_device_active_idx ON identity.sessions (device_id) WHERE revoked_at IS NULL;  -- block / sign out one device

CREATE TABLE identity.refresh_tokens (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    session_id           uuid        NOT NULL REFERENCES identity.sessions (id),
    token_hash           bytea       NOT NULL UNIQUE,             -- SHA-256 of the opaque token; the token itself is never stored
    expires_at           timestamptz NOT NULL,
    rotated_at           timestamptz,                             -- set when exchanged for a new token
    replaced_by_id       uuid        REFERENCES identity.refresh_tokens (id),
    revoked_at           timestamptz,
    created_at           timestamptz NOT NULL DEFAULT now()       -- issued at
);
COMMENT ON TABLE identity.refresh_tokens IS 'Rotating refresh tokens. Presenting an already-rotated token means theft: the whole session is revoked. Purged 30 days after expiry.';
CREATE INDEX refresh_tokens_session_idx ON identity.refresh_tokens (session_id);

CREATE TABLE identity.otp_requests (
    id                   bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    phone_bidx           bytea       NOT NULL,
    user_id              uuid        REFERENCES identity.users (id), -- null until the number is registered
    purpose              text        NOT NULL,
    app                  text        NOT NULL,
    ip                   inet,
    device_fingerprint_hash bytea,
    status               text        NOT NULL DEFAULT 'SENT',
    verify_attempts      smallint    NOT NULL DEFAULT 0,
    sms_provider         text,
    provider_message_id  text,
    verified_at          timestamptz,
    request_id           text,
    created_at           timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT otp_requests_purpose_chk CHECK (purpose IN ('LOGIN', 'CHANGE_PHONE', 'STEP_UP')),
    CONSTRAINT otp_requests_status_chk CHECK (status IN ('SENT', 'VERIFIED', 'EXPIRED', 'TOO_MANY_ATTEMPTS', 'DELIVERY_FAILED', 'BLOCKED')),
    CONSTRAINT otp_requests_attempts_chk CHECK (verify_attempts BETWEEN 0 AND 10)
);
COMMENT ON TABLE identity.otp_requests IS 'Durable log of OTP sends for fraud and SMS-cost analysis. The code itself lives only in Redis (hashed, 5-minute TTL). Kept 90 days.';
CREATE INDEX otp_requests_phone_idx ON identity.otp_requests (phone_bidx, created_at DESC);       -- fraud review per number
CREATE INDEX otp_requests_ip_idx ON identity.otp_requests (ip, created_at DESC);                  -- SMS-pumping review per IP
CREATE INDEX otp_requests_created_brin ON identity.otp_requests USING brin (created_at);          -- 90-day purge

CREATE TABLE identity.legal_document_versions (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    doc_type             text        NOT NULL,
    version              text        NOT NULL,
    effective_at         timestamptz NOT NULL,
    content_url          text        NOT NULL,
    content_sha256       bytea       NOT NULL,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid        DEFAULT platform.current_actor(),
    CONSTRAINT legal_document_versions_type_chk CHECK (doc_type IN ('TERMS', 'PRIVACY', 'DRIVER_AGREEMENT')),
    CONSTRAINT legal_document_versions_key UNIQUE (doc_type, version)
);
COMMENT ON TABLE identity.legal_document_versions IS 'Published versions of Terms, Privacy Policy and the Driver Agreement, so consent can point to the exact text accepted. Never edited: a change is a new version.';

CREATE TABLE identity.consent_records (
    id                   bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id              uuid        NOT NULL REFERENCES identity.users (id),
    consent_type         text        NOT NULL,
    document_version_id  uuid        REFERENCES identity.legal_document_versions (id),
    granted              boolean     NOT NULL,                    -- false = withdrawn
    source_app           text        NOT NULL,
    ip                   inet,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid        DEFAULT platform.current_actor(),
    CONSTRAINT consent_records_type_chk CHECK (consent_type IN ('TERMS', 'PRIVACY', 'DRIVER_AGREEMENT', 'MARKETING_SMS', 'MARKETING_EMAIL', 'MARKETING_PUSH', 'BACKGROUND_LOCATION')),
    CONSTRAINT consent_records_doc_chk CHECK (consent_type NOT IN ('TERMS', 'PRIVACY', 'DRIVER_AGREEMENT') OR document_version_id IS NOT NULL)
);
COMMENT ON TABLE identity.consent_records IS 'Append-only PDPA consent trail. The latest row per (user, consent_type) is the current state.';
CREATE INDEX consent_records_user_idx ON identity.consent_records (user_id, consent_type, created_at DESC);

CREATE TABLE identity.data_subject_requests (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id              uuid        NOT NULL REFERENCES identity.users (id),
    request_type         text        NOT NULL,
    status               text        NOT NULL DEFAULT 'RECEIVED',
    due_at               timestamptz NOT NULL,
    completed_at         timestamptz,
    handled_by_user_id   uuid        REFERENCES identity.users (id),
    export_object_key    text,                                    -- R2 key of the export bundle (signed URL, short expiry)
    notes                text,
    created_at           timestamptz NOT NULL DEFAULT now(),      -- requested at
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT data_subject_requests_type_chk CHECK (request_type IN ('EXPORT', 'DELETE', 'CORRECT', 'RESTRICT')),
    CONSTRAINT data_subject_requests_status_chk CHECK (status IN ('RECEIVED', 'VERIFIED', 'IN_PROGRESS', 'COMPLETED', 'REJECTED'))
);
COMMENT ON TABLE identity.data_subject_requests IS 'PDPA requests to export, delete, correct or restrict personal data, tracked to completion.';

-- Triggers ------------------------------------------------------------------

CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON identity.users FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON identity.roles FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON identity.permissions FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON identity.user_roles FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON identity.external_identities FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON identity.devices FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON identity.sessions FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON identity.data_subject_requests FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON identity.users FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON identity.roles FOR EACH ROW EXECUTE FUNCTION platform.capture_change('code');
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON identity.role_permissions FOR EACH ROW EXECUTE FUNCTION platform.capture_change('role_code,permission_code');
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON identity.user_roles FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON identity.external_identities FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON identity.data_subject_requests FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');
CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON identity.consent_records FOR EACH ROW EXECUTE FUNCTION platform.forbid_change();
CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON identity.legal_document_versions FOR EACH ROW EXECUTE FUNCTION platform.forbid_change();
