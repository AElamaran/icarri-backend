-- payments database · ledger: accounts, balances, journal

-- =============================================================================
-- ledger
-- =============================================================================

CREATE TABLE ledger.accounts (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    account_type         text        NOT NULL,
    owner_user_id        uuid,                                    -- ref: identity.users (core DB); null for platform accounts
    currency             char(3)     NOT NULL DEFAULT 'LKR',
    normal_side          text        NOT NULL,                    -- side that increases the balance
    allow_negative       boolean     NOT NULL DEFAULT false,      -- wallets can never go below zero
    status               text        NOT NULL DEFAULT 'ACTIVE',
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT accounts_type_chk CHECK (account_type IN (
        'CUSTOMER_WALLET',              -- money a customer holds with us (liability)
        'DRIVER_EARNINGS',              -- money we owe a driver (liability)
        'CASH_RECEIVABLE_FROM_DRIVER',  -- commission a driver owes us on cash rides (asset)
        'PARTNER_PAYABLE',              -- phase 3 vouchers
        'BOOKING_ESCROW',               -- paid for, trip not completed yet (liability)
        'PLATFORM_REVENUE',             -- commission income
        'PLATFORM_BANK',                -- our bank account (asset)
        'PAYHERE_CLEARING',             -- card money collected, not yet settled by PayHere (asset)
        'PAYOUT_CLEARING',              -- payouts sent to banks, not yet confirmed (liability)
        'PROVIDER_FEES',                -- PayHere / bank fees (expense)
        'PROMO_EXPENSE')),              -- loyalty rewards and discounts we fund (expense)
    CONSTRAINT accounts_owner_chk CHECK (
        (account_type IN ('CUSTOMER_WALLET', 'DRIVER_EARNINGS', 'CASH_RECEIVABLE_FROM_DRIVER', 'PARTNER_PAYABLE')) = (owner_user_id IS NOT NULL)),
    CONSTRAINT accounts_side_chk CHECK (normal_side IN ('DEBIT', 'CREDIT')),
    CONSTRAINT accounts_status_chk CHECK (status IN ('ACTIVE', 'FROZEN', 'CLOSED')),
    CONSTRAINT accounts_currency_chk CHECK (currency ~ '^[A-Z]{3}$'),
    CONSTRAINT accounts_owner_type_key UNIQUE NULLS NOT DISTINCT (account_type, owner_user_id, currency) -- also serves "my wallet" lookups
);
COMMENT ON TABLE ledger.accounts IS 'Ledger accounts: one wallet per customer, one earnings account per driver, and one of each platform account.';

CREATE TABLE ledger.account_balances (
    account_id           uuid        PRIMARY KEY REFERENCES ledger.accounts (id),
    balance_cents        bigint      NOT NULL DEFAULT 0,
    last_entry_id        bigint,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    version              bigint      NOT NULL DEFAULT 0
);
COMMENT ON TABLE ledger.account_balances IS 'Running balance per account, updated by trigger in the same transaction as each entry. Wallet balance on Home is one primary-key read; overdraft is blocked by the database. Rebuilt from entries and compared nightly.';

CREATE TABLE ledger.journal_transactions (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    txn_type             text        NOT NULL,
    reference_type       text        NOT NULL,                    -- BOOKING, PAYMENT_INTENT, REFUND, PAYOUT, SETTLEMENT, REWARD
    reference_id         uuid        NOT NULL,
    idempotency_key      text        NOT NULL UNIQUE,             -- e.g. "booking:<id>:capture" — a retry cannot post twice
    reverses_txn_id      uuid        UNIQUE REFERENCES ledger.journal_transactions (id), -- a transaction is reversed at most once
    memo                 text,
    posted_by_service    text        NOT NULL,                    -- payments-api, settlement-job, reconciliation-job…
    trace_id             text        DEFAULT nullif(current_setting('app.trace_id', true), ''),
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid        DEFAULT platform.current_actor(), -- staff user for manual adjustments; null for automatic posts
    CONSTRAINT journal_transactions_type_chk CHECK (txn_type IN (
        'WALLET_TOPUP', 'BOOKING_CHARGE', 'BOOKING_RELEASE', 'COMMISSION', 'CASH_COMMISSION_DUE', 'REFUND',
        'PAYOUT', 'PAYOUT_SETTLED', 'SETTLEMENT_NETTING', 'PROVIDER_SETTLEMENT', 'REWARD', 'REVERSAL', 'ADJUSTMENT')),
    CONSTRAINT journal_transactions_adjustment_chk CHECK (txn_type <> 'ADJUSTMENT' OR (created_by IS NOT NULL AND memo IS NOT NULL))
);
COMMENT ON TABLE ledger.journal_transactions IS 'One business money movement (top-up, charge, commission, refund, payout). Append-only. Manual adjustments need a named staff user and a memo.';
CREATE INDEX journal_transactions_reference_idx ON ledger.journal_transactions (reference_type, reference_id); -- "all money movements for booking X"
CREATE INDEX journal_transactions_created_brin ON ledger.journal_transactions USING brin (created_at);         -- daily reconciliation, finance reports

CREATE TABLE ledger.journal_entries (
    id                   bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    txn_id               uuid        NOT NULL REFERENCES ledger.journal_transactions (id),
    account_id           uuid        NOT NULL REFERENCES ledger.accounts (id),
    side                 text        NOT NULL,
    amount_cents         bigint      NOT NULL,
    currency             char(3)     NOT NULL,
    created_at           timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT journal_entries_side_chk CHECK (side IN ('DEBIT', 'CREDIT')),
    CONSTRAINT journal_entries_amount_chk CHECK (amount_cents > 0)
);
COMMENT ON TABLE ledger.journal_entries IS 'Debit/credit lines. Debits = credits per transaction (checked at commit). Append-only.';
CREATE INDEX journal_entries_txn_idx ON ledger.journal_entries (txn_id);
CREATE INDEX journal_entries_account_idx ON ledger.journal_entries (account_id, id DESC);   -- wallet statement, cursor-paginated by id

-- Triggers ------------------------------------------------------------------

CREATE FUNCTION ledger.apply_entry() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
DECLARE
    acct        ledger.accounts%ROWTYPE;
    delta       bigint;
    new_balance bigint;
BEGIN
    SELECT * INTO acct FROM ledger.accounts WHERE id = NEW.account_id;
    IF acct.currency <> NEW.currency THEN
        RAISE EXCEPTION 'entry currency % does not match account % (%)', NEW.currency, acct.id, acct.currency;
    END IF;
    IF acct.status = 'CLOSED' THEN
        RAISE EXCEPTION 'account % is closed', acct.id;
    END IF;
    delta := CASE WHEN NEW.side = acct.normal_side THEN NEW.amount_cents ELSE -NEW.amount_cents END;
    UPDATE ledger.account_balances
       SET balance_cents = balance_cents + delta,
           last_entry_id = NEW.id,
           updated_at = now(),
           version = version + 1
     WHERE account_id = NEW.account_id
    RETURNING balance_cents INTO new_balance;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'account % has no balance row', NEW.account_id;
    END IF;
    IF new_balance < 0 AND NOT acct.allow_negative THEN
        RAISE EXCEPTION 'insufficient funds on account %', NEW.account_id USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER apply_entry AFTER INSERT ON ledger.journal_entries
    FOR EACH ROW EXECUTE FUNCTION ledger.apply_entry();

CREATE FUNCTION ledger.check_txn_balanced() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    debits     bigint;
    credits    bigint;
    entries    integer;
    currencies integer;
BEGIN
    SELECT coalesce(sum(amount_cents) FILTER (WHERE side = 'DEBIT'), 0),
           coalesce(sum(amount_cents) FILTER (WHERE side = 'CREDIT'), 0),
           count(*),
           count(DISTINCT currency)
      INTO debits, credits, entries, currencies
      FROM ledger.journal_entries
     WHERE txn_id = NEW.txn_id;
    IF entries < 2 OR currencies <> 1 OR debits <> credits THEN
        RAISE EXCEPTION 'journal transaction % is unbalanced (debits %, credits %, entries %, currencies %)',
            NEW.txn_id, debits, credits, entries, currencies;
    END IF;
    RETURN NULL;
END $$;

CREATE CONSTRAINT TRIGGER check_txn_balanced AFTER INSERT ON ledger.journal_entries
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION ledger.check_txn_balanced();

CREATE FUNCTION ledger.create_balance_row() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    INSERT INTO ledger.account_balances (account_id) VALUES (NEW.id);
    RETURN NEW;
END $$;

CREATE TRIGGER create_balance_row AFTER INSERT ON ledger.accounts
    FOR EACH ROW EXECUTE FUNCTION ledger.create_balance_row();

CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON ledger.accounts FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();

CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON ledger.accounts FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');

CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON ledger.journal_entries FOR EACH ROW EXECUTE FUNCTION platform.forbid_change();

CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON ledger.journal_transactions FOR EACH ROW EXECUTE FUNCTION platform.forbid_change();
