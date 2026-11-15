-- payments database · platform ledger accounts every environment needs

-- One of each platform account. Escrow may never go negative: if it would,
-- something was released twice, and the database refuses it.
INSERT INTO ledger.accounts (account_type, normal_side, allow_negative) VALUES
    ('BOOKING_ESCROW',   'CREDIT', false),
    ('PLATFORM_REVENUE', 'CREDIT', true),
    ('PLATFORM_BANK',    'DEBIT',  true),
    ('PAYHERE_CLEARING', 'DEBIT',  true),
    ('PAYOUT_CLEARING',  'CREDIT', true),
    ('PROVIDER_FEES',    'DEBIT',  true),
    ('PROMO_EXPENSE',    'DEBIT',  true);
