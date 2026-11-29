// Package wallet is the Core API module for the money screens: the wallet and its top-ups
// (/v1/me/wallet/*), and the driver's earnings, payout bank account and payouts
// (/v1/driver/earnings, /v1/driver/payout-account, /v1/driver/payouts).
//
// It owns no tables. Money lives only in the Payments service's database (ADR 0002), so every
// endpoint calls Payments over connect-go with the caller's id from the session, and turns the
// service's errors into the API's problems. If Payments is down, these endpoints answer 503 and
// nothing is charged; retries with the same Idempotency-Key are safe end to end.
package wallet
