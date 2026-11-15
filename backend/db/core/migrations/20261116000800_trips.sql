-- core database · trips module

-- =============================================================================
-- trips — posted availability (SCHEDULED) and accepted ride requests
-- (ON_DEMAND) share one model, so tracking, payment, chat and rating work the
-- same way for both.
-- =============================================================================

-- Local read model of the people shown on trip cards and passenger lists.
-- Kept in sync from profile / reviews events, so "Find a Ride" returns
-- driver name, rating and the Verified badge in ONE query, with no call to
-- the profile module per result (no N+1) and no cross-schema join.
CREATE TABLE trips.user_cards (
    user_id              uuid        PRIMARY KEY,                 -- ref: identity.users
    display_name         text        NOT NULL,                    -- preferred name or business name ("Lanka Travels")
    avatar_object_key    text,
    is_verified_driver   boolean     NOT NULL DEFAULT false,      -- ✓ Verified
    driver_rating_avg    numeric(3, 2),
    driver_rating_count  integer     NOT NULL DEFAULT 0,
    customer_rating_avg  numeric(3, 2),
    customer_rating_count integer    NOT NULL DEFAULT 0,
    source_version       bigint      NOT NULL,                    -- version of the upstream profile; older events are ignored
    created_at           timestamptz NOT NULL DEFAULT now(),
    updated_at           timestamptz NOT NULL DEFAULT now()
);
COMMENT ON TABLE trips.user_cards IS 'Derived copy of display data owned by the profile module. Written only by the event projector; safe to rebuild.';

CREATE TABLE trips.trips (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    trip_ref             text        NOT NULL UNIQUE,             -- short code for support calls: TR-7KQ2MXPA
    kind                 text        NOT NULL,
    status               text        NOT NULL DEFAULT 'SCHEDULED',
    driver_user_id       uuid        NOT NULL,                    -- ref: profile.driver_profiles
    vehicle_id           uuid        NOT NULL,                    -- ref: fleet.vehicles
    vehicle_type_code    text        NOT NULL REFERENCES ref.vehicle_types (code),
    vehicle_display_name text        NOT NULL,                    -- snapshot: "Toyota HiAce"
    vehicle_plate_no     text        NOT NULL,                    -- snapshot: the plate actually used on this trip
    seat_selection       boolean     NOT NULL,                    -- snapshot of ref.vehicle_types.seat_selection
    origin_place_id      integer     REFERENCES ref.places (id),
    origin_label         text        NOT NULL,
    origin_point         geography(Point, 4326) NOT NULL,
    destination_place_id integer     REFERENCES ref.places (id),
    destination_label    text        NOT NULL,
    destination_point    geography(Point, 4326) NOT NULL,
    route_geom           geography(LineString, 4326),             -- planned route for "passing near me" search
    departure_at         timestamptz NOT NULL,
    est_arrival_at       timestamptz NOT NULL,
    price_per_seat_cents bigint      NOT NULL,
    currency             char(3)     NOT NULL DEFAULT 'LKR',
    seats_total          smallint    NOT NULL,
    seats_available      smallint    NOT NULL,                    -- maintained by trigger from booking_seats
    source_ride_request_id uuid,                                  -- ref: dispatch.ride_requests (ON_DEMAND only)
    notes                text,
    started_at           timestamptz,
    completed_at         timestamptz,
    cancelled_at         timestamptz,
    cancel_reason        text,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT trips_kind_chk CHECK (kind IN ('SCHEDULED', 'ON_DEMAND')),
    CONSTRAINT trips_status_chk CHECK (status IN ('SCHEDULED', 'BOARDING', 'IN_PROGRESS', 'COMPLETED', 'CANCELLED')),
    CONSTRAINT trips_source_chk CHECK ((kind = 'ON_DEMAND') = (source_ride_request_id IS NOT NULL)),
    CONSTRAINT trips_seats_chk CHECK (seats_total > 0 AND seats_available BETWEEN 0 AND seats_total),
    CONSTRAINT trips_price_chk CHECK (price_per_seat_cents >= 0),
    CONSTRAINT trips_currency_chk CHECK (currency ~ '^[A-Z]{3}$'),
    CONSTRAINT trips_window_chk CHECK (est_arrival_at > departure_at),
    CONSTRAINT trips_cancel_chk CHECK ((status = 'CANCELLED') = (cancelled_at IS NOT NULL)),
    -- A driver, and a vehicle, can only be on one live trip at a time.
    CONSTRAINT trips_driver_overlap_excl EXCLUDE USING gist (
        driver_user_id WITH =, tstzrange(departure_at, est_arrival_at, '[)') WITH &&
    ) WHERE (status IN ('SCHEDULED', 'BOARDING', 'IN_PROGRESS')),
    CONSTRAINT trips_vehicle_overlap_excl EXCLUDE USING gist (
        vehicle_id WITH =, tstzrange(departure_at, est_arrival_at, '[)') WITH &&
    ) WHERE (status IN ('SCHEDULED', 'BOARDING', 'IN_PROGRESS'))
);
COMMENT ON TABLE trips.trips IS 'A journey by one driver in one vehicle. SCHEDULED = "Post Availability"; ON_DEMAND = created when a driver accepts a ride request. "Full" is shown when seats_available = 0.';
-- "Find a Ride" is the hottest read in the product. Every search index is
-- partial on status = 'SCHEDULED', so it only holds bookable future trips and
-- stays small however many completed trips pile up.
CREATE INDEX trips_search_idx ON trips.trips (origin_place_id, destination_place_id, departure_at) WHERE status = 'SCHEDULED'; -- Colombo → Kandy on a date
CREATE INDEX trips_departure_idx ON trips.trips (departure_at) WHERE status = 'SCHEDULED';             -- date-only listing, SEO pages, boarding job
CREATE INDEX trips_origin_point_idx ON trips.trips USING gist (origin_point) WHERE status = 'SCHEDULED';           -- "leaving near me"
CREATE INDEX trips_destination_point_idx ON trips.trips USING gist (destination_point) WHERE status = 'SCHEDULED'; -- "going near X"
CREATE INDEX trips_route_geom_idx ON trips.trips USING gist (route_geom) WHERE status = 'SCHEDULED';               -- "passing near me" corridor search
CREATE INDEX trips_driver_idx ON trips.trips (driver_user_id, departure_at DESC, id DESC);           -- driver: "Your Active Postings", trip history (cursor)
CREATE UNIQUE INDEX trips_source_request_key ON trips.trips (source_ride_request_id) WHERE source_ride_request_id IS NOT NULL; -- one trip per accepted request

CREATE TABLE trips.trip_seats (
    trip_id              uuid        NOT NULL REFERENCES trips.trips (id),
    seat_no              smallint    NOT NULL,
    label                text        NOT NULL,
    grid_row             smallint    NOT NULL,
    grid_col             smallint    NOT NULL,
    is_bookable          boolean     NOT NULL DEFAULT true,
    created_at           timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (trip_id, seat_no)
);
COMMENT ON TABLE trips.trip_seats IS 'Seat inventory of one trip, copied from the vehicle layout when the trip is posted, so later layout edits never change a live trip.';

CREATE TABLE trips.bookings (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    booking_ref          text        NOT NULL UNIQUE,             -- BK-4M9X2QTA, printed on receipts and SMS
    trip_id              uuid        NOT NULL REFERENCES trips.trips (id),
    customer_user_id     uuid        NOT NULL,                    -- ref: identity.users
    status               text        NOT NULL DEFAULT 'HELD',     -- HELD → CONFIRMED → DRIVER_EN_ROUTE → DRIVER_ARRIVED → ONBOARD → COMPLETED
    seat_count           smallint    NOT NULL,
    pickup_label         text,
    pickup_point         geography(Point, 4326),
    dropoff_label        text,
    dropoff_point        geography(Point, 4326),
    hold_expires_at      timestamptz,                             -- 10-minute seat hold
    price_per_seat_cents bigint      NOT NULL,                    -- snapshot at booking time
    fare_subtotal_cents  bigint      NOT NULL,
    discount_cents       bigint      NOT NULL DEFAULT 0,          -- offers & loyalty (phase 3)
    fare_total_cents     bigint      NOT NULL,
    currency             char(3)     NOT NULL DEFAULT 'LKR',
    payment_method       text        NOT NULL,
    payment_status       text        NOT NULL DEFAULT 'PENDING',  -- projection of the Payments service state
    payment_intent_id    uuid,                                    -- ref: payments.payment_intents (payments DB)
    idempotency_key      text        NOT NULL,                    -- client-generated; a retried "Book" never books twice
    confirmed_at         timestamptz,
    boarded_at           timestamptz,
    completed_at         timestamptz,
    cancelled_at         timestamptz,
    cancelled_by         text,
    cancel_reason        text,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT bookings_id_trip_key UNIQUE (id, trip_id),         -- target of the composite FK in booking_seats
    CONSTRAINT bookings_idempotency_key UNIQUE (customer_user_id, idempotency_key),
    CONSTRAINT bookings_status_chk CHECK (status IN ('HELD', 'CONFIRMED', 'DRIVER_EN_ROUTE', 'DRIVER_ARRIVED', 'ONBOARD', 'COMPLETED', 'CANCELLED', 'EXPIRED', 'NO_SHOW')),
    CONSTRAINT bookings_payment_method_chk CHECK (payment_method IN ('WALLET', 'CARD', 'CASH', 'BANK_TRANSFER')),
    CONSTRAINT bookings_payment_status_chk CHECK (payment_status IN ('PENDING', 'PAID', 'CASH_DUE', 'CASH_COLLECTED', 'FAILED', 'REFUND_PENDING', 'REFUNDED')),
    CONSTRAINT bookings_cancelled_by_chk CHECK (cancelled_by IN ('CUSTOMER', 'DRIVER', 'STAFF', 'SYSTEM')),
    CONSTRAINT bookings_hold_chk CHECK (status <> 'HELD' OR hold_expires_at IS NOT NULL),
    CONSTRAINT bookings_cancel_chk CHECK ((status = 'CANCELLED') = (cancelled_at IS NOT NULL AND cancelled_by IS NOT NULL)),
    CONSTRAINT bookings_seat_count_chk CHECK (seat_count BETWEEN 1 AND 80),
    CONSTRAINT bookings_fare_chk CHECK (
        price_per_seat_cents >= 0
        AND fare_subtotal_cents = price_per_seat_cents * seat_count
        AND discount_cents BETWEEN 0 AND fare_subtotal_cents
        AND fare_total_cents = fare_subtotal_cents - discount_cents
    ),
    CONSTRAINT bookings_currency_chk CHECK (currency ~ '^[A-Z]{3}$')
);
COMMENT ON TABLE trips.bookings IS 'A customer''s seat(s) on a trip: hold → pay → confirm saga, fare breakdown, and lifecycle timestamps. DRIVER_EN_ROUTE / DRIVER_ARRIVED drive the "On the way → Arrived" tracking steps.';
CREATE INDEX bookings_customer_idx ON trips.bookings (customer_user_id, created_at DESC, id DESC);  -- customer: my bookings (cursor pagination)
CREATE INDEX bookings_trip_idx ON trips.bookings (trip_id, status);                                  -- driver: passenger list; seat map counts
CREATE INDEX bookings_hold_expiry_idx ON trips.bookings (hold_expires_at) WHERE status = 'HELD';     -- job: release expired 10-minute holds

CREATE TABLE trips.booking_seats (
    booking_id           uuid        NOT NULL,
    trip_id              uuid        NOT NULL,
    seat_no              smallint    NOT NULL,
    status               text        NOT NULL DEFAULT 'HELD',
    released_at          timestamptz,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    PRIMARY KEY (booking_id, seat_no),
    CONSTRAINT booking_seats_booking_fkey FOREIGN KEY (booking_id, trip_id) REFERENCES trips.bookings (id, trip_id),
    CONSTRAINT booking_seats_seat_fkey FOREIGN KEY (trip_id, seat_no) REFERENCES trips.trip_seats (trip_id, seat_no),
    CONSTRAINT booking_seats_status_chk CHECK (status IN ('HELD', 'CONFIRMED', 'RELEASED')),
    CONSTRAINT booking_seats_release_chk CHECK ((status = 'RELEASED') = (released_at IS NOT NULL))
);
COMMENT ON TABLE trips.booking_seats IS 'Seats taken by a booking. The partial unique index makes double-booking a seat impossible, even under race conditions.';
CREATE UNIQUE INDEX booking_seats_taken_key ON trips.booking_seats (trip_id, seat_no) WHERE status IN ('HELD', 'CONFIRMED');

CREATE TABLE trips.trip_status_history (
    id                   bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    trip_id              uuid        NOT NULL REFERENCES trips.trips (id),
    from_status          text,
    to_status            text        NOT NULL,
    actor_kind           text        NOT NULL,
    actor_user_id        uuid,                                    -- ref: identity.users
    reason               text,
    trace_id             text,
    occurred_at          timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT trip_status_history_actor_chk CHECK (actor_kind IN ('CUSTOMER', 'DRIVER', 'STAFF', 'SYSTEM'))
);
COMMENT ON TABLE trips.trip_status_history IS 'Append-only trail of trip status changes (written by trigger).';
CREATE INDEX trip_status_history_trip_idx ON trips.trip_status_history (trip_id, occurred_at);

CREATE TABLE trips.booking_status_history (
    id                   bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    booking_id           uuid        NOT NULL REFERENCES trips.bookings (id),
    from_status          text,
    to_status            text        NOT NULL,
    actor_kind           text        NOT NULL,
    actor_user_id        uuid,                                    -- ref: identity.users
    reason               text,
    trace_id             text,
    occurred_at          timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT booking_status_history_actor_chk CHECK (actor_kind IN ('CUSTOMER', 'DRIVER', 'STAFF', 'SYSTEM'))
);
COMMENT ON TABLE trips.booking_status_history IS 'Append-only trail of booking status changes: the first place to look when a customer reports a problem.';
CREATE INDEX booking_status_history_booking_idx ON trips.booking_status_history (booking_id, occurred_at);

CREATE TABLE trips.trip_share_links (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    booking_id           uuid        NOT NULL REFERENCES trips.bookings (id),
    token_hash           bytea       NOT NULL UNIQUE,             -- the link carries the token; only its hash is stored
    audience             text        NOT NULL,
    emergency_contact_id uuid,                                    -- ref: profile.emergency_contacts
    expires_at           timestamptz NOT NULL,                    -- trip end + 2 h at most
    revoked_at           timestamptz,
    last_viewed_at       timestamptz,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,                                    -- the passenger who shared
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT trip_share_links_audience_chk CHECK (audience IN ('EMERGENCY_CONTACT', 'PUBLIC_LINK')),
    CONSTRAINT trip_share_links_contact_chk CHECK ((audience = 'EMERGENCY_CONTACT') = (emergency_contact_id IS NOT NULL))
);
COMMENT ON TABLE trips.trip_share_links IS 'Live-trip sharing links ("Live location shared with your emergency contact").';
CREATE INDEX trip_share_links_booking_idx ON trips.trip_share_links (booking_id);

CREATE TABLE trips.sos_alerts (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    booking_id           uuid        NOT NULL REFERENCES trips.bookings (id),
    raised_by_user_id    uuid        NOT NULL,                    -- ref: identity.users
    location             geography(Point, 4326),
    status               text        NOT NULL DEFAULT 'OPEN',
    acknowledged_at      timestamptz,
    acknowledged_by_user_id uuid,                                 -- ref: identity.users (support)
    resolved_at          timestamptz,
    resolution_notes     text,
    created_at           timestamptz NOT NULL DEFAULT now(),      -- raised at
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT sos_alerts_status_chk CHECK (status IN ('OPEN', 'ACKNOWLEDGED', 'RESOLVED', 'FALSE_ALARM'))
);
COMMENT ON TABLE trips.sos_alerts IS 'SOS button presses during a trip, worked by support until resolved.';
CREATE INDEX sos_alerts_open_idx ON trips.sos_alerts (created_at) WHERE status IN ('OPEN', 'ACKNOWLEDGED');

-- Triggers ------------------------------------------------------------------

CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON trips.trips FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON trips.bookings FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON trips.booking_seats FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON trips.trip_share_links FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON trips.sos_alerts FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON trips.trips FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON trips.bookings FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON trips.booking_seats FOR EACH ROW EXECUTE FUNCTION platform.capture_change('booking_id,seat_no');
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON trips.trip_share_links FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');
CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON trips.sos_alerts FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');
CREATE TRIGGER log_status AFTER INSERT OR UPDATE OF status ON trips.trips
    FOR EACH ROW EXECUTE FUNCTION platform.log_status_change('trips.trip_status_history', 'trip_id');
CREATE TRIGGER log_status AFTER INSERT OR UPDATE OF status ON trips.bookings
    FOR EACH ROW EXECUTE FUNCTION platform.log_status_change('trips.booking_status_history', 'booking_id');
CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON trips.trip_status_history FOR EACH ROW EXECUTE FUNCTION platform.forbid_change();
CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON trips.booking_status_history FOR EACH ROW EXECUTE FUNCTION platform.forbid_change();

-- trips.seats_available follows booking_seats, inside the same transaction.
-- Together with booking_seats_taken_key and trips_seats_chk this makes
-- overselling impossible.
CREATE FUNCTION trips.sync_seats_available() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    delta smallint := 0;
BEGIN
    IF TG_OP = 'INSERT' AND NEW.status IN ('HELD', 'CONFIRMED') THEN
        delta := -1;
    ELSIF TG_OP = 'UPDATE' THEN
        IF OLD.status IN ('HELD', 'CONFIRMED') AND NEW.status = 'RELEASED' THEN
            delta := 1;
        ELSIF OLD.status = 'RELEASED' AND NEW.status IN ('HELD', 'CONFIRMED') THEN
            delta := -1;
        END IF;
    END IF;
    IF delta <> 0 THEN
        UPDATE trips.trips SET seats_available = seats_available + delta WHERE id = NEW.trip_id;
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER sync_seats_available AFTER INSERT OR UPDATE OF status ON trips.booking_seats
    FOR EACH ROW EXECUTE FUNCTION trips.sync_seats_available();
