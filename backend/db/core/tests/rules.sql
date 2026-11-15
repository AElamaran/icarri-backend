-- Core database rule tests. Run by db_test.go on a freshly migrated database.
-- Each block raises NOTICE 'PASS …' or fails with an exception.
-- Most of the work runs as msr_core_app, the role the Core API uses, so the
-- tests also prove the privilege boundaries.
SET client_min_messages = notice;
SET ROLE msr_core_app;

-- ---------- fixtures ----------
BEGIN;
SELECT set_config('app.actor_user_id', '00000000-0000-0000-0000-0000000000a1', true),
       set_config('app.actor_kind', 'DRIVER', true),
       set_config('app.trace_id', 'trace-setup', true),
       set_config('app.request_id', 'req-setup', true);
INSERT INTO identity.users (id, phone_enc, phone_bidx, phone_hint) VALUES
 ('00000000-0000-0000-0000-0000000000a1', '\x01', '\xa1', '+94 77 ••• 0001'),
 ('00000000-0000-0000-0000-0000000000b1', '\x02', '\xb1', '+94 77 ••• 0002'),
 ('00000000-0000-0000-0000-0000000000c1', '\x03', '\xc1', '+94 77 ••• 0003');
INSERT INTO profile.user_profiles (user_id, full_name, preferred_name) VALUES
 ('00000000-0000-0000-0000-0000000000a1', 'Nimal Perera', 'Nimal'),
 ('00000000-0000-0000-0000-0000000000b1', 'Ishan Fernando', 'Ishan'),
 ('00000000-0000-0000-0000-0000000000c1', 'Kasun Rathnayake', 'Kasun');
INSERT INTO profile.driver_profiles (user_id, status, approved_at) VALUES ('00000000-0000-0000-0000-0000000000a1', 'APPROVED', now());
INSERT INTO profile.driver_documents (driver_user_id, document_type_code, document_number_enc, document_number_bidx, document_number_hint, status, reviewed_at) VALUES
 ('00000000-0000-0000-0000-0000000000a1', 'NIC', '\x11', '\x11', '••••789V', 'APPROVED', now()),
 ('00000000-0000-0000-0000-0000000000a1', 'DRIVING_LICENCE', '\x12', '\x12', '••••4477', 'APPROVED', now());
INSERT INTO trips.user_cards (user_id, display_name, is_verified_driver, driver_rating_avg, driver_rating_count, source_version)
 VALUES ('00000000-0000-0000-0000-0000000000a1', 'Nimal Perera', true, 4.8, 120, 1);
INSERT INTO fleet.vehicles (id, owner_user_id, vehicle_type_code, make, model, plate_no, plate_no_normalized, passenger_capacity, status, approved_at)
 VALUES ('10000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-0000000000a1', 'VAN', 'Toyota', 'HiAce', 'WP CAB-1234', 'WPCAB1234', 3, 'APPROVED', now());
INSERT INTO trips.trips (id, trip_ref, kind, driver_user_id, vehicle_id, vehicle_type_code, vehicle_display_name, vehicle_plate_no, seat_selection,
                         origin_label, origin_point, destination_label, destination_point, departure_at, est_arrival_at, price_per_seat_cents, seats_total, seats_available) VALUES
 ('20000000-0000-0000-0000-000000000001', 'TR-AAAA0001', 'SCHEDULED', '00000000-0000-0000-0000-0000000000a1', '10000000-0000-0000-0000-000000000001', 'VAN', 'Toyota HiAce', 'WP CAB-1234', true,
  'Colombo', 'SRID=4326;POINT(79.8612 6.9271)', 'Kandy', 'SRID=4326;POINT(80.6337 7.2906)',
  now() + interval '1 day', now() + interval '1 day 3 hours', 85000, 3, 3),
 ('20000000-0000-0000-0000-000000000002', 'TR-AAAA0002', 'SCHEDULED', '00000000-0000-0000-0000-0000000000a1', '10000000-0000-0000-0000-000000000001', 'VAN', 'Toyota HiAce', 'WP CAB-1234', true,
  'Kandy', 'SRID=4326;POINT(80.6337 7.2906)', 'Colombo', 'SRID=4326;POINT(79.8612 6.9271)',
  now() + interval '2 days', now() + interval '2 days 3 hours', 85000, 3, 3);
INSERT INTO trips.trip_seats (trip_id, seat_no, label, grid_row, grid_col)
SELECT t, s, s::text, 1, s
  FROM unnest(ARRAY['20000000-0000-0000-0000-000000000001', '20000000-0000-0000-0000-000000000002']::uuid[]) AS t,
       generate_series(1, 3) AS s;
COMMIT;

-- T01 hold a seat: counter, audit stamps, status history
DO $$ DECLARE n int; r record; BEGIN
  PERFORM set_config('app.actor_user_id', '00000000-0000-0000-0000-0000000000b1', true);
  PERFORM set_config('app.actor_kind', 'CUSTOMER', true);
  PERFORM set_config('app.trace_id', 'trace-book-1', true);
  INSERT INTO trips.bookings (id, booking_ref, trip_id, customer_user_id, seat_count, hold_expires_at, price_per_seat_cents, fare_subtotal_cents, fare_total_cents, payment_method, idempotency_key)
  VALUES ('30000000-0000-0000-0000-000000000001', 'BK-00000001', '20000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-0000000000b1', 1, now() + interval '10 minutes', 85000, 85000, 85000, 'WALLET', 'idem-1');
  INSERT INTO trips.booking_seats (booking_id, trip_id, seat_no) VALUES ('30000000-0000-0000-0000-000000000001', '20000000-0000-0000-0000-000000000001', 2);
  SELECT seats_available INTO n FROM trips.trips WHERE id = '20000000-0000-0000-0000-000000000001';
  IF n <> 2 THEN RAISE EXCEPTION 'T01 FAIL seats_available=%', n; END IF;
  SELECT created_by, updated_by, version INTO r FROM trips.bookings WHERE id = '30000000-0000-0000-0000-000000000001';
  IF r.created_by <> '00000000-0000-0000-0000-0000000000b1' OR r.version <> 1 THEN RAISE EXCEPTION 'T01 FAIL stamps %', r; END IF;
  SELECT count(*) INTO n FROM trips.booking_status_history
   WHERE booking_id = '30000000-0000-0000-0000-000000000001' AND to_status = 'HELD' AND actor_kind = 'CUSTOMER' AND trace_id = 'trace-book-1';
  IF n <> 1 THEN RAISE EXCEPTION 'T01 FAIL history rows=%', n; END IF;
  RAISE NOTICE 'PASS T01 seat hold: seats_available 3→2, created_by/version stamped, status history written with actor + trace';
END $$;

-- T02 the same seat cannot be held twice
DO $$ BEGIN
  PERFORM set_config('app.actor_user_id', '00000000-0000-0000-0000-0000000000c1', true);
  PERFORM set_config('app.actor_kind', 'CUSTOMER', true);
  INSERT INTO trips.bookings (id, booking_ref, trip_id, customer_user_id, seat_count, hold_expires_at, price_per_seat_cents, fare_subtotal_cents, fare_total_cents, payment_method, idempotency_key)
  VALUES ('30000000-0000-0000-0000-000000000002', 'BK-00000002', '20000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-0000000000c1', 1, now() + interval '10 minutes', 85000, 85000, 85000, 'CASH', 'idem-2');
  BEGIN
    INSERT INTO trips.booking_seats (booking_id, trip_id, seat_no) VALUES ('30000000-0000-0000-0000-000000000002', '20000000-0000-0000-0000-000000000001', 2);
    RAISE EXCEPTION 'T02 FAIL double booking allowed';
  EXCEPTION WHEN unique_violation THEN RAISE NOTICE 'PASS T02 double booking of seat 2 blocked (booking_seats_taken_key)';
  END;
END $$;

-- T03 a booking cannot take a seat on a different trip
DO $$ BEGIN
  INSERT INTO trips.booking_seats (booking_id, trip_id, seat_no) VALUES ('30000000-0000-0000-0000-000000000002', '20000000-0000-0000-0000-000000000002', 1);
  RAISE EXCEPTION 'T03 FAIL cross-trip seat allowed';
EXCEPTION WHEN foreign_key_violation THEN RAISE NOTICE 'PASS T03 cross-trip seat blocked (composite FK booking_id + trip_id)';
END $$;

-- T04 fare arithmetic is enforced by the database
DO $$ BEGIN
  INSERT INTO trips.bookings (id, booking_ref, trip_id, customer_user_id, seat_count, hold_expires_at, price_per_seat_cents, fare_subtotal_cents, fare_total_cents, payment_method, idempotency_key)
  VALUES ('30000000-0000-0000-0000-000000000003', 'BK-00000003', '20000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-0000000000c1', 2, now() + interval '10 minutes', 85000, 85000, 85000, 'CASH', 'idem-3');
  RAISE EXCEPTION 'T04 FAIL wrong fare accepted';
EXCEPTION WHEN check_violation THEN RAISE NOTICE 'PASS T04 wrong fare (2 seats charged as 1) rejected (bookings_fare_chk)';
END $$;

-- T05 status change: version, updated_by, frozen created_*, history reason, change-log diff
DO $$ DECLARE r record; n int; BEGIN
  PERFORM set_config('app.actor_user_id', '00000000-0000-0000-0000-0000000000b1', true);
  PERFORM set_config('app.actor_kind', 'CUSTOMER', true);
  PERFORM set_config('app.trace_id', 'trace-confirm-1', true);
  PERFORM set_config('app.change_reason', 'wallet payment succeeded', true);
  UPDATE trips.bookings
     SET status = 'CONFIRMED', confirmed_at = now(), payment_status = 'PAID',
         created_by = '00000000-0000-0000-0000-0000000000c1'          -- forgery attempt: must be ignored
   WHERE id = '30000000-0000-0000-0000-000000000001';
  SELECT version, created_by, updated_by INTO r FROM trips.bookings WHERE id = '30000000-0000-0000-0000-000000000001';
  IF r.version <> 2 OR r.created_by <> '00000000-0000-0000-0000-0000000000b1' OR r.updated_by <> '00000000-0000-0000-0000-0000000000b1' THEN RAISE EXCEPTION 'T05 FAIL %', r; END IF;
  SELECT count(*) INTO n FROM trips.booking_status_history
   WHERE booking_id = '30000000-0000-0000-0000-000000000001' AND from_status = 'HELD' AND to_status = 'CONFIRMED' AND reason = 'wallet payment succeeded';
  IF n <> 1 THEN RAISE EXCEPTION 'T05 FAIL history'; END IF;
  SELECT count(*) INTO n FROM platform.change_log
   WHERE table_name = 'trips.bookings' AND operation = 'UPDATE' AND trace_id = 'trace-confirm-1'
     AND changed_columns @> ARRAY['status', 'payment_status'] AND NOT changed_columns @> ARRAY['updated_at']
     AND NOT changed_columns @> ARRAY['created_by']
     AND old_values->>'status' = 'HELD' AND new_values->>'status' = 'CONFIRMED';
  IF n <> 1 THEN RAISE EXCEPTION 'T05 FAIL change_log'; END IF;
  RAISE NOTICE 'PASS T05 confirm: version 1→2, forged created_by ignored, history has reason, change_log holds only real diffs + trace';
END $$;

-- T06 cancel + release frees the seat; another customer can then take it
DO $$ DECLARE n int; BEGIN
  PERFORM set_config('app.actor_user_id', '00000000-0000-0000-0000-0000000000b1', true);
  PERFORM set_config('app.actor_kind', 'CUSTOMER', true);
  UPDATE trips.booking_seats SET status = 'RELEASED', released_at = now() WHERE booking_id = '30000000-0000-0000-0000-000000000001';
  UPDATE trips.bookings SET status = 'CANCELLED', cancelled_at = now(), cancelled_by = 'CUSTOMER', payment_status = 'REFUND_PENDING'
   WHERE id = '30000000-0000-0000-0000-000000000001';
  SELECT seats_available INTO n FROM trips.trips WHERE id = '20000000-0000-0000-0000-000000000001';
  IF n <> 3 THEN RAISE EXCEPTION 'T06 FAIL after release seats_available=%', n; END IF;
  INSERT INTO trips.booking_seats (booking_id, trip_id, seat_no) VALUES ('30000000-0000-0000-0000-000000000002', '20000000-0000-0000-0000-000000000001', 2);
  SELECT seats_available INTO n FROM trips.trips WHERE id = '20000000-0000-0000-0000-000000000001';
  IF n <> 2 THEN RAISE EXCEPTION 'T06 FAIL after re-hold seats_available=%', n; END IF;
  RAISE NOTICE 'PASS T06 release: seat returned (2→3), then re-held by another customer (3→2)';
END $$;

-- T07 the app role cannot forge or erase audit data, TRUNCATE, delete reference data, or run DDL
DO $$ BEGIN
  BEGIN INSERT INTO trips.booking_status_history (booking_id, to_status, actor_kind) VALUES ('30000000-0000-0000-0000-000000000001', 'COMPLETED', 'SYSTEM');
        RAISE EXCEPTION 'T07 FAIL history insert'; EXCEPTION WHEN insufficient_privilege THEN NULL; END;
  BEGIN UPDATE trips.booking_status_history SET reason = 'x'; RAISE EXCEPTION 'T07 FAIL history update'; EXCEPTION WHEN insufficient_privilege THEN NULL; END;
  BEGIN INSERT INTO platform.change_log (table_name, row_pk, operation, actor_kind) VALUES ('x', 'x', 'INSERT', 'SYSTEM');
        RAISE EXCEPTION 'T07 FAIL change_log insert'; EXCEPTION WHEN insufficient_privilege THEN NULL; END;
  BEGIN DELETE FROM platform.audit_log; RAISE EXCEPTION 'T07 FAIL audit delete'; EXCEPTION WHEN insufficient_privilege THEN NULL; END;
  BEGIN TRUNCATE trips.bookings CASCADE; RAISE EXCEPTION 'T07 FAIL truncate'; EXCEPTION WHEN insufficient_privilege THEN NULL; END;
  BEGIN DELETE FROM ref.vehicle_types WHERE code = 'BIKE'; RAISE EXCEPTION 'T07 FAIL ref delete'; EXCEPTION WHEN insufficient_privilege THEN NULL; END;
  BEGIN CREATE TABLE trips.hack (id int); RAISE EXCEPTION 'T07 FAIL DDL'; EXCEPTION WHEN insufficient_privilege THEN NULL; END;
  BEGIN PERFORM platform.ensure_monthly_partitions('platform.change_log', 1); RAISE EXCEPTION 'T07 FAIL partition maintenance'; EXCEPTION WHEN insufficient_privilege THEN NULL; END;
  RAISE NOTICE 'PASS T07 app role: no history/change_log forging, no audit delete, no TRUNCATE, no ref delete, no DDL, no partition maintenance';
END $$;

-- T08 secrets never reach the change log
DO $$ DECLARE j jsonb; BEGIN
  SELECT new_values INTO j FROM platform.change_log
   WHERE table_name = 'identity.users' AND row_pk = '00000000-0000-0000-0000-0000000000a1' AND operation = 'INSERT';
  IF j->>'phone_enc' <> '[redacted]' OR j->>'phone_bidx' <> '[redacted]' OR j->>'phone_hint' <> '+94 77 ••• 0001' OR j->>'created_by' IS NULL THEN
    RAISE EXCEPTION 'T08 FAIL %', j;
  END IF;
  RAISE NOTICE 'PASS T08 change_log: phone_enc / phone_bidx redacted, masked hint and actor kept';
END $$;

-- T09 one active ride request per customer
DO $$ BEGIN
  INSERT INTO dispatch.ride_requests (id, request_ref, customer_user_id, vehicle_type_code, pickup_label, pickup_point, dropoff_label, dropoff_point, expires_at, idempotency_key)
  VALUES ('40000000-0000-0000-0000-000000000001', 'RQ-00000001', '00000000-0000-0000-0000-0000000000b1', 'CAR',
          'Colombo 03', 'SRID=4326;POINT(79.8497 6.9106)', 'Negombo', 'SRID=4326;POINT(79.8358 7.2083)', now() + interval '5 minutes', 'rq-1');
  BEGIN
    INSERT INTO dispatch.ride_requests (id, request_ref, customer_user_id, vehicle_type_code, pickup_label, pickup_point, dropoff_label, dropoff_point, expires_at, idempotency_key)
    VALUES ('40000000-0000-0000-0000-000000000002', 'RQ-00000002', '00000000-0000-0000-0000-0000000000b1', 'CAR',
            'Colombo 03', 'SRID=4326;POINT(79.8497 6.9106)', 'Negombo', 'SRID=4326;POINT(79.8358 7.2083)', now() + interval '5 minutes', 'rq-2');
    RAISE EXCEPTION 'T09 FAIL second active request allowed';
  EXCEPTION WHEN unique_violation THEN RAISE NOTICE 'PASS T09 second SEARCHING request for the same customer blocked';
  END;
END $$;

-- T10 two drivers cannot both win the same request; one open shift per driver
DO $$ BEGIN
  INSERT INTO dispatch.driver_shifts (id, driver_user_id, vehicle_id) VALUES
   ('50000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-0000000000a1', '10000000-0000-0000-0000-000000000001'),
   ('50000000-0000-0000-0000-000000000002', '00000000-0000-0000-0000-0000000000d1', '10000000-0000-0000-0000-000000000009');
  INSERT INTO dispatch.ride_request_offers (ride_request_id, driver_user_id, shift_id, status, expires_at, responded_at) VALUES
   ('40000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-0000000000a1', '50000000-0000-0000-0000-000000000001', 'ACCEPTED', now() + interval '30 seconds', now());
  BEGIN
    INSERT INTO dispatch.ride_request_offers (ride_request_id, driver_user_id, shift_id, status, expires_at, responded_at) VALUES
     ('40000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-0000000000d1', '50000000-0000-0000-0000-000000000002', 'ACCEPTED', now() + interval '30 seconds', now());
    RAISE EXCEPTION 'T10 FAIL two winners';
  EXCEPTION WHEN unique_violation THEN RAISE NOTICE 'PASS T10a race: a second driver accepting the same request is blocked (one_winner_key)';
  END;
  BEGIN
    INSERT INTO dispatch.driver_shifts (driver_user_id, vehicle_id) VALUES ('00000000-0000-0000-0000-0000000000a1', '10000000-0000-0000-0000-000000000001');
    RAISE EXCEPTION 'T10 FAIL two open shifts';
  EXCEPTION WHEN unique_violation THEN RAISE NOTICE 'PASS T10b a second open shift for the same driver is blocked';
  END;
END $$;

-- T11 only participants can post; resends are deduplicated
DO $$ BEGIN
  INSERT INTO chat.conversations (id, context_type, context_id) VALUES ('60000000-0000-0000-0000-000000000001', 'BOOKING', '30000000-0000-0000-0000-000000000002');
  INSERT INTO chat.conversation_participants (conversation_id, user_id, participant_role) VALUES
   ('60000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-0000000000c1', 'CUSTOMER'),
   ('60000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-0000000000a1', 'DRIVER');
  INSERT INTO chat.messages (conversation_id, sender_user_id, body, client_message_id) VALUES
   ('60000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-0000000000c1', 'I''ll be at the main gate.', '70000000-0000-0000-0000-000000000001');
  BEGIN
    INSERT INTO chat.messages (conversation_id, sender_user_id, body, client_message_id) VALUES
     ('60000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-0000000000b1', 'not my chat', '70000000-0000-0000-0000-000000000002');
    RAISE EXCEPTION 'T11 FAIL outsider posted';
  EXCEPTION WHEN foreign_key_violation THEN NULL;
  END;
  BEGIN
    INSERT INTO chat.messages (conversation_id, sender_user_id, body, client_message_id) VALUES
     ('60000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-0000000000c1', 'I''ll be at the main gate.', '70000000-0000-0000-0000-000000000001');
    RAISE EXCEPTION 'T11 FAIL duplicate resend stored';
  EXCEPTION WHEN unique_violation THEN NULL;
  END;
  RAISE NOTICE 'PASS T11 chat: non-participant blocked, network resend deduplicated';
END $$;

-- T12 tracking steps "On the way → Arrived" are real booking statuses with history
DO $$ DECLARE steps text; BEGIN
  PERFORM set_config('app.actor_user_id', '00000000-0000-0000-0000-0000000000a1', true);
  PERFORM set_config('app.actor_kind', 'DRIVER', true);
  UPDATE trips.bookings SET status = 'CONFIRMED', confirmed_at = now(), payment_status = 'CASH_DUE' WHERE id = '30000000-0000-0000-0000-000000000002';
  UPDATE trips.bookings SET status = 'DRIVER_EN_ROUTE' WHERE id = '30000000-0000-0000-0000-000000000002';
  UPDATE trips.bookings SET status = 'DRIVER_ARRIVED'  WHERE id = '30000000-0000-0000-0000-000000000002';
  UPDATE trips.bookings SET status = 'ONBOARD', boarded_at = now() WHERE id = '30000000-0000-0000-0000-000000000002';
  SELECT string_agg(to_status, ' → ' ORDER BY id) INTO steps FROM trips.booking_status_history WHERE booking_id = '30000000-0000-0000-0000-000000000002';
  IF steps <> 'HELD → CONFIRMED → DRIVER_EN_ROUTE → DRIVER_ARRIVED → ONBOARD' THEN RAISE EXCEPTION 'T12 FAIL timeline %', steps; END IF;
  RAISE NOTICE 'PASS T12 tracking timeline: %', steps;
END $$;

-- T13 a driver cannot have two overlapping live trips (needs btree_gist)
DO $$ BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'trips_driver_overlap_excl') THEN
    RAISE NOTICE 'SKIP T13 overlap rule: btree_gist not installed on this server';
    RETURN;
  END IF;
  BEGIN
    INSERT INTO trips.trips (trip_ref, kind, driver_user_id, vehicle_id, vehicle_type_code, vehicle_display_name, vehicle_plate_no, seat_selection,
                             origin_label, origin_point, destination_label, destination_point, departure_at, est_arrival_at, price_per_seat_cents, seats_total, seats_available)
    VALUES ('TR-AAAA0003', 'SCHEDULED', '00000000-0000-0000-0000-0000000000a1', '10000000-0000-0000-0000-000000000002', 'CAR', 'Toyota Prius', 'WP CAX-4410', false,
            'Colombo', 'SRID=4326;POINT(79.8612 6.9271)', 'Galle', 'SRID=4326;POINT(80.2210 6.0535)',
            now() + interval '1 day 1 hour', now() + interval '1 day 2 hours', 65000, 4, 4);
    RAISE EXCEPTION 'T13 FAIL overlapping trip accepted';
  EXCEPTION WHEN exclusion_violation THEN RAISE NOTICE 'PASS T13 a driver cannot post a trip that overlaps one already scheduled';
  END;
END $$;

-- T14 "leaving near me" search uses PostGIS on the partial GiST index
DO $$ DECLARE n int; BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'postgis') THEN
    RAISE NOTICE 'SKIP T14 PostGIS search: PostGIS not installed on this server';
    RETURN;
  END IF;
  EXECUTE $q$SELECT count(*) FROM trips.trips
             WHERE status = 'SCHEDULED'
               AND ST_DWithin(origin_point, 'SRID=4326;POINT(79.8550 6.9200)'::geography, 5000)$q$ INTO n;
  IF n <> 1 THEN RAISE EXCEPTION 'T14 FAIL near-me found % trips', n; END IF;
  RAISE NOTICE 'PASS T14 "leaving near me": 1 trip departs within 5 km (Colombo), the Kandy trip is excluded';
END $$;

-- T15 append-only holds even for the table owner (trigger, not just grants)
RESET ROLE;
DO $$ BEGIN
  UPDATE trips.booking_status_history SET reason = 'tampered';
  RAISE EXCEPTION 'T15 FAIL owner could edit history';
EXCEPTION WHEN insufficient_privilege THEN RAISE NOTICE 'PASS T15 history edit blocked by trigger even for the table owner';
END $$;

-- T16 role safety limits are in place
DO $$ DECLARE cfg text[]; BEGIN
  SELECT rolconfig INTO cfg FROM pg_roles WHERE rolname = 'msr_core_app';
  IF NOT cfg @> ARRAY['statement_timeout=5s', 'idle_in_transaction_session_timeout=10s', 'lock_timeout=2s'] THEN RAISE EXCEPTION 'T16 FAIL %', cfg; END IF;
  RAISE NOTICE 'PASS T16 msr_core_app limits: %', cfg;
END $$;
