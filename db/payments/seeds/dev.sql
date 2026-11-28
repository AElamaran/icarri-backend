-- payments database · DEV SEED — local, dev and staging only. Never run in production.
--
-- Matches the prototype and core/seeds/dev.sql (same user and booking ids):
--   * Ishan's wallet: top-up Rs 4,300 by card, then Rs 850 for seat 6 on the
--     Kandy van → balance Rs 3,450.00, Rs 850 held in escrow until the trip ends.
--   * Nimal's week: 14 rides + 6 parcels, gross Rs 18,400, 15% commission
--     Rs 2,760, net Rs 15,640 (Profile → Driver Earnings).
-- Every amount is posted through the ledger, so balances, settlement totals
-- and the integrity checks all agree. The 20 earning lines point at past
-- bookings that are not in the core seed.
--
-- Apply after migrations:  psql "$PAYMENTS_DATABASE_URL" -v ON_ERROR_STOP=1 -f payments/seeds/dev.sql

BEGIN;
SELECT set_config('app.actor_kind', 'SYSTEM', true),
       set_config('app.change_reason', 'dev seed', true);

-- Commission: 15% everywhere from 2026. Production rules are created by finance.
INSERT INTO payments.commission_rules (id, service_type, rate_bps, effective_during) VALUES
 ('51000000-0000-4000-8000-000000000001', 'SEAT_BOOKING',   1500, tstzrange('2026-01-01 00:00:00+00', NULL)),
 ('51000000-0000-4000-8000-000000000002', 'ON_DEMAND_RIDE', 1500, tstzrange('2026-01-01 00:00:00+00', NULL)),
 ('51000000-0000-4000-8000-000000000003', 'PARCEL',         1500, tstzrange('2026-01-01 00:00:00+00', NULL));

INSERT INTO ledger.accounts (id, account_type, owner_user_id, normal_side, allow_negative) VALUES
 ('52000000-0000-4000-8000-000000000001', 'CUSTOMER_WALLET',             '11111111-0000-4000-8000-000000000001', 'CREDIT', false),
 ('52000000-0000-4000-8000-000000000002', 'DRIVER_EARNINGS',             '11111111-0000-4000-8000-000000000002', 'CREDIT', false),
 ('52000000-0000-4000-8000-000000000003', 'CASH_RECEIVABLE_FROM_DRIVER', '11111111-0000-4000-8000-000000000002', 'DEBIT',  false);

INSERT INTO payments.saved_payment_methods (id, user_id, token_enc, brand, last4, exp_month, exp_year, is_default) VALUES
 ('53000000-0000-4000-8000-000000000001', '11111111-0000-4000-8000-000000000001', '\x00', 'VISA', '4242', 12, 2029, true);

INSERT INTO payments.payout_accounts (id, user_id, bank_code, branch_code, account_holder_name, account_number_enc, account_number_bidx,
                                      account_number_hint, status, is_default, verified_at, payouts_allowed_after) VALUES
 ('54000000-0000-4000-8000-000000000001', '11111111-0000-4000-8000-000000000002', '7010', '001', 'N Perera', convert_to('dev:8001234561234', 'UTF8'),
  sha256(convert_to('nimal-boc-001', 'UTF8')), '••••1234', 'VERIFIED', true, now() - interval '30 days', now() - interval '28 days');

DO $$
DECLARE
    wallet   constant uuid := '52000000-0000-4000-8000-000000000001';
    earnings constant uuid := '52000000-0000-4000-8000-000000000002';
    clearing uuid := (SELECT id FROM ledger.accounts WHERE account_type = 'PAYHERE_CLEARING');
    escrow   uuid := (SELECT id FROM ledger.accounts WHERE account_type = 'BOOKING_ESCROW');
    revenue  uuid := (SELECT id FROM ledger.accounts WHERE account_type = 'PLATFORM_REVENUE');
    week     date := date_trunc('week', now())::date;
    settle   constant uuid := '57000000-0000-4000-8000-000000000001';
    tx       uuid;
    cx       uuid;
    item     record;
    i        integer := 0;
BEGIN
    -- Ishan tops up Rs 4,300 by card.
    INSERT INTO ledger.journal_transactions (txn_type, reference_type, reference_id, idempotency_key, posted_by_service, memo)
    VALUES ('WALLET_TOPUP', 'PAYMENT_INTENT', '55000000-0000-4000-8000-000000000002', 'dev-seed:topup:1', 'dev-seed', 'Card top-up')
    RETURNING id INTO tx;
    INSERT INTO ledger.journal_entries (txn_id, account_id, side, amount_cents, currency) VALUES
     (tx, clearing, 'DEBIT', 430000, 'LKR'), (tx, wallet, 'CREDIT', 430000, 'LKR');
    INSERT INTO payments.payment_intents (id, intent_ref, purpose, payer_user_id, reference_type, reference_id, amount_cents, method, status,
                                          provider, provider_order_id, provider_payment_id, saved_method_id, ledger_txn_id, idempotency_key, succeeded_at)
    VALUES ('55000000-0000-4000-8000-000000000002', 'PI-DEVTOPUP', 'WALLET_TOPUP', '11111111-0000-4000-8000-000000000001', 'WALLET', wallet,
            430000, 'CARD', 'SUCCEEDED', 'PAYHERE', 'DEV-ORDER-0001', 'DEV-PAY-0001', '53000000-0000-4000-8000-000000000001', tx,
            'dev-seed:topup:1', now() - interval '1 day');

    -- Ishan pays Rs 850 for seat 6 (core booking 34000000-…-0006) from the wallet; held in escrow.
    INSERT INTO ledger.journal_transactions (txn_type, reference_type, reference_id, idempotency_key, posted_by_service, memo)
    VALUES ('BOOKING_CHARGE', 'BOOKING', '34000000-0000-4000-8000-000000000006', 'booking:34000000-0000-4000-8000-000000000006:charge', 'dev-seed', 'Seat 6, Colombo → Kandy')
    RETURNING id INTO tx;
    INSERT INTO ledger.journal_entries (txn_id, account_id, side, amount_cents, currency) VALUES
     (tx, wallet, 'DEBIT', 85000, 'LKR'), (tx, escrow, 'CREDIT', 85000, 'LKR');
    INSERT INTO payments.payment_intents (id, intent_ref, purpose, payer_user_id, payee_user_id, reference_type, reference_id, amount_cents, method,
                                          status, ledger_txn_id, idempotency_key, succeeded_at)
    VALUES ('55000000-0000-4000-8000-000000000001', 'PI-DEVSEAT6', 'BOOKING', '11111111-0000-4000-8000-000000000001', '11111111-0000-4000-8000-000000000002',
            'BOOKING', '34000000-0000-4000-8000-000000000006', 85000, 'WALLET', 'SUCCEEDED', tx,
            'booking:34000000-0000-4000-8000-000000000006:charge', now() - interval '10 minutes');

    -- Nimal's current week: 20 completed bookings paid by card.
    INSERT INTO payments.settlements (id, driver_user_id, period_start, period_end)
    VALUES (settle, '11111111-0000-4000-8000-000000000002', week, week + 7);
    FOR item IN
        SELECT * FROM (VALUES
            ('SEAT_BOOKING', 'Colombo → Kandy',          85000),
            ('SEAT_BOOKING', 'Colombo → Galle',          65000),
            ('PARCEL',       'Colombo 07 → Kandy',       45000),
            ('SEAT_BOOKING', 'Colombo Fort → Nugegoda',  40000),
            ('PARCEL',       'Negombo → Colombo 03',     25000)) AS listed(service, route, gross)
        UNION ALL
        SELECT 'SEAT_BOOKING', 'Colombo → Kandy', 120000 FROM generate_series(1, 11)
        UNION ALL
        SELECT 'PARCEL', 'Colombo → Kandy', 65000 FROM generate_series(1, 4)
    LOOP
        i := i + 1;
        INSERT INTO ledger.journal_transactions (txn_type, reference_type, reference_id, idempotency_key, posted_by_service, memo)
        VALUES ('BOOKING_RELEASE', 'BOOKING', ('56000000-0000-4000-8000-0000000000' || lpad(i::text, 2, '0'))::uuid,
                'dev-seed:earning:' || i || ':release', 'dev-seed', item.route)
        RETURNING id INTO tx;
        INSERT INTO ledger.journal_entries (txn_id, account_id, side, amount_cents, currency) VALUES
         (tx, clearing, 'DEBIT', item.gross, 'LKR'), (tx, earnings, 'CREDIT', item.gross, 'LKR');
        INSERT INTO ledger.journal_transactions (txn_type, reference_type, reference_id, idempotency_key, posted_by_service)
        VALUES ('COMMISSION', 'BOOKING', ('56000000-0000-4000-8000-0000000000' || lpad(i::text, 2, '0'))::uuid,
                'dev-seed:earning:' || i || ':commission', 'dev-seed')
        RETURNING id INTO cx;
        INSERT INTO ledger.journal_entries (txn_id, account_id, side, amount_cents, currency) VALUES
         (cx, earnings, 'DEBIT', item.gross * 1500 / 10000, 'LKR'), (cx, revenue, 'CREDIT', item.gross * 1500 / 10000, 'LKR');
        INSERT INTO payments.earning_items (driver_user_id, booking_id, service_type, collection_method, route_label, gross_cents,
                                            commission_rule_id, commission_bps, commission_cents, net_cents, earned_at, settlement_id, ledger_txn_id)
        VALUES ('11111111-0000-4000-8000-000000000002', ('56000000-0000-4000-8000-0000000000' || lpad(i::text, 2, '0'))::uuid,
                item.service, 'ONLINE', item.route, item.gross,
                CASE item.service WHEN 'PARCEL' THEN '51000000-0000-4000-8000-000000000003'::uuid ELSE '51000000-0000-4000-8000-000000000001'::uuid END,
                1500, item.gross * 1500 / 10000, item.gross - item.gross * 1500 / 10000,
                now() - make_interval(mins => 5 * i), settle, tx);
    END LOOP;

    -- Running totals of the open week, as the Payments service keeps them.
    UPDATE payments.settlements s
       SET online_gross_cents = t.gross, commission_cents = t.commission, net_payable_cents = t.net,
           ride_count = t.rides, parcel_count = t.parcels
      FROM (SELECT sum(gross_cents) AS gross, sum(commission_cents) AS commission, sum(net_cents) AS net,
                   count(*) FILTER (WHERE service_type <> 'PARCEL') AS rides,
                   count(*) FILTER (WHERE service_type = 'PARCEL') AS parcels
              FROM payments.earning_items WHERE settlement_id = settle) t
     WHERE s.id = settle;
END $$;

COMMIT;
