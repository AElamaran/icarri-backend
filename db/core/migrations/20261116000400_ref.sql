-- core database · ref: reference data

-- =============================================================================
-- ref — reference data. Changed only by migration or super-admin; cached in Redis.
-- =============================================================================

CREATE TABLE ref.vehicle_types (
    code                 text        PRIMARY KEY,                 -- BIKE, THREE_WHEELER, CAR, VAN, BUS
    name_en              text        NOT NULL,
    name_si              text        NOT NULL,
    name_ta              text        NOT NULL,
    default_capacity     smallint    NOT NULL,                    -- passenger seats, driver excluded
    max_capacity         smallint    NOT NULL,
    seat_selection       boolean     NOT NULL,                    -- true: customer picks a seat on the seat map (VAN, BUS)
    sort_order           smallint    NOT NULL DEFAULT 0,
    is_active            boolean     NOT NULL DEFAULT true,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,                                    -- ref: identity.users (null = system)
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,                                    -- ref: identity.users
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT vehicle_types_code_chk CHECK (code ~ '^[A-Z_]+$'),
    CONSTRAINT vehicle_types_capacity_chk CHECK (default_capacity BETWEEN 1 AND max_capacity)
);
COMMENT ON TABLE ref.vehicle_types IS 'Vehicle categories offered (bike, three-wheeler, car, van, bus) with seat rules and names in English, Sinhala and Tamil.';

CREATE TABLE ref.places (
    id                   integer     GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    parent_id            integer     REFERENCES ref.places (id),  -- town → district → province
    kind                 text        NOT NULL,
    name_en              text        NOT NULL,
    name_si              text,
    name_ta              text,
    slug                 text        NOT NULL UNIQUE,             -- SEO pages: /rides/colombo-to-kandy
    centroid             geography(Point, 4326) NOT NULL,
    popularity_rank      integer     NOT NULL DEFAULT 0,
    is_active            boolean     NOT NULL DEFAULT true,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,                                    -- ref: identity.users
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,                                    -- ref: identity.users
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT places_kind_chk CHECK (kind IN ('PROVINCE', 'DISTRICT', 'CITY', 'TOWN', 'SUBURB', 'TRANSIT_HUB', 'LANDMARK'))
);
COMMENT ON TABLE ref.places IS 'Gazetteer of Sri Lankan places used for search, filters and SEO pages ("Colombo 07", "Kandy"). Exact pickup points are stored as coordinates on each row that needs them.';
CREATE INDEX places_name_en_trgm_idx ON ref.places USING gin (name_en gin_trgm_ops);
CREATE INDEX places_centroid_idx ON ref.places USING gist (centroid);

CREATE TABLE ref.document_types (
    code                 text        PRIMARY KEY,                 -- NIC, DRIVING_LICENCE, VEHICLE_REGISTRATION, REVENUE_LICENCE, INSURANCE
    applies_to           text        NOT NULL,
    name_en              text        NOT NULL,
    requires_number      boolean     NOT NULL DEFAULT true,
    requires_expiry      boolean     NOT NULL DEFAULT false,
    required_for_approval boolean    NOT NULL DEFAULT true,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,                                    -- ref: identity.users
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,                                    -- ref: identity.users
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT document_types_applies_to_chk CHECK (applies_to IN ('DRIVER', 'VEHICLE')),
    CONSTRAINT document_types_code_applies_key UNIQUE (code, applies_to)
);
COMMENT ON TABLE ref.document_types IS 'KYC document catalogue. applies_to decides whether a document belongs to a driver or to a vehicle.';

-- Triggers ------------------------------------------------------------------

CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON ref.vehicle_types FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON ref.places FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON ref.document_types FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON ref.vehicle_types FOR EACH ROW EXECUTE FUNCTION platform.capture_change('code');
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON ref.places FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON ref.document_types FOR EACH ROW EXECUTE FUNCTION platform.capture_change('code');
