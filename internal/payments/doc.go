// Package payments is the Payments & Wallet service: wallet balances, the
// double-entry ledger with escrow, card and PayHere payments, refunds, driver
// earnings, commission, settlements, payouts and daily reconciliation.
//
// Database: its own PostgreSQL database (ledger and payments schemas), reached
// only with the msr_payments_app role. No other service has credentials for
// it.
//
// API: msr.payments.v1 over connect-go (gRPC-compatible), private ingress
// only. The Core API calls it; apps never do. It publishes payment events to
// Pub/Sub through its outbox.
//
// Locally (CARD_PROVIDER=fake) it also serves a test checkout page with "Pay" and "Fail" and the
// signed webhook it posts to, the same path the real provider's notifications will take.
//
// Rules: money is bigint cents plus a currency code. Every state change takes
// an idempotency key. Ledger entries are append-only; a mistake is corrected
// with a reversing transaction. This package must not import any Core API
// module or another service.
package payments
