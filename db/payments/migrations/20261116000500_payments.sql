-- payments database · payments: charges, refunds, earnings, payouts

-- =============================================================================
-- payments
-- =============================================================================

CREATE TABLE payments.saved_payment_methods (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id              uuid        NOT NULL,                    -- ref: identity.users
    provider             text        NOT NULL DEFAULT 'PAYHERE',
    token_enc            bytea       NOT NULL,                    -- PayHere card token, encrypted; never a card number
    brand                text        NOT NULL,
    last4                char(4)     NOT NULL,
    exp_month            smallint    NOT NULL,
    exp_year             smallint    NOT NULL,
    is_default           boolean     NOT NULL DEFAULT false,
    status               text        NOT NULL DEFAULT 'ACTIVE',
    removed_at           timestamptz,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT saved_payment_methods_provider_chk CHECK (provider IN ('PAYHERE')),
    CONSTRAINT saved_payment_methods_brand_chk CHECK (brand IN ('VISA', 'MASTERCARD', 'AMEX', 'OTHER')),
    CONSTRAINT saved_payment_methods_last4_chk CHECK (last4 ~ '^[0-9]{4}$'),
    CONSTRAINT saved_payment_methods_exp_chk CHECK (exp_month BETWEEN 1 AND 12 AND exp_year BETWEEN 2020 AND 2100),
    CONSTRAINT saved_payment_methods_status_chk CHECK (status IN ('ACTIVE', 'EXPIRED', 'REMOVED')),
    CONSTRAINT saved_payment_methods_removed_chk CHECK ((status = 'REMOVED') = (removed_at IS NOT NULL))
);
COMMENT ON TABLE payments.saved_payment_methods IS 'Profile → Payment Methods: tokenised cards (brand, last 4, expiry).';
CREATE INDEX saved_payment_methods_user_idx ON payments.saved_payment_methods (user_id) WHERE status = 'ACTIVE'; -- Payment Methods screen
CREATE UNIQUE INDEX saved_payment_methods_default_key ON payments.saved_payment_methods (user_id) WHERE is_default AND status = 'ACTIVE';

CREATE TABLE payments.payment_intents (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    intent_ref           text        NOT NULL UNIQUE,             -- PI-… shown on receipts
    purpose              text        NOT NULL,
    payer_user_id        uuid        NOT NULL,                    -- ref: identity.users
    payee_user_id        uuid,                                    -- ref: identity.users (driver)
    reference_type       text        NOT NULL,                    -- BOOKING, WALLET
    reference_id         uuid        NOT NULL,                    -- ref: trips.bookings (core DB) or the wallet account
    amount_cents         bigint      NOT NULL,
    currency             char(3)     NOT NULL DEFAULT 'LKR',
    method               text        NOT NULL,
    status               text        NOT NULL DEFAULT 'CREATED',
    provider             text,                                    -- PAYHERE for CARD
    provider_order_id    text        UNIQUE,                      -- webhook and reconciliation lookup
    provider_payment_id  text,
    saved_method_id      uuid        REFERENCES payments.saved_payment_methods (id),
    ledger_txn_id        uuid        REFERENCES ledger.journal_transactions (id),
    idempotency_key      text        NOT NULL,
    failure_code         text,
    failure_message      text,
    expires_at           timestamptz,                             -- matches the 10-minute seat hold
    succeeded_at         timestamptz,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT payment_intents_purpose_chk CHECK (purpose IN ('BOOKING', 'WALLET_TOPUP')),
    CONSTRAINT payment_intents_method_chk CHECK (method IN ('WALLET', 'CARD', 'CASH', 'BANK_TRANSFER')),
    CONSTRAINT payment_intents_status_chk CHECK (status IN ('CREATED', 'REQUIRES_ACTION', 'PROCESSING', 'SUCCEEDED', 'FAILED', 'CANCELLED', 'EXPIRED')),
    CONSTRAINT payment_intents_provider_chk CHECK ((method = 'CARD') = (provider IS NOT NULL)),
    CONSTRAINT payment_intents_topup_chk CHECK (purpose <> 'WALLET_TOPUP' OR method = 'CARD'),
    CONSTRAINT payment_intents_amount_chk CHECK (amount_cents > 0),
    CONSTRAINT payment_intents_success_chk CHECK ((status = 'SUCCEEDED') = (succeeded_at IS NOT NULL)),
    CONSTRAINT payment_intents_idempotency_key UNIQUE (payer_user_id, idempotency_key)
);
COMMENT ON TABLE payments.payment_intents IS 'One attempt to collect money for a booking or a wallet top-up, by wallet, card (PayHere), cash or bank transfer.';
-- At most one live or successful charge per booking: a double tap can never charge twice.
CREATE UNIQUE INDEX payment_intents_one_live_key ON payments.payment_intents (reference_type, reference_id)
    WHERE purpose = 'BOOKING' AND status IN ('CREATED', 'REQUIRES_ACTION', 'PROCESSING', 'SUCCEEDED');
CREATE INDEX payment_intents_payer_idx ON payments.payment_intents (payer_user_id, created_at DESC, id DESC); -- payment history, cursor pagination
CREATE INDEX payment_intents_expiry_idx ON payments.payment_intents (expires_at) WHERE status IN ('CREATED', 'REQUIRES_ACTION'); -- job: expire abandoned checkouts
CREATE INDEX payment_intents_card_success_idx ON payments.payment_intents (succeeded_at) WHERE method = 'CARD' AND status = 'SUCCEEDED'; -- daily reconciliation window

CREATE TABLE payments.payment_intent_status_history (
    id                   bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    payment_intent_id    uuid        NOT NULL REFERENCES payments.payment_intents (id),
    from_status          text,
    to_status            text        NOT NULL,
    actor_kind           text        NOT NULL,
    actor_user_id        uuid,                                    -- ref: identity.users
    reason               text,
    trace_id             text,
    occurred_at          timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT payment_intent_status_history_actor_chk CHECK (actor_kind IN ('CUSTOMER', 'DRIVER', 'STAFF', 'SYSTEM'))
);
COMMENT ON TABLE payments.payment_intent_status_history IS 'Append-only payment timeline (created → requires action → succeeded / failed), written by trigger. Kept 7 years.';
CREATE INDEX payment_intent_status_history_intent_idx ON payments.payment_intent_status_history (payment_intent_id, occurred_at);

CREATE TABLE payments.provider_events (
    id                   bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    provider             text        NOT NULL,
    provider_event_key   text        NOT NULL,                    -- payment_id + status_code from the PayHere notify call
    payment_intent_id    uuid        REFERENCES payments.payment_intents (id),
    signature_valid      boolean     NOT NULL,                    -- md5sig verified with the merchant secret
    payload              jsonb       NOT NULL,                    -- raw notification, card fields stripped
    processed_at         timestamptz,
    processing_error     text,
    trace_id             text,
    created_at           timestamptz NOT NULL DEFAULT now(),      -- received at
    CONSTRAINT provider_events_key UNIQUE (provider, provider_event_key)
);
COMMENT ON TABLE payments.provider_events IS 'Every PayHere webhook, signature-checked and deduplicated before it can change a payment.';
CREATE INDEX provider_events_intent_idx ON payments.provider_events (payment_intent_id) WHERE payment_intent_id IS NOT NULL; -- support: webhooks for one payment
CREATE INDEX provider_events_pending_idx ON payments.provider_events (created_at) WHERE processed_at IS NULL;              -- retry worker

CREATE TABLE payments.refunds (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    payment_intent_id    uuid        NOT NULL REFERENCES payments.payment_intents (id),
    amount_cents         bigint      NOT NULL,
    destination          text        NOT NULL,
    reason_code          text        NOT NULL,                    -- DRIVER_CANCELLED, CUSTOMER_CANCELLED_IN_WINDOW, ADMIN…
    status               text        NOT NULL DEFAULT 'REQUESTED',
    provider_refund_id   text,
    ledger_txn_id        uuid        REFERENCES ledger.journal_transactions (id),
    idempotency_key      text        NOT NULL UNIQUE,
    completed_at         timestamptz,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,                                    -- null = automatic refund
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT refunds_amount_chk CHECK (amount_cents > 0),
    CONSTRAINT refunds_destination_chk CHECK (destination IN ('ORIGINAL_METHOD', 'WALLET')),
    CONSTRAINT refunds_status_chk CHECK (status IN ('REQUESTED', 'PROCESSING', 'SUCCEEDED', 'FAILED'))
);
COMMENT ON TABLE payments.refunds IS 'Full or partial refunds of a payment, to the wallet or back to the card.';
CREATE INDEX refunds_intent_idx ON payments.refunds (payment_intent_id);

CREATE TABLE payments.payout_accounts (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id              uuid        NOT NULL,                    -- ref: identity.users (driver)
    bank_code            text        NOT NULL,                    -- CBSL bank code
    branch_code          text        NOT NULL,
    account_holder_name  text        NOT NULL,
    account_number_enc   bytea       NOT NULL,
    account_number_bidx  bytea       NOT NULL,
    account_number_hint  text        NOT NULL,                    -- ••••1234
    status               text        NOT NULL DEFAULT 'PENDING_VERIFICATION',
    is_default           boolean     NOT NULL DEFAULT false,
    verified_at          timestamptz,
    verified_by_user_id  uuid,                                    -- ref: identity.users (finance)
    payouts_allowed_after timestamptz NOT NULL DEFAULT now() + interval '48 hours', -- cool-down after any change
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT payout_accounts_status_chk CHECK (status IN ('PENDING_VERIFICATION', 'VERIFIED', 'DISABLED')),
    CONSTRAINT payout_accounts_verified_chk CHECK (status <> 'VERIFIED' OR verified_at IS NOT NULL),
    CONSTRAINT payout_accounts_number_key UNIQUE (user_id, account_number_bidx) -- also serves "my bank accounts"
);
COMMENT ON TABLE payments.payout_accounts IS 'Driver bank accounts for payouts. A 48-hour cool-down after any change blunts account-takeover fraud.';
CREATE UNIQUE INDEX payout_accounts_default_key ON payments.payout_accounts (user_id) WHERE is_default AND status <> 'DISABLED';

CREATE TABLE payments.commission_rules (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    service_type         text        NOT NULL,
    vehicle_type_code    text,                                    -- null = all vehicle types
    rate_bps             integer     NOT NULL,                    -- 1500 = 15.00 %
    effective_during     tstzrange   NOT NULL,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,                                    -- ref: identity.users (finance)
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT commission_rules_service_chk CHECK (service_type IN ('SEAT_BOOKING', 'ON_DEMAND_RIDE', 'PARCEL')),
    CONSTRAINT commission_rules_rate_chk CHECK (rate_bps BETWEEN 0 AND 10000),
    -- The GiST index behind this constraint also answers "which rate applies now?"
    CONSTRAINT commission_rules_no_overlap_excl EXCLUDE USING gist (
        service_type WITH =, (coalesce(vehicle_type_code, '*')) WITH =, effective_during WITH &&
    )
);
COMMENT ON TABLE payments.commission_rules IS 'Platform commission by service and vehicle type over time. Changing the rate closes the old range and adds a row; history is never rewritten.';

CREATE TABLE payments.settlements (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    driver_user_id       uuid        NOT NULL,                    -- ref: identity.users
    period_start         date        NOT NULL,                    -- Monday
    period_end           date        NOT NULL,                    -- following Monday (exclusive)
    online_gross_cents   bigint      NOT NULL DEFAULT 0,
    cash_gross_cents     bigint      NOT NULL DEFAULT 0,
    commission_cents     bigint      NOT NULL DEFAULT 0,
    cash_commission_due_cents bigint NOT NULL DEFAULT 0,
    adjustments_cents    bigint      NOT NULL DEFAULT 0,
    net_payable_cents    bigint      NOT NULL DEFAULT 0,          -- negative = driver owes the platform → invoice
    ride_count           integer     NOT NULL DEFAULT 0,
    parcel_count         integer     NOT NULL DEFAULT 0,
    status               text        NOT NULL DEFAULT 'OPEN',
    calculated_at        timestamptz,
    closed_at            timestamptz,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT settlements_period_key UNIQUE (driver_user_id, period_start), -- also serves "this week" lookup
    CONSTRAINT settlements_period_chk CHECK (period_end > period_start),
    CONSTRAINT settlements_status_chk CHECK (status IN ('OPEN', 'CALCULATED', 'PAYOUT_CREATED', 'INVOICED', 'CLOSED')),
    CONSTRAINT settlements_amounts_chk CHECK (online_gross_cents >= 0 AND cash_gross_cents >= 0 AND commission_cents >= 0 AND cash_commission_due_cents >= 0 AND ride_count >= 0 AND parcel_count >= 0)
);
COMMENT ON TABLE payments.settlements IS 'Weekly driver settlement. While OPEN its totals are kept up to date in the same transaction as each earning item, so the Earnings screen header is one row read, never a SUM over trips.';

CREATE TABLE payments.earning_items (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    driver_user_id       uuid        NOT NULL,                    -- ref: identity.users
    booking_id           uuid        NOT NULL UNIQUE,             -- ref: trips.bookings (core DB)
    service_type         text        NOT NULL,
    collection_method    text        NOT NULL,
    route_label          text        NOT NULL,                    -- snapshot: "Colombo → Kandy" (earnings list needs no core lookup)
    gross_cents          bigint      NOT NULL,
    commission_rule_id   uuid        NOT NULL REFERENCES payments.commission_rules (id),
    commission_bps       integer     NOT NULL,                    -- snapshot of the rule applied
    commission_cents     bigint      NOT NULL,
    net_cents            bigint      NOT NULL,
    earned_at            timestamptz NOT NULL,
    settlement_id        uuid        NOT NULL REFERENCES payments.settlements (id),
    ledger_txn_id        uuid        REFERENCES ledger.journal_transactions (id),
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT earning_items_service_chk CHECK (service_type IN ('SEAT_BOOKING', 'ON_DEMAND_RIDE', 'PARCEL')),
    CONSTRAINT earning_items_collection_chk CHECK (collection_method IN ('ONLINE', 'CASH')),
    CONSTRAINT earning_items_math_chk CHECK (gross_cents >= 0 AND commission_cents >= 0 AND net_cents = gross_cents - commission_cents)
);
COMMENT ON TABLE payments.earning_items IS 'Profile → Driver Earnings → "This Week''s Trips": one line per completed booking with gross, commission and net.';
CREATE INDEX earning_items_driver_idx ON payments.earning_items (driver_user_id, earned_at DESC, id DESC); -- earnings list, cursor pagination
CREATE INDEX earning_items_settlement_idx ON payments.earning_items (settlement_id);                       -- settlement detail, weekly netting job

CREATE TABLE payments.payouts (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    payout_ref           text        NOT NULL UNIQUE,
    driver_user_id       uuid        NOT NULL,                    -- ref: identity.users
    settlement_id        uuid        REFERENCES payments.settlements (id), -- null for an early payout request
    payout_account_id    uuid        NOT NULL REFERENCES payments.payout_accounts (id),
    kind                 text        NOT NULL,
    amount_cents         bigint      NOT NULL,
    status               text        NOT NULL DEFAULT 'REQUESTED',
    approved_by_user_id  uuid,                                    -- ref: identity.users (finance)
    approved_at          timestamptz,
    second_approver_user_id uuid,                                 -- required above the threshold (two-person rule)
    second_approved_at   timestamptz,
    sent_at              timestamptz,
    paid_at              timestamptz,
    bank_reference       text,
    failure_reason       text,
    ledger_txn_id        uuid        REFERENCES ledger.journal_transactions (id),
    idempotency_key      text        NOT NULL UNIQUE,
    created_at           timestamptz NOT NULL DEFAULT now(),      -- requested at
    created_by           uuid,                                    -- the driver, or null for the weekly job
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT payouts_kind_chk CHECK (kind IN ('WEEKLY', 'EARLY')),
    CONSTRAINT payouts_settlement_chk CHECK ((kind = 'WEEKLY') = (settlement_id IS NOT NULL)),
    CONSTRAINT payouts_amount_chk CHECK (amount_cents > 0),
    CONSTRAINT payouts_status_chk CHECK (status IN ('REQUESTED', 'PENDING_APPROVAL', 'APPROVED', 'SENT', 'PAID', 'FAILED', 'CANCELLED')),
    CONSTRAINT payouts_two_person_chk CHECK (second_approver_user_id IS NULL OR second_approver_user_id <> approved_by_user_id),
    CONSTRAINT payouts_approved_chk CHECK (status NOT IN ('APPROVED', 'SENT', 'PAID') OR approved_at IS NOT NULL)
);
COMMENT ON TABLE payments.payouts IS 'Money sent to a driver''s bank: the weekly settlement or an early payout request, approved by finance.';
CREATE INDEX payouts_driver_idx ON payments.payouts (driver_user_id, created_at DESC, id DESC);   -- driver payout history
CREATE INDEX payouts_approval_queue_idx ON payments.payouts (created_at) WHERE status = 'PENDING_APPROVAL'; -- finance work queue
CREATE UNIQUE INDEX payouts_one_per_settlement_key ON payments.payouts (settlement_id)
    WHERE settlement_id IS NOT NULL AND status NOT IN ('FAILED', 'CANCELLED');                  -- a week is never paid out twice

CREATE TABLE payments.payout_status_history (
    id                   bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    payout_id            uuid        NOT NULL REFERENCES payments.payouts (id),
    from_status          text,
    to_status            text        NOT NULL,
    actor_kind           text        NOT NULL,
    actor_user_id        uuid,                                    -- ref: identity.users
    reason               text,
    trace_id             text,
    occurred_at          timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT payout_status_history_actor_chk CHECK (actor_kind IN ('CUSTOMER', 'DRIVER', 'STAFF', 'SYSTEM'))
);
COMMENT ON TABLE payments.payout_status_history IS 'Append-only payout timeline (requested → approved → sent → paid), written by trigger. Kept 7 years.';
CREATE INDEX payout_status_history_payout_idx ON payments.payout_status_history (payout_id, occurred_at);

CREATE TABLE payments.reconciliation_runs (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    provider             text        NOT NULL,
    business_date        date        NOT NULL,
    status               text        NOT NULL DEFAULT 'RUNNING',
    matched_count        integer     NOT NULL DEFAULT 0,
    exception_count      integer     NOT NULL DEFAULT 0,
    finished_at          timestamptz,
    created_at           timestamptz NOT NULL DEFAULT now(),      -- started at
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT reconciliation_runs_status_chk CHECK (status IN ('RUNNING', 'MATCHED', 'EXCEPTIONS', 'FAILED')),
    CONSTRAINT reconciliation_runs_day_key UNIQUE (provider, business_date)
);
COMMENT ON TABLE payments.reconciliation_runs IS 'Daily comparison of the ledger with the PayHere settlement report.';

CREATE TABLE payments.reconciliation_exceptions (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id               uuid        NOT NULL REFERENCES payments.reconciliation_runs (id),
    payment_intent_id    uuid        REFERENCES payments.payment_intents (id),
    provider_reference   text,
    kind                 text        NOT NULL,
    expected_cents       bigint,
    actual_cents         bigint,
    status               text        NOT NULL DEFAULT 'OPEN',
    resolved_by_user_id  uuid,                                    -- ref: identity.users (finance)
    resolved_at          timestamptz,
    notes                text,
    created_at           timestamptz NOT NULL DEFAULT now(),
    created_by           uuid,
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           uuid,
    version              integer     NOT NULL DEFAULT 1,
    CONSTRAINT reconciliation_exceptions_kind_chk CHECK (kind IN ('MISSING_IN_LEDGER', 'MISSING_AT_PROVIDER', 'AMOUNT_MISMATCH', 'STATUS_MISMATCH')),
    CONSTRAINT reconciliation_exceptions_status_chk CHECK (status IN ('OPEN', 'RESOLVED', 'WRITTEN_OFF'))
);
COMMENT ON TABLE payments.reconciliation_exceptions IS 'Each mismatch found by reconciliation, worked by finance until resolved. Target: none open after 24 h.';
CREATE INDEX reconciliation_exceptions_open_idx ON payments.reconciliation_exceptions (created_at) WHERE status = 'OPEN'; -- finance work queue, 24 h alert

-- Triggers ------------------------------------------------------------------

CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON payments.saved_payment_methods FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();

CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON payments.payment_intents FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();

CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON payments.refunds FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();

CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON payments.payout_accounts FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();

CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON payments.commission_rules FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();

CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON payments.settlements FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();

CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON payments.earning_items FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();

CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON payments.payouts FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();

CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON payments.reconciliation_runs FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();

CREATE TRIGGER stamp_row BEFORE INSERT OR UPDATE ON payments.reconciliation_exceptions FOR EACH ROW EXECUTE FUNCTION platform.stamp_row();

CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON payments.saved_payment_methods FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');

CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON payments.payment_intents FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');

CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON payments.refunds FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');

CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON payments.payout_accounts FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');

CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON payments.commission_rules FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');

CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON payments.settlements FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');

CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON payments.payouts FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');

CREATE TRIGGER capture_change AFTER INSERT OR UPDATE OR DELETE ON payments.reconciliation_exceptions FOR EACH ROW EXECUTE FUNCTION platform.capture_change('id');

CREATE TRIGGER log_status AFTER INSERT OR UPDATE OF status ON payments.payment_intents
    FOR EACH ROW EXECUTE FUNCTION platform.log_status_change('payments.payment_intent_status_history', 'payment_intent_id');

CREATE TRIGGER log_status AFTER INSERT OR UPDATE OF status ON payments.payouts
    FOR EACH ROW EXECUTE FUNCTION platform.log_status_change('payments.payout_status_history', 'payout_id');

CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON payments.payment_intent_status_history FOR EACH ROW EXECUTE FUNCTION platform.forbid_change();

CREATE TRIGGER append_only BEFORE UPDATE OR DELETE ON payments.payout_status_history FOR EACH ROW EXECUTE FUNCTION platform.forbid_change();
