-- core database · tracking module

-- =============================================================================
-- tracking — GPS samples during trips, batched in by the Realtime gateway.
-- Live positions are in Redis; only on-trip samples are kept here (PDPA:
-- data minimisation). Monthly partitions, dropped after 180 days.
-- =============================================================================

CREATE TABLE tracking.location_samples (
    driver_user_id       uuid        NOT NULL,                    -- ref: profile.driver_profiles
    recorded_at          timestamptz NOT NULL,                    -- device clock, validated against server time
    trip_id              uuid        NOT NULL,                    -- ref: trips.trips
    location             geography(Point, 4326) NOT NULL,
    accuracy_m           real,
    speed_mps            real,
    heading_deg          smallint,
    created_at           timestamptz NOT NULL DEFAULT now(),      -- received by the server
    PRIMARY KEY (driver_user_id, recorded_at),
    CONSTRAINT location_samples_heading_chk CHECK (heading_deg IS NULL OR heading_deg BETWEEN 0 AND 359)
) PARTITION BY RANGE (recorded_at);
COMMENT ON TABLE tracking.location_samples IS 'Trip path history for safety, disputes and distance checks. High volume: partitioned by month.';
CREATE INDEX location_samples_trip_idx ON tracking.location_samples (trip_id, recorded_at);
SELECT platform.ensure_monthly_partitions('tracking.location_samples', 3);
CREATE TABLE tracking.location_samples_default PARTITION OF tracking.location_samples DEFAULT;
