-- core database · DEV SEED — local, dev and staging only. Never run in production.
--
-- Mirrors the prototype so every screen has realistic data:
--   * Ishan Fernando (customer) has seat 6 on Nimal Perera's van, Colombo → Kandy,
--     paid from his wallet; Recent Activity shows it with "Track ›".
--   * Five ride listings (van, car, bus, three-wheeler, bike) like "Find a Ride".
--   * Nimal is online with two incoming ride requests (Ishara D., Kasun R.)
--     and two active postings (Kandy 9/15 booked, Matara Full).
--   * Chat, notifications, saved addresses and emergency contact for Ishan.
-- The payments seed (payments/seeds/dev.sql) uses the same ids.
--
-- Encrypted columns (*_enc) hold 'dev:<plaintext>' placeholders and blind indexes
-- (*_bidx) plain SHA-256. `go run ./cmd/devdb reset` loads this file and then
-- re-keys every placeholder with the real encryption and index keys from .env,
-- so seeded users can sign in. Loaded with psql alone, nobody can sign in.
--
-- Apply after migrations:  psql "$CORE_DATABASE_URL" -v ON_ERROR_STOP=1 -f core/seeds/dev.sql

BEGIN;
SELECT set_config('app.actor_kind', 'SYSTEM', true),
       set_config('app.change_reason', 'dev seed', true);

-- ---------------------------------------------------------------- people
CREATE TEMP TABLE dev_people (
    id uuid PRIMARY KEY, full_name text, preferred_name text, phone text,
    is_driver boolean, is_staff boolean, driver_rating numeric(3, 2), driver_trips integer
) ON COMMIT DROP;
INSERT INTO dev_people VALUES
 ('11111111-0000-4000-8000-000000000001', 'Ishan Fernando',        'Ishan',     '+94771234567', false, false, NULL, 0),
 ('11111111-0000-4000-8000-000000000002', 'Nimal Perera',          'Nimal',     '+94771230002', true,  false, 4.80, 120),
 ('11111111-0000-4000-8000-000000000003', 'Sanduni Kumari',        'Sanduni',   '+94771230003', true,  false, 4.90, 85),
 ('11111111-0000-4000-8000-000000000004', 'Ruwan Jayasinghe',      'Ruwan',     '+94771230004', true,  false, 4.60, 310),
 ('11111111-0000-4000-8000-000000000005', 'Kasun Fonseka',         'Kasun',     '+94771230005', true,  false, 4.70, 64),
 ('11111111-0000-4000-8000-000000000006', 'Chamara Pathirana',     'Chamara',   '+94771230006', true,  false, 4.50, 41),
 ('11111111-0000-4000-8000-000000000007', 'Ishara Dissanayake',    'Ishara D.', '+94771230007', false, false, NULL, 0),
 ('11111111-0000-4000-8000-000000000008', 'Kasun Ratnayake',       'Kasun R.',  '+94771230008', false, false, NULL, 0),
 ('11111111-0000-4000-8000-000000000009', 'Achini Wickramasinghe', 'Achini W.', '+94771230009', false, false, NULL, 0),
 ('11111111-0000-4000-8000-000000000099', 'Dev Admin',             'Admin',     '+94771230099', false, true,  NULL, 0);
INSERT INTO dev_people
SELECT ('11111111-0000-4000-8000-0000000001' || lpad(i::text, 2, '0'))::uuid,
       'Passenger ' || lpad(i::text, 2, '0'), 'Passenger ' || i, '+9477900' || lpad(i::text, 4, '0'), false, false, NULL, 0
  FROM generate_series(1, 12) AS i;

INSERT INTO identity.users (id, phone_enc, phone_bidx, phone_hint, phone_verified_at, preferred_locale)
SELECT id, convert_to('dev:' || phone, 'UTF8'), sha256(convert_to(phone, 'UTF8')),
       format('%s %s ••• %s', substr(phone, 1, 3), substr(phone, 4, 2), right(phone, 4)), now(), 'en'
  FROM dev_people;
UPDATE identity.users
   SET email_enc = convert_to('dev:ishan.f@mail.com', 'UTF8'), email_bidx = sha256(convert_to('ishan.f@mail.com', 'UTF8')), email_hint = 'ish•••@mail.com', email_verified_at = now()
 WHERE id = '11111111-0000-4000-8000-000000000001';

INSERT INTO identity.user_roles (user_id, role_code)
SELECT id, 'CUSTOMER' FROM dev_people WHERE NOT is_staff
UNION ALL SELECT id, 'DRIVER' FROM dev_people WHERE is_driver
UNION ALL SELECT id, 'ADMIN' FROM dev_people WHERE is_staff;

INSERT INTO identity.legal_document_versions (id, doc_type, version, effective_at, content_url, content_sha256) VALUES
 ('12000000-0000-4000-8000-000000000001', 'TERMS',   '2026-11', '2026-11-01 00:00:00+00', '/legal/terms/2026-11',   sha256(convert_to('terms 2026-11', 'UTF8'))),
 ('12000000-0000-4000-8000-000000000002', 'PRIVACY', '2026-11', '2026-11-01 00:00:00+00', '/legal/privacy/2026-11', sha256(convert_to('privacy 2026-11', 'UTF8')));
INSERT INTO identity.consent_records (user_id, consent_type, document_version_id, granted, source_app)
SELECT p.id, d.doc_type, d.id, true, 'MOBILE_APP'
  FROM dev_people p CROSS JOIN identity.legal_document_versions d
 WHERE NOT p.is_staff;

INSERT INTO identity.devices (id, user_id, app, platform, fingerprint_hash, model, os_version, app_version) VALUES
 ('13000000-0000-4000-8000-000000000001', '11111111-0000-4000-8000-000000000001', 'MOBILE_APP', 'ANDROID', sha256(convert_to('ishan-pixel', 'UTF8')), 'Pixel 8', 'Android 15', '1.0.0'),
 ('13000000-0000-4000-8000-000000000002', '11111111-0000-4000-8000-000000000002', 'MOBILE_APP', 'ANDROID', sha256(convert_to('nimal-galaxy', 'UTF8')), 'Galaxy A55', 'Android 15', '1.0.0');

INSERT INTO profile.user_profiles (user_id, full_name, preferred_name)
SELECT id, full_name, preferred_name FROM dev_people;
INSERT INTO profile.customer_profiles (user_id, rating_avg, rating_count, completed_booking_count)
SELECT id, 4.90, 12, 14 FROM dev_people WHERE NOT is_staff;
INSERT INTO profile.driver_profiles (user_id, status, operator_kind, business_name, approved_at, approved_by_user_id, rating_avg, rating_count, completed_trip_count)
SELECT id, 'APPROVED',
       CASE WHEN full_name = 'Ruwan Jayasinghe' THEN 'BUSINESS' ELSE 'INDIVIDUAL' END,
       CASE WHEN full_name = 'Ruwan Jayasinghe' THEN 'Lanka Travels' END,
       now(), '11111111-0000-4000-8000-000000000099', driver_rating, driver_trips, driver_trips
  FROM dev_people WHERE is_driver;
INSERT INTO profile.driver_documents (driver_user_id, document_type_code, document_number_enc, document_number_bidx, document_number_hint,
                                      issued_on, expires_on, status, reviewed_at, reviewed_by_user_id)
SELECT p.id, d.code, convert_to('dev:' || CASE d.code WHEN 'NIC' THEN '1990' || right(p.id::text, 5) || '789V' ELSE 'B' || right(p.id::text, 5) || '4477' END, 'UTF8'),
       sha256(convert_to(d.code || ':' || p.id::text, 'UTF8')),
       CASE d.code WHEN 'NIC' THEN '••••••789V' ELSE '••••4477' END,
       current_date - 700, CASE WHEN d.code = 'DRIVING_LICENCE' THEN current_date + 1100 END,
       'APPROVED', now(), '11111111-0000-4000-8000-000000000099'
  FROM dev_people p CROSS JOIN ref.document_types d
 WHERE p.is_driver AND d.applies_to = 'DRIVER';

INSERT INTO trips.user_cards (user_id, display_name, is_verified_driver, driver_rating_avg, driver_rating_count, customer_rating_avg, customer_rating_count, source_version)
-- Drivers show their full or business name; customers only a short name ("Ishara D.").
SELECT p.id, coalesce(dp.business_name, CASE WHEN p.is_driver THEN p.full_name ELSE p.preferred_name END),
       p.is_driver, dp.rating_avg, coalesce(dp.rating_count, 0), cp.rating_avg, coalesce(cp.rating_count, 0), 1
  FROM dev_people p
  LEFT JOIN profile.driver_profiles dp ON dp.user_id = p.id
  LEFT JOIN profile.customer_profiles cp ON cp.user_id = p.id
 WHERE NOT p.is_staff;

-- ---------------------------------------------------------------- places (dev subset; production loads the full gazetteer)
INSERT INTO ref.places (kind, name_en, name_si, name_ta, slug, centroid, popularity_rank) VALUES
 ('CITY', 'Colombo', 'කොළඹ', 'கொழும்பு', 'colombo', 'SRID=4326;POINT(79.8612 6.9271)', 100),
 ('CITY', 'Kandy', 'මහනුවර', 'கண்டி', 'kandy', 'SRID=4326;POINT(80.6337 7.2906)', 90),
 ('CITY', 'Galle', 'ගාල්ල', 'காலி', 'galle', 'SRID=4326;POINT(80.2210 6.0535)', 80),
 ('CITY', 'Negombo', 'මීගමුව', 'நீர்கொழும்பு', 'negombo', 'SRID=4326;POINT(79.8358 7.2083)', 75),
 ('CITY', 'Jaffna', 'යාපනය', 'யாழ்ப்பாணம்', 'jaffna', 'SRID=4326;POINT(80.0255 9.6615)', 70),
 ('CITY', 'Matara', 'මාතර', 'மாத்தறை', 'matara', 'SRID=4326;POINT(80.5550 5.9549)', 60),
 ('CITY', 'Badulla', 'බදුල්ල', 'பதுளை', 'badulla', 'SRID=4326;POINT(81.0550 6.9934)', 50);
INSERT INTO ref.places (parent_id, kind, name_en, slug, centroid, popularity_rank) VALUES
 ((SELECT id FROM ref.places WHERE slug = 'colombo'), 'TRANSIT_HUB', 'Colombo Fort', 'colombo-fort', 'SRID=4326;POINT(79.8428 6.9344)', 95),
 ((SELECT id FROM ref.places WHERE slug = 'colombo'), 'SUBURB', 'Colombo 02', 'colombo-02', 'SRID=4326;POINT(79.8500 6.9220)', 40),
 ((SELECT id FROM ref.places WHERE slug = 'colombo'), 'SUBURB', 'Colombo 03', 'colombo-03', 'SRID=4326;POINT(79.8497 6.9106)', 45),
 ((SELECT id FROM ref.places WHERE slug = 'colombo'), 'SUBURB', 'Colombo 05', 'colombo-05', 'SRID=4326;POINT(79.8650 6.8830)', 40),
 ((SELECT id FROM ref.places WHERE slug = 'colombo'), 'SUBURB', 'Colombo 07', 'colombo-07', 'SRID=4326;POINT(79.8640 6.9110)', 45),
 ((SELECT id FROM ref.places WHERE slug = 'colombo'), 'SUBURB', 'Nugegoda', 'nugegoda', 'SRID=4326;POINT(79.8997 6.8649)', 55),
 ((SELECT id FROM ref.places WHERE slug = 'colombo'), 'SUBURB', 'Rajagiriya', 'rajagiriya', 'SRID=4326;POINT(79.8960 6.9090)', 50),
 ((SELECT id FROM ref.places WHERE slug = 'colombo'), 'SUBURB', 'Malabe', 'malabe', 'SRID=4326;POINT(79.9585 6.9047)', 45);

-- ---------------------------------------------------------------- seat layouts and vehicles
INSERT INTO fleet.seat_layouts (id, vehicle_type_code, name, total_seats, grid_rows, grid_cols, is_template) VALUES
 ('21000000-0000-4000-8000-000000000001', 'VAN', 'Toyota HiAce 15-seat', 15, 6, 3, true),
 ('21000000-0000-4000-8000-000000000002', 'BUS', 'Coach 44-seat', 44, 12, 4, true);
-- Driver on the right (Sri Lanka drives on the left). Seat 0 is the driver, not bookable.
INSERT INTO fleet.seat_layout_seats (layout_id, seat_no, label, grid_row, grid_col, seat_kind, is_bookable) VALUES
 ('21000000-0000-4000-8000-000000000001', 0, 'Driver', 1, 3, 'DRIVER', false),
 ('21000000-0000-4000-8000-000000000002', 0, 'Driver', 1, 4, 'DRIVER', false);
INSERT INTO fleet.seat_layout_seats (layout_id, seat_no, label, grid_row, grid_col, seat_kind)
SELECT '21000000-0000-4000-8000-000000000001', n, n::text,
       CASE WHEN n <= 2 THEN 1 ELSE 2 + (n - 3) / 3 END,
       CASE WHEN n <= 2 THEN n ELSE 1 + (n - 3) % 3 END,
       CASE WHEN n <= 2 THEN 'FRONT' ELSE 'STANDARD' END
  FROM generate_series(1, 15) AS n;
INSERT INTO fleet.seat_layout_seats (layout_id, seat_no, label, grid_row, grid_col)
SELECT '21000000-0000-4000-8000-000000000002', n, n::text, 2 + (n - 1) / 4, 1 + (n - 1) % 4
  FROM generate_series(1, 44) AS n;

CREATE TEMP TABLE dev_vehicles (id uuid PRIMARY KEY, owner uuid, type text, layout uuid, make text, model text, plate text, capacity smallint) ON COMMIT DROP;
INSERT INTO dev_vehicles VALUES
 ('22000000-0000-4000-8000-000000000001', '11111111-0000-4000-8000-000000000002', 'VAN',           '21000000-0000-4000-8000-000000000001', 'Toyota',       'HiAce',  'WP CAB-1234', 15),
 ('22000000-0000-4000-8000-000000000002', '11111111-0000-4000-8000-000000000003', 'CAR',           NULL,                                   'Toyota',       'Axio',   'WP CAR-5521', 4),
 ('22000000-0000-4000-8000-000000000003', '11111111-0000-4000-8000-000000000004', 'BUS',           '21000000-0000-4000-8000-000000000002', 'Ashok Leyland', 'Viking', 'NB BUS-9042', 44),
 ('22000000-0000-4000-8000-000000000004', '11111111-0000-4000-8000-000000000005', 'THREE_WHEELER', NULL,                                   'Bajaj',        'RE',     'WP TUK-3390', 3),
 ('22000000-0000-4000-8000-000000000005', '11111111-0000-4000-8000-000000000006', 'BIKE',          NULL,                                   'Honda',        'Dio',    'WP BIK-7716', 1),
 ('22000000-0000-4000-8000-000000000006', '11111111-0000-4000-8000-000000000002', 'CAR',           NULL,                                   'Toyota',       'Prius',  'WP CAX-4410', 4);
INSERT INTO fleet.vehicles (id, owner_user_id, vehicle_type_code, seat_layout_id, make, model, model_year, colour, plate_no, plate_no_normalized,
                            passenger_capacity, status, approved_at, approved_by_user_id)
SELECT id, owner, type, layout, make, model, 2019, 'White', plate, regexp_replace(plate, '[^A-Z0-9]', '', 'g'),
       capacity, 'APPROVED', now(), '11111111-0000-4000-8000-000000000099'
  FROM dev_vehicles;
INSERT INTO fleet.vehicle_drivers (vehicle_id, driver_user_id, relation)
SELECT id, owner, 'OWNER_DRIVER' FROM dev_vehicles;
INSERT INTO fleet.vehicle_documents (vehicle_id, document_type_code, document_number_hint, expires_on, status, reviewed_at, reviewed_by_user_id)
SELECT v.id, d.code, '••••' || right(regexp_replace(v.plate, '[^0-9]', '', 'g'), 4),
       CASE WHEN d.requires_expiry THEN current_date + 300 END, 'APPROVED', now(), '11111111-0000-4000-8000-000000000099'
  FROM dev_vehicles v CROSS JOIN ref.document_types d
 WHERE d.applies_to = 'VEHICLE';

-- ---------------------------------------------------------------- trips ("Find a Ride" + "Your Active Postings")
-- Times are UTC; Sri Lanka is UTC+5:30, so 01:00 UTC = 6:30 AM in Colombo.
CREATE TEMP TABLE dev_trips (id uuid PRIMARY KEY, ref text, driver uuid, vehicle uuid, origin text, destination text,
                             departs timestamptz, minutes integer, price bigint) ON COMMIT DROP;
INSERT INTO dev_trips VALUES
 ('33000000-0000-4000-8000-000000000001', 'TR-DEVKANDY', '11111111-0000-4000-8000-000000000002', '22000000-0000-4000-8000-000000000001', 'colombo',      'kandy',      date_trunc('day', now()) + interval '1 day 01:00', 240, 85000),
 ('33000000-0000-4000-8000-000000000002', 'TR-DEVGALLE', '11111111-0000-4000-8000-000000000003', '22000000-0000-4000-8000-000000000002', 'colombo',      'galle',      date_trunc('day', now()) + interval '1 day 01:30', 150, 65000),
 ('33000000-0000-4000-8000-000000000003', 'TR-DEVJAFNA', '11111111-0000-4000-8000-000000000004', '22000000-0000-4000-8000-000000000003', 'colombo',      'jaffna',     date_trunc('day', now()) + interval '2 days 15:30', 540, 250000),
 ('33000000-0000-4000-8000-000000000004', 'TR-DEVNUGEG', '11111111-0000-4000-8000-000000000005', '22000000-0000-4000-8000-000000000004', 'colombo-fort', 'nugegoda',   date_trunc('day', now()) + interval '1 day 03:00', 45, 40000),
 ('33000000-0000-4000-8000-000000000005', 'TR-DEVRAJAG', '11111111-0000-4000-8000-000000000006', '22000000-0000-4000-8000-000000000005', 'colombo-fort', 'rajagiriya', date_trunc('day', now()) + interval '1 day 02:30', 30, 25000),
 ('33000000-0000-4000-8000-000000000006', 'TR-DEVMATAR', '11111111-0000-4000-8000-000000000002', '22000000-0000-4000-8000-000000000006', 'colombo',      'matara',     date_trunc('day', now()) + interval '3 days 23:30', 180, 70000);
INSERT INTO trips.trips (id, trip_ref, kind, driver_user_id, vehicle_id, vehicle_type_code, vehicle_display_name, vehicle_plate_no, seat_selection,
                         origin_place_id, origin_label, origin_point, destination_place_id, destination_label, destination_point,
                         departure_at, est_arrival_at, price_per_seat_cents, seats_total, seats_available)
SELECT t.id, t.ref, 'SCHEDULED', t.driver, t.vehicle, v.type, v.make || ' ' || v.model, v.plate, vt.seat_selection,
       o.id, o.name_en, o.centroid, d.id, d.name_en, d.centroid,
       t.departs, t.departs + make_interval(mins => t.minutes), t.price, v.capacity, v.capacity
  FROM dev_trips t
  JOIN dev_vehicles v ON v.id = t.vehicle
  JOIN ref.vehicle_types vt ON vt.code = v.type
  JOIN ref.places o ON o.slug = t.origin
  JOIN ref.places d ON d.slug = t.destination;
-- Seat inventory: copied from the layout for van / bus, numbered 1..N otherwise.
INSERT INTO trips.trip_seats (trip_id, seat_no, label, grid_row, grid_col, is_bookable)
SELECT t.id, s.seat_no, s.label, s.grid_row, s.grid_col, s.is_bookable
  FROM dev_trips t JOIN dev_vehicles v ON v.id = t.vehicle JOIN fleet.seat_layout_seats s ON s.layout_id = v.layout;
INSERT INTO trips.trip_seats (trip_id, seat_no, label, grid_row, grid_col)
SELECT t.id, n, n::text, 1, n
  FROM dev_trips t JOIN dev_vehicles v ON v.id = t.vehicle, generate_series(1, v.capacity) AS n
 WHERE v.layout IS NULL;

-- ---------------------------------------------------------------- bookings
-- Kandy van: seats 1–9 booked (6 of 15 left). Ishan has seat 6, paid by wallet.
-- Matara car: all 4 seats booked ("Full").
CREATE TEMP TABLE dev_bookings (id uuid PRIMARY KEY, ref text, trip uuid, customer uuid, seat smallint, method text, pay_status text) ON COMMIT DROP;
INSERT INTO dev_bookings VALUES
 ('34000000-0000-4000-8000-000000000006', 'BK-DEVISHAN', '33000000-0000-4000-8000-000000000001', '11111111-0000-4000-8000-000000000001', 6, 'WALLET', 'PAID');
INSERT INTO dev_bookings
SELECT ('34000000-0000-4000-8000-0000000000' || lpad(seat::text, 2, '0'))::uuid, 'BK-DEVKAN' || lpad(seat::text, 2, '0'),
       '33000000-0000-4000-8000-000000000001',
       ('11111111-0000-4000-8000-0000000001' || lpad(seat::text, 2, '0'))::uuid, seat, 'CASH', 'CASH_DUE'
  FROM unnest(ARRAY[1, 2, 3, 4, 5, 7, 8, 9]) AS seat;
INSERT INTO dev_bookings
SELECT ('34000000-0000-4000-8000-0000000001' || lpad(seat::text, 2, '0'))::uuid, 'BK-DEVMAT' || lpad(seat::text, 2, '0'),
       '33000000-0000-4000-8000-000000000006',
       ('11111111-0000-4000-8000-0000000001' || lpad((seat + 8)::text, 2, '0'))::uuid, seat, 'CASH', 'CASH_DUE'
  FROM generate_series(1, 4) AS seat;
INSERT INTO trips.bookings (id, booking_ref, trip_id, customer_user_id, status, seat_count, price_per_seat_cents, fare_subtotal_cents, fare_total_cents,
                            payment_method, payment_status, payment_intent_id, idempotency_key, confirmed_at)
SELECT b.id, b.ref, b.trip, b.customer, 'CONFIRMED', 1, t.price_per_seat_cents, t.price_per_seat_cents, t.price_per_seat_cents,
       b.method, b.pay_status,
       CASE WHEN b.ref = 'BK-DEVISHAN' THEN '55000000-0000-4000-8000-000000000001'::uuid END,
       'dev-seed:' || b.ref, now()
  FROM dev_bookings b JOIN trips.trips t ON t.id = b.trip;
INSERT INTO trips.booking_seats (booking_id, trip_id, seat_no, status)
SELECT id, trip, seat, 'CONFIRMED' FROM dev_bookings;

-- ---------------------------------------------------------------- dispatch: Nimal online, two incoming requests
INSERT INTO dispatch.driver_shifts (id, driver_user_id, vehicle_id, went_online_at, online_location) VALUES
 ('35000000-0000-4000-8000-000000000001', '11111111-0000-4000-8000-000000000002', '22000000-0000-4000-8000-000000000001', now() - interval '20 minutes', 'SRID=4326;POINT(79.8540 6.9150)');
INSERT INTO dispatch.ride_requests (id, request_ref, customer_user_id, vehicle_type_code, pickup_label, pickup_point, pickup_place_id,
                                    dropoff_label, dropoff_point, dropoff_place_id, scheduled_for, offered_fare_cents, preferred_payment_method,
                                    expires_at, idempotency_key) VALUES
 ('36000000-0000-4000-8000-000000000001', 'RQ-DEVISHAR', '11111111-0000-4000-8000-000000000007', 'CAR',
  'Colombo 03', 'SRID=4326;POINT(79.8497 6.9106)', (SELECT id FROM ref.places WHERE slug = 'colombo-03'),
  'Negombo', 'SRID=4326;POINT(79.8358 7.2083)', (SELECT id FROM ref.places WHERE slug = 'negombo'),
  date_trunc('day', now()) + interval '1 day 09:30', 120000, 'CASH', now() + interval '1 day', 'dev-seed:rq-1'),
 ('36000000-0000-4000-8000-000000000002', 'RQ-DEVKASUN', '11111111-0000-4000-8000-000000000008', 'THREE_WHEELER',
  'Colombo Fort', 'SRID=4326;POINT(79.8428 6.9344)', (SELECT id FROM ref.places WHERE slug = 'colombo-fort'),
  'Malabe', 'SRID=4326;POINT(79.9585 6.9047)', (SELECT id FROM ref.places WHERE slug = 'malabe'),
  date_trunc('day', now()) + interval '1 day 12:00', 50000, 'CASH', now() + interval '1 day', 'dev-seed:rq-2');
INSERT INTO dispatch.ride_request_offers (ride_request_id, driver_user_id, shift_id, distance_m, eta_seconds, expires_at)
SELECT r.id, '11111111-0000-4000-8000-000000000002', '35000000-0000-4000-8000-000000000001', 1800, 420, now() + interval '1 day'
  FROM dispatch.ride_requests r WHERE r.request_ref IN ('RQ-DEVISHAR', 'RQ-DEVKASUN');

-- ---------------------------------------------------------------- Ishan: profile settings, chat, feed, inbox
INSERT INTO profile.saved_addresses (user_id, label_kind, address_text, place_id, location, is_default) VALUES
 ('11111111-0000-4000-8000-000000000001', 'HOME', 'No. 12, Flower Road, Colombo 07', (SELECT id FROM ref.places WHERE slug = 'colombo-07'), 'SRID=4326;POINT(79.8625 6.9105)', true),
 ('11111111-0000-4000-8000-000000000001', 'WORK', 'World Trade Center, Colombo Fort', (SELECT id FROM ref.places WHERE slug = 'colombo-fort'), 'SRID=4326;POINT(79.8437 6.9333)', false);
INSERT INTO profile.emergency_contacts (user_id, full_name, relationship, phone_enc, phone_bidx, phone_hint, is_primary) VALUES
 ('11111111-0000-4000-8000-000000000001', 'Dilani Fernando', 'Sister', convert_to('dev:+94771239876', 'UTF8'), sha256(convert_to('+94771239876', 'UTF8')), '+94 77 ••• 9876', true);

INSERT INTO chat.conversations (id, context_type, context_id, closes_at) VALUES
 ('37000000-0000-4000-8000-000000000001', 'BOOKING', '34000000-0000-4000-8000-000000000006', date_trunc('day', now()) + interval '2 days 05:00');
INSERT INTO chat.conversation_participants (conversation_id, user_id, participant_role) VALUES
 ('37000000-0000-4000-8000-000000000001', '11111111-0000-4000-8000-000000000001', 'CUSTOMER'),
 ('37000000-0000-4000-8000-000000000001', '11111111-0000-4000-8000-000000000002', 'DRIVER');
INSERT INTO chat.messages (conversation_id, sender_user_id, body, client_message_id, created_at) VALUES
 ('37000000-0000-4000-8000-000000000001', '11111111-0000-4000-8000-000000000002', 'Hi! I''m on the way, about 10 mins out.', '37100000-0000-4000-8000-000000000001', now() - interval '3 minutes'),
 ('37000000-0000-4000-8000-000000000001', '11111111-0000-4000-8000-000000000001', 'Great, I''ll be at the main gate.', '37100000-0000-4000-8000-000000000002', now() - interval '2 minutes'),
 ('37000000-0000-4000-8000-000000000001', '11111111-0000-4000-8000-000000000002', 'Perfect, white Toyota HiAce, plate CAB-1234.', '37100000-0000-4000-8000-000000000003', now() - interval '1 minute');

INSERT INTO activity.feed_items (user_id, source_event_id, item_type, title_key, title_params, subject_type, subject_id, action_kind, occurred_at) VALUES
 ('11111111-0000-4000-8000-000000000001', '38000000-0000-4000-8000-000000000001', 'BOOKING_CONFIRMED', 'feed.booking_confirmed',
  jsonb_build_object('from', 'Colombo', 'to', 'Kandy', 'vehicle', 'Van', 'seat', '6',
                     'departure_at', to_char(date_trunc('day', now()) + interval '1 day 01:00', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')),
  'BOOKING', '34000000-0000-4000-8000-000000000006', 'TRACK', now() - interval '10 minutes');

INSERT INTO notify.templates (code, channel, locale, template_version, subject, body, is_active) VALUES
 ('booking.confirmed', 'PUSH', 'en', 1, 'Booking confirmed', 'Your seat on {{from}} → {{to}} ({{date}}) is confirmed.', true),
 ('booking.confirmed', 'SMS',  'en', 1, NULL, 'MSR: Seat {{seat}} on {{from}} → {{to}}, {{date}} confirmed. Ref {{booking_ref}}', true),
 ('wallet.topped_up',  'EMAIL','en', 1, 'Wallet topped up', 'Rs. {{amount}} was added to your wallet.', true);
INSERT INTO notify.notifications (id, user_id, category, template_code, source_event_id, title, body, data, priority, read_at, created_at) VALUES
 ('39000000-0000-4000-8000-000000000001', '11111111-0000-4000-8000-000000000001', 'BOOKING_UPDATES', 'booking.confirmed', '38000000-0000-4000-8000-000000000001',
  'Booking confirmed', 'Your seat on Colombo → Kandy is confirmed.', '{"screen":"ride_tracking","booking_id":"34000000-0000-4000-8000-000000000006"}', 'HIGH', NULL, now() - interval '10 minutes'),
 ('39000000-0000-4000-8000-000000000002', '11111111-0000-4000-8000-000000000001', 'PAYMENTS', 'wallet.topped_up', '38000000-0000-4000-8000-000000000002',
  'Wallet topped up', 'Rs. 4,300 was added to your wallet.', '{"screen":"wallet"}', 'NORMAL', now() - interval '1 day', now() - interval '1 day 1 hour');
INSERT INTO notify.deliveries (notification_id, channel, provider, destination_hint, status, provider_message_id, sent_at, delivered_at) VALUES
 ('39000000-0000-4000-8000-000000000001', 'PUSH',  'FCM',         'Pixel 8',         'DELIVERED', 'dev-fcm-1', now() - interval '10 minutes', now() - interval '10 minutes'),
 ('39000000-0000-4000-8000-000000000001', 'SMS',   'SMS_PRIMARY', '+94 77 ••• 4567', 'DELIVERED', 'dev-sms-1', now() - interval '10 minutes', now() - interval '9 minutes'),
 ('39000000-0000-4000-8000-000000000002', 'EMAIL', 'SES',         'ish•••@mail.com', 'DELIVERED', 'dev-ses-1', now() - interval '1 day 1 hour', now() - interval '1 day 1 hour');
INSERT INTO notify.push_endpoints (user_id, device_id, app, fcm_token) VALUES
 ('11111111-0000-4000-8000-000000000001', '13000000-0000-4000-8000-000000000001', 'MOBILE_APP', 'dev-fcm-token-ishan'),
 ('11111111-0000-4000-8000-000000000002', '13000000-0000-4000-8000-000000000002', 'MOBILE_APP', 'dev-fcm-token-nimal');
INSERT INTO notify.preferences (user_id, category, channel, is_enabled) VALUES
 ('11111111-0000-4000-8000-000000000001', 'PROMOTIONS', 'SMS', false);

-- ---------------------------------------------------------------- platform
INSERT INTO platform.feature_flags (key, description, is_enabled, rollout) VALUES
 ('rides.on_demand_requests', '"Request a ride now" on the Rides tab', true, '{"places":["colombo"]}'),
 ('rides.seat_map', 'Seat selection for vans and buses', true, '{}');
INSERT INTO platform.client_releases (app, platform, min_supported_version, latest_version) VALUES
 ('MOBILE_APP', 'ANDROID', '1.0.0', '1.0.0'), ('MOBILE_APP', 'IOS', '1.0.0', '1.0.0');

COMMIT;
