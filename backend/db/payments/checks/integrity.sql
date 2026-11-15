-- =============================================================================
-- PAYMENTS database — nightly integrity checks. Healthy = no rows.
-- Any row pages the finance on-call (money checks are never "warnings").
-- =============================================================================

-- P01 · running balance differs from the sum of its entries
SELECT 'P01_balance_drift' AS check_name, a.id, a.account_type, a.owner_user_id, b.balance_cents,
       coalesce(sum(CASE WHEN e.side = a.normal_side THEN e.amount_cents ELSE -e.amount_cents END), 0) AS expected
  FROM ledger.accounts a
  JOIN ledger.account_balances b ON b.account_id = a.id
  LEFT JOIN ledger.journal_entries e ON e.account_id = a.id
 GROUP BY a.id, b.balance_cents
HAVING b.balance_cents <> coalesce(sum(CASE WHEN e.side = a.normal_side THEN e.amount_cents ELSE -e.amount_cents END), 0);

-- P02 · unbalanced journal transactions (the commit trigger should make this impossible)
SELECT 'P02_unbalanced_transaction' AS check_name, t.id, t.txn_type,
       sum(e.amount_cents) FILTER (WHERE e.side = 'DEBIT')  AS debits,
       sum(e.amount_cents) FILTER (WHERE e.side = 'CREDIT') AS credits
  FROM ledger.journal_transactions t
  LEFT JOIN ledger.journal_entries e ON e.txn_id = t.id
 GROUP BY t.id
HAVING count(e.id) < 2
    OR coalesce(sum(e.amount_cents) FILTER (WHERE e.side = 'DEBIT'), 0)
    <> coalesce(sum(e.amount_cents) FILTER (WHERE e.side = 'CREDIT'), 0);

-- P03 · negative balance on an account that may not go negative
SELECT 'P03_negative_balance' AS check_name, a.id, a.account_type, b.balance_cents
  FROM ledger.accounts a
  JOIN ledger.account_balances b ON b.account_id = a.id
 WHERE NOT a.allow_negative AND b.balance_cents < 0;

-- P04 · successful payments with no ledger posting
SELECT 'P04_succeeded_without_ledger' AS check_name, id, intent_ref, method, amount_cents
  FROM payments.payment_intents
 WHERE status = 'SUCCEEDED' AND method IN ('WALLET', 'CARD') AND ledger_txn_id IS NULL;

-- P05 · payments stuck in flight for 30 minutes
SELECT 'P05_stuck_payment' AS check_name, id, intent_ref, status, updated_at
  FROM payments.payment_intents
 WHERE status IN ('PROCESSING', 'REQUIRES_ACTION') AND updated_at < now() - interval '30 minutes';

-- P06 · open settlement totals differ from their earning items
SELECT 'P06_settlement_totals_drift' AS check_name, s.id, s.driver_user_id, s.period_start,
       s.commission_cents, coalesce(sum(i.commission_cents), 0) AS expected_commission
  FROM payments.settlements s
  LEFT JOIN payments.earning_items i ON i.settlement_id = s.id
 WHERE s.status IN ('OPEN', 'CALCULATED')
 GROUP BY s.id
HAVING s.commission_cents <> coalesce(sum(i.commission_cents), 0)
    OR s.online_gross_cents <> coalesce(sum(i.gross_cents) FILTER (WHERE i.collection_method = 'ONLINE'), 0)
    OR s.cash_gross_cents   <> coalesce(sum(i.gross_cents) FILTER (WHERE i.collection_method = 'CASH'), 0);

-- P07 · reconciliation exceptions open for more than 24 h (reliability target)
SELECT 'P07_unreconciled_over_24h' AS check_name, id, kind, expected_cents, actual_cents, created_at
  FROM payments.reconciliation_exceptions
 WHERE status = 'OPEN' AND created_at < now() - interval '24 hours';

-- P08 · large payouts approved by only one person (threshold: Rs. 100,000)
SELECT 'P08_large_payout_single_approval' AS check_name, id, payout_ref, amount_cents, approved_by_user_id
  FROM payments.payouts
 WHERE amount_cents >= 10000000
   AND status IN ('APPROVED', 'SENT', 'PAID')
   AND second_approver_user_id IS NULL;

-- P09 · rows landing in the DEFAULT change-log partition
SELECT 'P09_default_partition_rows' AS check_name, count(*) AS row_count
  FROM platform.change_log_default
HAVING count(*) > 0;
