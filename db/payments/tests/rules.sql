-- Payments database rule tests. Run by db_test.go on a freshly migrated database.
-- Each block raises NOTICE 'PASS …' or fails with an exception.
-- The work runs as msr_payments_app, the role the Payments service uses.
SET client_min_messages = notice;
-- Helpers are created before switching role: app roles have no TEMP privilege.
CREATE FUNCTION pg_temp.acct(t text) RETURNS uuid LANGUAGE sql AS $$ SELECT id FROM ledger.accounts WHERE account_type = t AND owner_user_id IS NULL $$;
CREATE FUNCTION pg_temp.bal(a uuid) RETURNS bigint LANGUAGE sql AS $$ SELECT balance_cents FROM ledger.account_balances WHERE account_id = a $$;
SET ROLE msr_payments_app;

DO $$ BEGIN
  INSERT INTO ledger.accounts (id, account_type, owner_user_id, normal_side) VALUES
   ('a0000000-0000-0000-0000-000000000001', 'CUSTOMER_WALLET', '00000000-0000-0000-0000-0000000000b1', 'CREDIT'),
   ('a0000000-0000-0000-0000-000000000002', 'DRIVER_EARNINGS', '00000000-0000-0000-0000-0000000000a1', 'CREDIT');
  IF (SELECT count(*) FROM ledger.account_balances
       WHERE account_id IN ('a0000000-0000-0000-0000-000000000001', 'a0000000-0000-0000-0000-000000000002') AND balance_cents = 0) <> 2 THEN
    RAISE EXCEPTION 'P01 FAIL balance rows';
  END IF;
  RAISE NOTICE 'PASS P01 balance rows created automatically for new accounts';
END $$;

-- P02 top up Rs 1,000, then pay Rs 850 into escrow
DO $$ DECLARE w uuid := 'a0000000-0000-0000-0000-000000000001'; tx uuid; BEGIN
  INSERT INTO ledger.journal_transactions (txn_type, reference_type, reference_id, idempotency_key, posted_by_service)
  VALUES ('WALLET_TOPUP', 'PAYMENT_INTENT', gen_random_uuid(), 'topup-1', 'test') RETURNING id INTO tx;
  INSERT INTO ledger.journal_entries (txn_id, account_id, side, amount_cents, currency) VALUES
   (tx, pg_temp.acct('PAYHERE_CLEARING'), 'DEBIT', 100000, 'LKR'), (tx, w, 'CREDIT', 100000, 'LKR');
  INSERT INTO ledger.journal_transactions (txn_type, reference_type, reference_id, idempotency_key, posted_by_service)
  VALUES ('BOOKING_CHARGE', 'BOOKING', '30000000-0000-0000-0000-000000000001', 'booking:1:charge', 'test') RETURNING id INTO tx;
  INSERT INTO ledger.journal_entries (txn_id, account_id, side, amount_cents, currency) VALUES
   (tx, w, 'DEBIT', 85000, 'LKR'), (tx, pg_temp.acct('BOOKING_ESCROW'), 'CREDIT', 85000, 'LKR');
  IF pg_temp.bal(w) <> 15000 OR pg_temp.bal(pg_temp.acct('BOOKING_ESCROW')) <> 85000 THEN
    RAISE EXCEPTION 'P02 FAIL wallet % escrow %', pg_temp.bal(w), pg_temp.bal(pg_temp.acct('BOOKING_ESCROW'));
  END IF;
  RAISE NOTICE 'PASS P02 top-up 1,000 then charge 850 → wallet 150.00, escrow 850.00';
END $$;

-- P03 overdraft refused by the database
DO $$ DECLARE tx uuid; BEGIN
  INSERT INTO ledger.journal_transactions (txn_type, reference_type, reference_id, idempotency_key, posted_by_service)
  VALUES ('BOOKING_CHARGE', 'BOOKING', gen_random_uuid(), 'booking:2:charge', 'test') RETURNING id INTO tx;
  INSERT INTO ledger.journal_entries (txn_id, account_id, side, amount_cents, currency) VALUES
   (tx, 'a0000000-0000-0000-0000-000000000001', 'DEBIT', 20000, 'LKR'), (tx, pg_temp.acct('BOOKING_ESCROW'), 'CREDIT', 20000, 'LKR');
  RAISE EXCEPTION 'P03 FAIL overdraft allowed';
EXCEPTION WHEN check_violation THEN RAISE NOTICE 'PASS P03 spending 200 from a 150 wallet refused (insufficient funds)';
END $$;

-- P04 manual adjustments need a person + memo; unbalanced transactions refused at commit
DO $$ BEGIN
  INSERT INTO ledger.journal_transactions (txn_type, reference_type, reference_id, idempotency_key, posted_by_service)
  VALUES ('ADJUSTMENT', 'BOOKING', gen_random_uuid(), 'bad-1', 'test');
  RAISE EXCEPTION 'P04 FAIL adjustment without staff/memo allowed';
EXCEPTION WHEN check_violation THEN RAISE NOTICE 'PASS P04a manual ADJUSTMENT without a named staff user and memo refused';
END $$;
DO $$ DECLARE tx uuid; BEGIN
  INSERT INTO ledger.journal_transactions (txn_type, reference_type, reference_id, idempotency_key, posted_by_service)
  VALUES ('REFUND', 'BOOKING', gen_random_uuid(), 'bad-2', 'test') RETURNING id INTO tx;
  INSERT INTO ledger.journal_entries (txn_id, account_id, side, amount_cents, currency) VALUES
   (tx, pg_temp.acct('BOOKING_ESCROW'), 'DEBIT', 100, 'LKR'), (tx, 'a0000000-0000-0000-0000-000000000001', 'CREDIT', 50, 'LKR');
  SET CONSTRAINTS ALL IMMEDIATE;
  RAISE EXCEPTION 'P04 FAIL unbalanced accepted';
EXCEPTION WHEN raise_exception THEN
  IF SQLERRM LIKE '%unbalanced%' THEN RAISE NOTICE 'PASS P04b debits 100 / credits 50 refused: %', SQLERRM; ELSE RAISE; END IF;
END $$;

-- P05 trip completes: escrow → driver, commission → platform; double release and duplicate posting refused
DO $$ DECLARE tx uuid; d uuid := 'a0000000-0000-0000-0000-000000000002'; BEGIN
  INSERT INTO ledger.journal_transactions (txn_type, reference_type, reference_id, idempotency_key, posted_by_service)
  VALUES ('BOOKING_RELEASE', 'BOOKING', '30000000-0000-0000-0000-000000000001', 'booking:1:release', 'test') RETURNING id INTO tx;
  INSERT INTO ledger.journal_entries (txn_id, account_id, side, amount_cents, currency) VALUES
   (tx, pg_temp.acct('BOOKING_ESCROW'), 'DEBIT', 85000, 'LKR'), (tx, d, 'CREDIT', 85000, 'LKR');
  INSERT INTO ledger.journal_transactions (txn_type, reference_type, reference_id, idempotency_key, posted_by_service)
  VALUES ('COMMISSION', 'BOOKING', '30000000-0000-0000-0000-000000000001', 'booking:1:commission', 'test') RETURNING id INTO tx;
  INSERT INTO ledger.journal_entries (txn_id, account_id, side, amount_cents, currency) VALUES
   (tx, d, 'DEBIT', 12750, 'LKR'), (tx, pg_temp.acct('PLATFORM_REVENUE'), 'CREDIT', 12750, 'LKR');
  IF pg_temp.bal(d) <> 72250 OR pg_temp.bal(pg_temp.acct('BOOKING_ESCROW')) <> 0 THEN RAISE EXCEPTION 'P05 FAIL driver %', pg_temp.bal(d); END IF;
  BEGIN
    INSERT INTO ledger.journal_transactions (txn_type, reference_type, reference_id, idempotency_key, posted_by_service)
    VALUES ('BOOKING_RELEASE', 'BOOKING', '30000000-0000-0000-0000-000000000001', 'booking:1:release-again', 'test') RETURNING id INTO tx;
    INSERT INTO ledger.journal_entries (txn_id, account_id, side, amount_cents, currency) VALUES
     (tx, pg_temp.acct('BOOKING_ESCROW'), 'DEBIT', 85000, 'LKR'), (tx, d, 'CREDIT', 85000, 'LKR');
    RAISE EXCEPTION 'P05 FAIL double release';
  EXCEPTION WHEN check_violation THEN NULL;
  END;
  BEGIN
    INSERT INTO ledger.journal_transactions (txn_type, reference_type, reference_id, idempotency_key, posted_by_service)
    VALUES ('COMMISSION', 'BOOKING', gen_random_uuid(), 'booking:1:commission', 'test');
    RAISE EXCEPTION 'P05 FAIL duplicate idempotency key';
  EXCEPTION WHEN unique_violation THEN NULL;
  END;
  RAISE NOTICE 'PASS P05 completion: driver net 722.50 after 15%% commission; double escrow release and duplicate posting refused';
END $$;

-- P06 the app cannot edit balances or the journal, delete money records, or alter webhook payloads
DO $$ BEGIN
  BEGIN UPDATE ledger.account_balances SET balance_cents = 99999999; RAISE EXCEPTION 'P06 FAIL balance'; EXCEPTION WHEN insufficient_privilege THEN NULL; END;
  BEGIN UPDATE ledger.journal_entries SET amount_cents = 1; RAISE EXCEPTION 'P06 FAIL journal'; EXCEPTION WHEN insufficient_privilege THEN NULL; END;
  BEGIN DELETE FROM payments.payment_intents; RAISE EXCEPTION 'P06 FAIL delete'; EXCEPTION WHEN insufficient_privilege THEN NULL; END;
  BEGIN UPDATE payments.provider_events SET payload = '{}'; RAISE EXCEPTION 'P06 FAIL payload'; EXCEPTION WHEN insufficient_privilege THEN NULL; END;
  RAISE NOTICE 'PASS P06 app role: no direct balance edit, no journal edit, no delete, webhook payload immutable';
END $$;

-- P07 one live charge per booking; payment timeline written by trigger
DO $$ DECLARE n int; BEGIN
  PERFORM set_config('app.actor_user_id', '00000000-0000-0000-0000-0000000000b1', true);
  PERFORM set_config('app.actor_kind', 'CUSTOMER', true);
  INSERT INTO payments.payment_intents (intent_ref, purpose, payer_user_id, reference_type, reference_id, amount_cents, method, idempotency_key)
  VALUES ('PI-00000001', 'BOOKING', '00000000-0000-0000-0000-0000000000b1', 'BOOKING', '30000000-0000-0000-0000-000000000009', 85000, 'WALLET', 'pi-1');
  BEGIN
    INSERT INTO payments.payment_intents (intent_ref, purpose, payer_user_id, reference_type, reference_id, amount_cents, method, idempotency_key)
    VALUES ('PI-00000002', 'BOOKING', '00000000-0000-0000-0000-0000000000b1', 'BOOKING', '30000000-0000-0000-0000-000000000009', 85000, 'WALLET', 'pi-2');
    RAISE EXCEPTION 'P07 FAIL double charge';
  EXCEPTION WHEN unique_violation THEN NULL;
  END;
  SELECT count(*) INTO n FROM payments.payment_intent_status_history h
    JOIN payments.payment_intents p ON p.id = h.payment_intent_id
   WHERE p.intent_ref = 'PI-00000001' AND h.actor_kind = 'CUSTOMER';
  IF n <> 1 THEN RAISE EXCEPTION 'P07 FAIL timeline'; END IF;
  RAISE NOTICE 'PASS P07 double tap: a second live charge for the same booking is refused; payment timeline row written';
END $$;

-- P08 two-person rule on payouts; card tokens redacted in the change log
DO $$ DECLARE acc uuid; j jsonb; BEGIN
  INSERT INTO payments.payout_accounts (user_id, bank_code, branch_code, account_holder_name, account_number_enc, account_number_bidx, account_number_hint)
  VALUES ('00000000-0000-0000-0000-0000000000a1', '7010', '001', 'N Perera', '\x99', '\x99', '••••1234') RETURNING id INTO acc;
  BEGIN
    INSERT INTO payments.payouts (payout_ref, driver_user_id, payout_account_id, kind, amount_cents, status,
                                  approved_by_user_id, approved_at, second_approver_user_id, second_approved_at, idempotency_key)
    VALUES ('PO-00000001', '00000000-0000-0000-0000-0000000000a1', acc, 'EARLY', 20000000, 'APPROVED',
            '00000000-0000-0000-0000-0000000000f1', now(), '00000000-0000-0000-0000-0000000000f1', now(), 'po-1');
    RAISE EXCEPTION 'P08 FAIL self second-approval';
  EXCEPTION WHEN check_violation THEN NULL;
  END;
  INSERT INTO payments.saved_payment_methods (user_id, token_enc, brand, last4, exp_month, exp_year)
  VALUES ('00000000-0000-0000-0000-0000000000b1', '\xdeadbeef', 'VISA', '4242', 12, 2029);
  SELECT new_values INTO j FROM platform.change_log WHERE table_name = 'payments.saved_payment_methods' AND operation = 'INSERT';
  IF j->>'token_enc' <> '[redacted]' OR j->>'last4' <> '4242' THEN RAISE EXCEPTION 'P08 FAIL redaction %', j; END IF;
  RAISE NOTICE 'PASS P08 the same person as both payout approvers is refused; card token redacted in change_log';
END $$;

-- P09 two commission rates cannot cover the same period (needs btree_gist)
DO $$ BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'commission_rules_no_overlap_excl') THEN
    RAISE NOTICE 'SKIP P09 commission overlap rule: btree_gist not installed on this server';
    RETURN;
  END IF;
  INSERT INTO payments.commission_rules (service_type, rate_bps, effective_during)
  VALUES ('SEAT_BOOKING', 1500, tstzrange('2026-01-01 00:00:00+00', NULL));
  BEGIN
    INSERT INTO payments.commission_rules (service_type, rate_bps, effective_during)
    VALUES ('SEAT_BOOKING', 1200, tstzrange('2026-06-01 00:00:00+00', NULL));
    RAISE EXCEPTION 'P09 FAIL overlapping commission accepted';
  EXCEPTION WHEN exclusion_violation THEN RAISE NOTICE 'PASS P09 two commission rates for the same service and period refused';
  END;
END $$;

RESET ROLE;
