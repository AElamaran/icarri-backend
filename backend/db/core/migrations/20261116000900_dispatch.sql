-- core database · dispatch module

-- =============================================================================
-- dispatch — on-demand ride requests, the offers sent to nearby drivers, and
-- driver online/offline shifts. Planned to become its own service at growth
-- stage, so it holds no foreign keys into trips.
-- =============================================================================

CREATE TABLE dispatch.driver_shifts (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    driver_user_id       uuid        NOT NULL,                    -- ref: profile.driver_profiles
    vehicle_id           uuid        NOT NULL,                    -- ref: fleet.vehicles
    went_online_at       timestamptz NOT NULL DEFAULT now(),
    went_offline_at      timestamptz,
    offline_reason       text,
    online_location      geography(Point, 4326),
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT driver_shifts_reason_chk CHECK (offline_reason IN ('MANUAL', 'HEARTBEAT_TIMEOUT', 'SUSPENDED', 'APP_SIGNED_OUT')),
    CONSTRAINT driver_shifts_dates_chk CHECK (went_offline_at IS NULL OR went_offline_at >= went_online_at),
    CONSTRAINT driver_shifts_close_chk CHECK ((went_offline_at IS NULL) = (offline_reason IS NULL))
);
COMMENT ON TABLE dispatch.driver_shifts IS 'Durable record of the "You''re Online" toggle. Live position is in Redis GEO; this table answers "who was online when".';
CREATE UNIQUE INDEX driver_shifts_open_key ON dispatch.driver_shifts (driver_user_id) WHERE went_offline_at IS NULL; -- one open shift; "am I online?"
CREATE INDEX driver_shifts_driver_idx ON dispatch.driver_shifts (driver_user_id, went_online_at DESC);              -- "who was online when" (disputes, safety)

CREATE TABLE dispatch.ride_requests (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    request_ref          text        NOT NULL UNIQUE,
    customer_user_id     uuid        NOT NULL,                    -- ref: identity.users
    status               text        NOT NULL DEFAULT 'SEARCHING',
    vehicle_type_code    text        NOT NULL REFERENCES ref.vehicle_types (code),
    passenger_count      smallint    NOT NULL DEFAULT 1,
    pickup_label         text        NOT NULL,
    pickup_point         geography(Point, 4326) NOT NULL,
    pickup_place_id      integer     REFERENCES ref.places (id),
    dropoff_label        text        NOT NULL,
    dropoff_point        geography(Point, 4326) NOT NULL,
    dropoff_place_id     integer     REFERENCES ref.places (id),
    scheduled_for        timestamptz,                             -- null = ASAP
    offered_fare_cents   bigint,                                  -- optional customer offer
    agreed_fare_cents    bigint,                                  -- set on acceptance
    currency             char(3)     NOT NULL DEFAULT 'LKR',
    preferred_payment_method text    NOT NULL DEFAULT 'CASH',
    search_radius_m      integer     NOT NULL DEFAULT 3000,
    expires_at           timestamptz NOT NULL,
    accepted_driver_user_id uuid,                                 -- ref: profile.driver_profiles
    accepted_at          timestamptz,
    resulting_trip_id    uuid,                                    -- ref: trips.trips
    resulting_booking_id uuid,                                    -- ref: trips.bookings
    idempotency_key      text        NOT NULL,
    cancelled_at         timestamptz,
    cancel_reason        text,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT ride_requests_status_chk CHECK (status IN ('SEARCHING', 'ACCEPTED', 'NO_DRIVER_FOUND', 'CANCELLED', 'EXPIRED')),
    CONSTRAINT ride_requests_payment_chk CHECK (preferred_payment_method IN ('WALLET', 'CARD', 'CASH', 'BANK_TRANSFER')),
    CONSTRAINT ride_requests_passengers_chk CHECK (passenger_count BETWEEN 1 AND 80),
    CONSTRAINT ride_requests_fare_chk CHECK ((offered_fare_cents IS NULL OR offered_fare_cents > 0) AND (agreed_fare_cents IS NULL OR agreed_fare_cents > 0)),
    CONSTRAINT ride_requests_accepted_chk CHECK (status <> 'ACCEPTED' OR (accepted_driver_user_id IS NOT NULL AND accepted_at IS NOT NULL AND agreed_fare_cents IS NOT NULL)),
    CONSTRAINT ride_requests_idempotency_key UNIQUE (customer_user_id, idempotency_key)
);
COMMENT ON TABLE dispatch.ride_requests IS '"Request a ride now": a customer asks nearby drivers for a vehicle type between two points.';
CREATE UNIQUE INDEX ride_requests_one_active_key ON dispatch.ride_requests (customer_user_id) WHERE status = 'SEARCHING';
CREATE INDEX ride_requests_pickup_idx ON dispatch.ride_requests USING gist (pickup_point) WHERE status = 'SEARCHING';
CREATE INDEX ride_requests_expiry_idx ON dispatch.ride_requests (expires_at) WHERE status = 'SEARCHING';

CREATE TABLE dispatch.ride_request_offers (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    ride_request_id      uuid        NOT NULL REFERENCES dispatch.ride_requests (id),
    driver_user_id       uuid        NOT NULL,                    -- ref: profile.driver_profiles
    shift_id             uuid        NOT NULL REFERENCES dispatch.driver_shifts (id),
    status               text        NOT NULL DEFAULT 'PENDING',
    distance_m           integer,                                 -- driver → pickup when offered
    eta_seconds          integer,
    quoted_fare_cents    bigint,
    expires_at           timestamptz NOT NULL,                    -- e.g. 30 s to respond
    responded_at         timestamptz,
    reject_reason        text,
    created_at           timestamptz NOT NULL DEFAULT now(),      -- offered at
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT ride_request_offers_status_chk CHECK (status IN ('PENDING', 'ACCEPTED', 'REJECTED', 'EXPIRED', 'WITHDRAWN')),
    CONSTRAINT ride_request_offers_once_key UNIQUE (ride_request_id, driver_user_id),
    CONSTRAINT ride_request_offers_quote_chk CHECK (quoted_fare_cents IS NULL OR quoted_fare_cents > 0)
);
COMMENT ON TABLE dispatch.ride_request_offers IS 'Each driver a request was sent to and how they answered ("Incoming Ride Requests" → Accept / Reject).';
CREATE UNIQUE INDEX ride_request_offers_one_winner_key ON dispatch.ride_request_offers (ride_request_id) WHERE status = 'ACCEPTED';
CREATE INDEX ride_request_offers_driver_inbox_idx ON dispatch.ride_request_offers (driver_user_id, created_at DESC) WHERE status = 'PENDING'; -- "Incoming Ride Requests"
CREATE INDEX ride_request_offers_expiry_idx ON dispatch.ride_request_offers (expires_at) WHERE status = 'PENDING'; -- job: expire unanswered offers every few seconds

CREATE TABLE dispatch.ride_request_status_history (
    id                   bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    ride_request_id      uuid        NOT NULL REFERENCES dispatch.ride_requests (id),
    from_status          text,
    to_status            text        NOT NULL,
    actor_kind           text        NOT NULL,
    actor_user_id        uuid,                                    -- ref: identity.users
    reason               text,
    trace_id             text,
    occurred_at          timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT ride_request_status_history_actor_chk CHECK (actor_kind IN ('CUSTOMER', 'DRIVER', 'STAFF', 'SYSTEM'))
);
COMMENT ON TABLE dispatch.ride_request_status_history IS 'Append-only trail of ride request status changes (written by trigger).';
CREATE INDEX ride_request_status_history_req_idx ON dispatch.ride_request_status_history (ride_request_id, occurred_at);

-- Triggers ------------------------------------------------------------------

CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON dispatch.driver_shifts FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON dispatch.ride_requests FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON dispatch.ride_request_offers FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON dispatch.ride_requests FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON dispatch.ride_request_offers FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');
CREATE TRIGGER log_status AFTER INSERT OR UPDATE OF status ON dispatch.ride_requests
    FOR EACH ROW EXECUTE FUNCTION platform.log_status_change('dispatch.ride_request_status_history', 'ride_request_id');
CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON dispatch.ride_request_status_history FOR EACH ROW EXECUTE FUNCTION platform.forbid_change();
