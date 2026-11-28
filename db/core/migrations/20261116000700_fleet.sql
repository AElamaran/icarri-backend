-- core database · fleet module

-- =============================================================================
-- fleet — vehicles, seat layouts, vehicle documents and who may drive them.
-- =============================================================================

CREATE TABLE fleet.seat_layouts (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    vehicle_type_code    text        NOT NULL REFERENCES ref.vehicle_types (code),
    name                 text        NOT NULL,                    -- "Toyota HiAce 15-seat"
    total_seats          smallint    NOT NULL,                    -- bookable passenger seats
    grid_rows            smallint    NOT NULL,
    grid_cols            smallint    NOT NULL,
    is_template          boolean     NOT NULL DEFAULT false,      -- system templates owners can pick from
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT seat_layouts_size_chk CHECK (total_seats > 0 AND grid_rows > 0 AND grid_cols > 0)
);
COMMENT ON TABLE fleet.seat_layouts IS 'Seat map geometry for a vehicle model ("DRIVER / FRONT" at the top, numbered seats below).';

CREATE TABLE fleet.seat_layout_seats (
    layout_id            uuid        NOT NULL REFERENCES fleet.seat_layouts (id),
    seat_no              smallint    NOT NULL,
    label                text        NOT NULL,                    -- what the customer sees ("6", "A1")
    grid_row             smallint    NOT NULL,
    grid_col             smallint    NOT NULL,
    seat_kind            text        NOT NULL DEFAULT 'STANDARD',
    is_bookable          boolean     NOT NULL DEFAULT true,       -- false for the driver and crew seats
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid        DEFAULT platform.current_actor(),
    PRIMARY KEY (layout_id, seat_no),
    CONSTRAINT seat_layout_seats_cell_key UNIQUE (layout_id, grid_row, grid_col),
    CONSTRAINT seat_layout_seats_kind_chk CHECK (seat_kind IN ('STANDARD', 'FRONT', 'DRIVER', 'CREW'))
);
COMMENT ON TABLE fleet.seat_layout_seats IS 'Individual seats of a layout and their position on the grid. Replaced as a set when the layout changes.';

CREATE TABLE fleet.vehicles (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_user_id        uuid        NOT NULL,                    -- ref: identity.users (driver / owner)
    vehicle_type_code    text        NOT NULL REFERENCES ref.vehicle_types (code),
    seat_layout_id       uuid        REFERENCES fleet.seat_layouts (id), -- required when the type has seat_selection
    make                 text        NOT NULL,                    -- Toyota
    model                text        NOT NULL,                    -- HiAce
    model_year           smallint,
    colour               text,
    plate_no             text        NOT NULL,                    -- as printed: "WP CAB-1234"
    plate_no_normalized  text        NOT NULL,                    -- "WPCAB1234", used for uniqueness and search
    passenger_capacity   smallint    NOT NULL,
    status               text        NOT NULL DEFAULT 'DRAFT',
    approved_at          timestamptz,
    approved_by_user_id  uuid,                                    -- ref: identity.users (staff)
    rejection_reason     text,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT vehicles_status_chk CHECK (status IN ('DRAFT', 'PENDING_REVIEW', 'APPROVED', 'REJECTED', 'SUSPENDED', 'RETIRED')),
    CONSTRAINT vehicles_plate_chk CHECK (plate_no_normalized ~ '^[A-Z0-9]{4,12}$'),
    CONSTRAINT vehicles_capacity_chk CHECK (passenger_capacity BETWEEN 1 AND 80),
    CONSTRAINT vehicles_year_chk CHECK (model_year IS NULL OR model_year BETWEEN 1950 AND 2100),
    CONSTRAINT vehicles_approved_chk CHECK (status <> 'APPROVED' OR approved_at IS NOT NULL)
);
COMMENT ON TABLE fleet.vehicles IS 'Vehicles registered by drivers / owners. Must be APPROVED (documents checked) before a trip can use it.';
CREATE UNIQUE INDEX vehicles_plate_key ON fleet.vehicles (plate_no_normalized) WHERE status <> 'RETIRED';
CREATE INDEX vehicles_owner_idx ON fleet.vehicles (owner_user_id);
CREATE INDEX vehicles_review_queue_idx ON fleet.vehicles (created_at) WHERE status = 'PENDING_REVIEW';

CREATE TABLE fleet.vehicle_drivers (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    vehicle_id           uuid        NOT NULL REFERENCES fleet.vehicles (id),
    driver_user_id       uuid        NOT NULL,                    -- ref: profile.driver_profiles
    relation             text        NOT NULL,
    unassigned_at        timestamptz,
    unassigned_by_user_id uuid,                                   -- ref: identity.users
    created_at           timestamptz NOT NULL DEFAULT now(),      -- assigned at
    created_by           uuid,                                    -- assigned by
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT vehicle_drivers_relation_chk CHECK (relation IN ('OWNER_DRIVER', 'ASSIGNED_DRIVER'))
);
COMMENT ON TABLE fleet.vehicle_drivers IS 'Who may drive a vehicle. Supports an owner who drives, and an owner who hires drivers, without a schema change.';
CREATE UNIQUE INDEX vehicle_drivers_active_key ON fleet.vehicle_drivers (vehicle_id, driver_user_id) WHERE unassigned_at IS NULL;
CREATE INDEX vehicle_drivers_driver_idx ON fleet.vehicle_drivers (driver_user_id) WHERE unassigned_at IS NULL;

CREATE TABLE fleet.vehicle_documents (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    vehicle_id           uuid        NOT NULL REFERENCES fleet.vehicles (id),
    document_type_code   text        NOT NULL,
    subject_kind         text        NOT NULL DEFAULT 'VEHICLE',
    document_number_hint text,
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
    CONSTRAINT vehicle_documents_type_fkey FOREIGN KEY (document_type_code, subject_kind) REFERENCES ref.document_types (code, applies_to),
    CONSTRAINT vehicle_documents_subject_chk CHECK (subject_kind = 'VEHICLE'),
    CONSTRAINT vehicle_documents_status_chk CHECK (status IN ('PENDING', 'APPROVED', 'REJECTED', 'EXPIRED', 'SUPERSEDED')),
    CONSTRAINT vehicle_documents_review_chk CHECK (status IN ('PENDING', 'SUPERSEDED') OR reviewed_at IS NOT NULL)
);
COMMENT ON TABLE fleet.vehicle_documents IS 'Registration, revenue licence and insurance for a vehicle. Expiry dates drive reminder and auto-suspend jobs.';
CREATE UNIQUE INDEX vehicle_documents_live_key ON fleet.vehicle_documents (vehicle_id, document_type_code) WHERE status IN ('PENDING', 'APPROVED');
CREATE INDEX vehicle_documents_expiry_idx ON fleet.vehicle_documents (expires_on) WHERE status = 'APPROVED';
CREATE INDEX vehicle_documents_review_queue_idx ON fleet.vehicle_documents (created_at) WHERE status = 'PENDING';

CREATE TABLE fleet.vehicle_files (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    vehicle_id           uuid        NOT NULL REFERENCES fleet.vehicles (id),
    vehicle_document_id  uuid        REFERENCES fleet.vehicle_documents (id),
    kind                 text        NOT NULL,
    object_key           text        NOT NULL UNIQUE,
    content_type         text        NOT NULL,
    size_bytes           integer     NOT NULL,
    sha256               bytea       NOT NULL,
    malware_scan_status  text        NOT NULL DEFAULT 'PENDING',
    created_at           timestamptz NOT NULL DEFAULT now(),      -- uploaded at
    created_by           uuid        DEFAULT platform.current_actor(),
    CONSTRAINT vehicle_files_kind_chk CHECK (kind IN ('PHOTO_FRONT', 'PHOTO_REAR', 'PHOTO_SIDE', 'PHOTO_INTERIOR', 'DOCUMENT_FRONT', 'DOCUMENT_BACK')),
    CONSTRAINT vehicle_files_document_chk CHECK ((kind LIKE 'DOCUMENT%') = (vehicle_document_id IS NOT NULL)),
    CONSTRAINT vehicle_files_size_chk CHECK (size_bytes BETWEEN 1 AND 10485760),
    CONSTRAINT vehicle_files_scan_chk CHECK (malware_scan_status IN ('PENDING', 'CLEAN', 'INFECTED'))
);
COMMENT ON TABLE fleet.vehicle_files IS 'Vehicle photos shown to customers, and scans of vehicle documents.';
CREATE INDEX vehicle_files_vehicle_idx ON fleet.vehicle_files (vehicle_id);
CREATE INDEX vehicle_files_document_idx ON fleet.vehicle_files (vehicle_document_id) WHERE vehicle_document_id IS NOT NULL;

-- Triggers ------------------------------------------------------------------

CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON fleet.seat_layouts FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON fleet.vehicles FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON fleet.vehicle_drivers FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON fleet.vehicle_documents FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON fleet.seat_layouts FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON fleet.vehicles FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON fleet.vehicle_drivers FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON fleet.vehicle_documents FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');
