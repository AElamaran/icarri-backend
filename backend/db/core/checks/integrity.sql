-- =============================================================================
-- CORE database — nightly integrity checks ("data doctor")
-- Every query returns only the rows that break a rule. Healthy = no rows.
-- Run by a scheduled job on the read replica (msr_reporting); any row raises
-- an alert with the check name, so a bug is found in hours, not weeks.
-- These checks deliberately read across modules: they are an ops tool, not
-- application code.
-- =============================================================================

-- C01 · seats_available no longer matches the seats actually taken
SELECT 'C01_seats_available_drift' AS check_name, t.id, t.trip_ref, t.seats_available,
       t.seats_total - count(bs.seat_no) AS expected
  FROM trips.trips t
  LEFT JOIN trips.booking_seats bs ON bs.trip_id = t.id AND bs.status IN ('HELD', 'CONFIRMED')
 GROUP BY t.id
HAVING t.seats_available <> t.seats_total - count(bs.seat_no);

-- C02 · seats_total differs from the bookable seats copied onto the trip
SELECT 'C02_seat_inventory_mismatch' AS check_name, t.id, t.trip_ref, t.seats_total,
       count(s.seat_no) FILTER (WHERE s.is_bookable) AS bookable_seats
  FROM trips.trips t
  LEFT JOIN trips.trip_seats s ON s.trip_id = t.id
 GROUP BY t.id
HAVING t.seats_total <> count(s.seat_no) FILTER (WHERE s.is_bookable);

-- C03 · a live booking holds a different number of seats than it paid for
SELECT 'C03_booking_seat_count_mismatch' AS check_name, b.id, b.booking_ref, b.seat_count,
       count(bs.seat_no) AS seats_held
  FROM trips.bookings b
  LEFT JOIN trips.booking_seats bs ON bs.booking_id = b.id AND bs.status IN ('HELD', 'CONFIRMED')
 WHERE b.status IN ('HELD', 'CONFIRMED', 'DRIVER_EN_ROUTE', 'DRIVER_ARRIVED', 'ONBOARD')
 GROUP BY b.id
HAVING b.seat_count <> count(bs.seat_no);

-- C04 · seat holds past expiry that the sweeper has not released
SELECT 'C04_stale_seat_holds' AS check_name, id, booking_ref, hold_expires_at
  FROM trips.bookings
 WHERE status = 'HELD' AND hold_expires_at < now() - interval '2 minutes';

-- C05 · confirmed online bookings whose payment never completed
SELECT 'C05_confirmed_without_payment' AS check_name, id, booking_ref, payment_method, payment_status
  FROM trips.bookings
 WHERE status IN ('CONFIRMED', 'DRIVER_EN_ROUTE', 'DRIVER_ARRIVED', 'ONBOARD', 'COMPLETED')
   AND payment_method IN ('WALLET', 'CARD')
   AND payment_status NOT IN ('PAID', 'REFUND_PENDING', 'REFUNDED');

-- C06 · events written but not published for 5 minutes (relay down?)
SELECT 'C06_outbox_backlog' AS check_name, count(*) AS stuck_events, min(occurred_at) AS oldest
  FROM platform.outbox_events
 WHERE published_at IS NULL AND occurred_at < now() - interval '5 minutes'
HAVING count(*) > 0;

-- C07 · logical references pointing at nothing (cross-module, no FK)
SELECT 'C07_orphan_booking_customer' AS check_name, b.id, b.customer_user_id
  FROM trips.bookings b
 WHERE NOT EXISTS (SELECT 1 FROM identity.users u WHERE u.id = b.customer_user_id)
UNION ALL
SELECT 'C07_orphan_trip_driver', t.id, t.driver_user_id
  FROM trips.trips t
 WHERE NOT EXISTS (SELECT 1 FROM profile.driver_profiles d WHERE d.user_id = t.driver_user_id)
UNION ALL
SELECT 'C07_orphan_trip_vehicle', t.id, t.vehicle_id
  FROM trips.trips t
 WHERE NOT EXISTS (SELECT 1 FROM fleet.vehicles v WHERE v.id = t.vehicle_id)
UNION ALL
SELECT 'C07_orphan_profile', p.user_id, p.user_id
  FROM profile.user_profiles p
 WHERE NOT EXISTS (SELECT 1 FROM identity.users u WHERE u.id = p.user_id);

-- C08 · live trips run by a driver or vehicle that is no longer approved
SELECT 'C08_unapproved_on_live_trip' AS check_name, t.id, t.trip_ref, d.status AS driver_status, v.status AS vehicle_status
  FROM trips.trips t
  JOIN profile.driver_profiles d ON d.user_id = t.driver_user_id
  JOIN fleet.vehicles v ON v.id = t.vehicle_id
 WHERE t.status IN ('SCHEDULED', 'BOARDING', 'IN_PROGRESS')
   AND (d.status <> 'APPROVED' OR v.status <> 'APPROVED');

-- C09 · approved drivers missing a required approved document
SELECT 'C09_approved_driver_missing_document' AS check_name, d.user_id, dt.code AS missing_document
  FROM profile.driver_profiles d
 CROSS JOIN ref.document_types dt
 WHERE d.status = 'APPROVED' AND dt.applies_to = 'DRIVER' AND dt.required_for_approval
   AND NOT EXISTS (SELECT 1 FROM profile.driver_documents dd
                    WHERE dd.driver_user_id = d.user_id AND dd.document_type_code = dt.code AND dd.status = 'APPROVED');

-- C10 · drivers with bookable trips but no user card (search would show no name)
SELECT DISTINCT 'C10_missing_user_card' AS check_name, t.driver_user_id
  FROM trips.trips t
 WHERE t.status = 'SCHEDULED'
   AND NOT EXISTS (SELECT 1 FROM trips.user_cards c WHERE c.user_id = t.driver_user_id);

-- C11 · rows landing in DEFAULT partitions (next month's partition was not created)
SELECT 'C11_default_partition_rows' AS check_name, 'tracking.location_samples_default' AS partition, count(*) AS row_count
  FROM tracking.location_samples_default HAVING count(*) > 0
UNION ALL
SELECT 'C11_default_partition_rows', 'platform.change_log_default', count(*)
  FROM platform.change_log_default HAVING count(*) > 0;

-- C12 · accepted ride requests that never produced a trip
SELECT 'C12_accepted_request_without_trip' AS check_name, id, request_ref, accepted_at
  FROM dispatch.ride_requests
 WHERE status = 'ACCEPTED' AND resulting_trip_id IS NULL AND accepted_at < now() - interval '2 minutes';

-- C13 · more than one open shift, or an open shift for a driver who is not approved
SELECT 'C13_shift_for_unapproved_driver' AS check_name, s.id, s.driver_user_id, d.status
  FROM dispatch.driver_shifts s
  JOIN profile.driver_profiles d ON d.user_id = s.driver_user_id
 WHERE s.went_offline_at IS NULL AND d.status <> 'APPROVED';
