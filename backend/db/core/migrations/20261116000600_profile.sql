-- core database · profile module (users & KYC)

-- =============================================================================
-- profile — users & KYC: names, customer/driver profiles, KYC documents,
-- saved addresses, emergency contacts.
-- =============================================================================

CREATE TABLE profile.user_profiles (
    user_id              uuid        PRIMARY KEY,                 -- ref: identity.users
    full_name            text        NOT NULL,
    preferred_name       text,                                    -- "Welcome back, Ishan"
    avatar_object_key    text,                                    -- R2 key
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT user_profiles_name_chk CHECK (length(full_name) BETWEEN 2 AND 120)
);
COMMENT ON TABLE profile.user_profiles IS 'Personal details shown in the apps. Shares its primary key with identity.users (1:1).';
CREATE INDEX user_profiles_full_name_trgm_idx ON profile.user_profiles USING gin (full_name gin_trgm_ops); -- support console name search

CREATE TABLE profile.customer_profiles (
    user_id              uuid        PRIMARY KEY REFERENCES profile.user_profiles (user_id),
    rating_avg           numeric(3, 2),                           -- derived from reviews.ratings (event-updated)
    rating_count         integer     NOT NULL DEFAULT 0,
    completed_booking_count integer  NOT NULL DEFAULT 0,
    cancelled_booking_count integer  NOT NULL DEFAULT 0,
    no_show_count        integer     NOT NULL DEFAULT 0,
    cash_payment_allowed boolean     NOT NULL DEFAULT true,       -- switched off after repeated cash no-shows
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT customer_profiles_rating_chk CHECK (rating_avg IS NULL OR rating_avg BETWEEN 1 AND 5)
);
COMMENT ON TABLE profile.customer_profiles IS 'Customer-side facts: rating and reliability counters used for safety thresholds.';

CREATE TABLE profile.driver_profiles (
    user_id              uuid        PRIMARY KEY REFERENCES profile.user_profiles (user_id),
    status               text        NOT NULL DEFAULT 'ONBOARDING',
    operator_kind        text        NOT NULL DEFAULT 'INDIVIDUAL',
    business_name        text,                                    -- e.g. "Lanka Travels" for bus operators
    approved_at          timestamptz,
    approved_by_user_id  uuid,                                    -- ref: identity.users (staff)
    suspended_at         timestamptz,
    suspended_reason     text,                                    -- e.g. CASH_COMMISSION_OVERDUE, LOW_RATING, DOCUMENT_EXPIRED
    rating_avg           numeric(3, 2),
    rating_count         integer     NOT NULL DEFAULT 0,
    completed_trip_count integer     NOT NULL DEFAULT 0,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT driver_profiles_status_chk CHECK (status IN ('ONBOARDING', 'PENDING_REVIEW', 'APPROVED', 'REJECTED', 'SUSPENDED', 'DEACTIVATED')),
    CONSTRAINT driver_profiles_operator_chk CHECK (operator_kind IN ('INDIVIDUAL', 'BUSINESS')),
    CONSTRAINT driver_profiles_business_chk CHECK (operator_kind = 'INDIVIDUAL' OR business_name IS NOT NULL),
    CONSTRAINT driver_profiles_approved_chk CHECK (status <> 'APPROVED' OR approved_at IS NOT NULL),
    CONSTRAINT driver_profiles_rating_chk CHECK (rating_avg IS NULL OR rating_avg BETWEEN 1 AND 5)
);
COMMENT ON TABLE profile.driver_profiles IS 'Driver / owner onboarding and standing. The DRIVER role says what the user is; this status says whether they may operate right now.';

CREATE TABLE profile.driver_status_history (
    id                   bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    driver_user_id       uuid        NOT NULL REFERENCES profile.driver_profiles (user_id),
    from_status          text,
    to_status            text        NOT NULL,
    actor_kind           text        NOT NULL,
    actor_user_id        uuid,                                    -- ref: identity.users
    reason               text,
    trace_id             text,
    occurred_at          timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT driver_status_history_actor_chk CHECK (actor_kind IN ('CUSTOMER', 'DRIVER', 'STAFF', 'SYSTEM'))
);
COMMENT ON TABLE profile.driver_status_history IS 'Append-only trail of every driver status change (who approved, who suspended, why). Written by trigger.';
CREATE INDEX driver_status_history_driver_idx ON profile.driver_status_history (driver_user_id, occurred_at DESC);

CREATE TABLE profile.driver_documents (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    driver_user_id       uuid        NOT NULL REFERENCES profile.driver_profiles (user_id),
    document_type_code   text        NOT NULL,
    subject_kind         text        NOT NULL DEFAULT 'DRIVER',   -- pins the FK below to driver document types
    document_number_enc  bytea,                                   -- NIC / licence number, encrypted
    document_number_bidx bytea,                                   -- stops one NIC or licence being used by two accounts
    document_number_hint text,                                    -- ••••••789V
    issued_on            date,
    expires_on           date,
    status               text        NOT NULL DEFAULT 'PENDING',
    reviewed_at          timestamptz,
    reviewed_by_user_id  uuid,                                    -- ref: identity.users (staff)
    rejection_reason     text,
    created_at           timestamptz NOT NULL DEFAULT now(),      -- submitted at
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT driver_documents_type_fkey FOREIGN KEY (document_type_code, subject_kind) REFERENCES ref.document_types (code, applies_to),
    CONSTRAINT driver_documents_subject_chk CHECK (subject_kind = 'DRIVER'),
    CONSTRAINT driver_documents_status_chk CHECK (status IN ('PENDING', 'APPROVED', 'REJECTED', 'EXPIRED', 'SUPERSEDED')),
    CONSTRAINT driver_documents_number_pair_chk CHECK ((document_number_enc IS NULL) = (document_number_bidx IS NULL)),
    CONSTRAINT driver_documents_review_chk CHECK (status IN ('PENDING', 'SUPERSEDED') OR reviewed_at IS NOT NULL),
    CONSTRAINT driver_documents_dates_chk CHECK (expires_on IS NULL OR issued_on IS NULL OR expires_on > issued_on)
);
COMMENT ON TABLE profile.driver_documents IS 'KYC documents for a driver (NIC, driving licence). Reviewed by an admin; numbers are encrypted.';
CREATE UNIQUE INDEX driver_documents_live_key ON profile.driver_documents (driver_user_id, document_type_code) WHERE status IN ('PENDING', 'APPROVED');
CREATE UNIQUE INDEX driver_documents_number_key ON profile.driver_documents (document_type_code, document_number_bidx) WHERE status IN ('PENDING', 'APPROVED') AND document_number_bidx IS NOT NULL;
CREATE INDEX driver_documents_driver_idx ON profile.driver_documents (driver_user_id, created_at DESC); -- full document history per driver
CREATE INDEX driver_documents_review_queue_idx ON profile.driver_documents (created_at) WHERE status = 'PENDING';
CREATE INDEX driver_documents_expiry_idx ON profile.driver_documents (expires_on) WHERE status = 'APPROVED';

CREATE TABLE profile.driver_document_files (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    document_id          uuid        NOT NULL REFERENCES profile.driver_documents (id),
    side                 text        NOT NULL,
    object_key           text        NOT NULL UNIQUE,             -- private R2 bucket, served only via short-lived signed URL
    content_type         text        NOT NULL,
    size_bytes           integer     NOT NULL,
    sha256               bytea       NOT NULL,
    malware_scan_status  text        NOT NULL DEFAULT 'PENDING',
    created_at           timestamptz NOT NULL DEFAULT now(),      -- uploaded at
    created_by           uuid        DEFAULT platform.current_actor(),
    CONSTRAINT driver_document_files_side_chk CHECK (side IN ('FRONT', 'BACK', 'SINGLE', 'SELFIE')),
    CONSTRAINT driver_document_files_type_chk CHECK (content_type IN ('image/jpeg', 'image/png', 'image/heic', 'application/pdf')),
    CONSTRAINT driver_document_files_size_chk CHECK (size_bytes BETWEEN 1 AND 10485760),
    CONSTRAINT driver_document_files_scan_chk CHECK (malware_scan_status IN ('PENDING', 'CLEAN', 'INFECTED'))
);
COMMENT ON TABLE profile.driver_document_files IS 'Uploaded images or PDFs of a driver document (front, back, selfie).';
CREATE INDEX driver_document_files_document_idx ON profile.driver_document_files (document_id);

CREATE TABLE profile.saved_addresses (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id              uuid        NOT NULL REFERENCES profile.user_profiles (user_id),
    label_kind           text        NOT NULL,
    label                text,                                    -- custom name when label_kind = OTHER
    address_text         text        NOT NULL,
    place_id             integer     REFERENCES ref.places (id),
    location             geography(Point, 4326) NOT NULL,
    google_place_id      text,
    is_default           boolean     NOT NULL DEFAULT false,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT saved_addresses_kind_chk CHECK (label_kind IN ('HOME', 'WORK', 'OTHER')),
    CONSTRAINT saved_addresses_label_chk CHECK (label_kind <> 'OTHER' OR label IS NOT NULL)
);
COMMENT ON TABLE profile.saved_addresses IS 'Profile → Saved Addresses. One HOME, one WORK, any number of OTHER. Deleting is a real delete; the change log keeps the trail.';
CREATE INDEX saved_addresses_user_idx ON profile.saved_addresses (user_id);
CREATE UNIQUE INDEX saved_addresses_home_work_key ON profile.saved_addresses (user_id, label_kind) WHERE label_kind IN ('HOME', 'WORK');
CREATE UNIQUE INDEX saved_addresses_default_key ON profile.saved_addresses (user_id) WHERE is_default;

CREATE TABLE profile.emergency_contacts (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id              uuid        NOT NULL REFERENCES profile.user_profiles (user_id),
    full_name            text        NOT NULL,
    relationship         text,
    phone_enc            bytea       NOT NULL,
    phone_bidx           bytea       NOT NULL,
    phone_hint           text        NOT NULL,
    is_primary           boolean     NOT NULL DEFAULT false,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT emergency_contacts_phone_key UNIQUE (user_id, phone_bidx)
);
COMMENT ON TABLE profile.emergency_contacts IS 'People who receive live trip location and SOS alerts. Up to 3 per user (enforced in the API).';
CREATE UNIQUE INDEX emergency_contacts_primary_key ON profile.emergency_contacts (user_id) WHERE is_primary;

-- Triggers ------------------------------------------------------------------

CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON profile.user_profiles FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON profile.customer_profiles FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON profile.driver_profiles FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON profile.driver_documents FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON profile.saved_addresses FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON profile.emergency_contacts FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON profile.user_profiles FOR EACH ROW EXECUTE FUNCTION platform.capture_change('user_id');
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON profile.driver_profiles FOR EACH ROW EXECUTE FUNCTION platform.capture_change('user_id');
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON profile.driver_documents FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON profile.saved_addresses FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON profile.emergency_contacts FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');
CREATE TRIGGER log_status AFTER INSERT OR UPDATE OF status ON profile.driver_profiles
    FOR EACH ROW EXECUTE FUNCTION platform.log_status_change('profile.driver_status_history', 'driver_user_id', 'user_id');
CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON profile.driver_status_history FOR EACH ROW EXECUTE FUNCTION platform.forbid_change();
