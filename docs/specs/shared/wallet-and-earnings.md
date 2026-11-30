# PAY: Wallet, paying for rides, driver earnings and payouts

- **Status:** Built in part. Wallet, top-ups (fake card provider), paying for bookings, earnings,
  payout account, early payout requests and finance approval (PAY-09, through the admin API) are
  served, and the `payouts.weekly` job ([JOBS](background-jobs.md)) turns each ended week into a
  payout request for finance.
- **Area:** shared (wallet), customer (paying), driver (earnings)
- **Prototype screens:** Profile → Wallet & Payments; Payment; Driver Earnings
- **Modules:** payments (Payments service, own database), called by the Core API

## Goal

Customers keep money in a wallet and pay for rides by wallet, cash or bank transfer. Drivers see
their weekly earnings after commission and get paid to their bank. Every rupee is in the double-entry
ledger, so the books always balance.

## Endpoints (all served by the Core API, which calls the Payments service)

| Method | Path | Purpose |
|---|---|---|
| GET | /v1/me/wallet | Balance |
| GET | /v1/me/wallet/transactions | Wallet history, paged |
| POST | /v1/me/wallet/top-ups | Start a top-up (card checkout) |
| GET | /v1/me/wallet/top-ups/{topUpId} | Top-up status |
| POST | /v1/customer/bookings/{bookingId}/pay | Pay for a ride ([BOOK](../customer/find-and-book.md)) |
| GET | /v1/driver/earnings?week= | Earnings for an ISO week (default: this week) |
| GET / PUT | /v1/driver/payout-account | My bank account for payouts |
| GET / POST | /v1/driver/payouts | Payout history / request an early payout |

## Rules

- **Money** is integer cents in LKR everywhere (`{ "amount_cents": 345000, "currency": "LKR" }`).
- **Wallet:** a `CUSTOMER_WALLET` ledger account; it can never go below zero. History items show
  type (`TOP_UP`, `RIDE_PAYMENT`, `REFUND`, `REWARD`), amount, direction, balance after and time.
- **Top-up:** Rs. 100 to Rs. 50,000 per top-up; balance limit Rs. 100,000 (configurable). It returns a
  `checkout_url`. The payment provider confirms by webhook, and only then is the wallet credited.
  Locally a **fake provider** page lets you choose "Pay" or "Fail"; the real PayHere page comes later
  with no API change. Needs an `Idempotency-Key`.
- **Paying for a ride by wallet** debits the customer's wallet and records the driver's earning:
  gross = fare, commission = the rule for the service and vehicle type (15% now), net = gross −
  commission, credited to `DRIVER_EARNINGS`.
- **Cash or bank transfer:** when the driver confirms receipt, the earning is recorded with
  collection `CASH`. The driver already holds the money, so the commission is added to
  `CASH_RECEIVABLE_FROM_DRIVER` and taken from the next payout.
- **Earnings week** runs Monday to Sunday, Asia/Colombo: gross, commission (with the rate), net, ride
  and parcel counts (parcels are 0 in Phase 1), commission owed on cash rides, available balance, next
  payout date (next Monday) and the week's items (route, type, gross, net).
- **Available for payout** = driver earnings − cash commission owed, never below zero.
- **Payout account:** bank code, branch code, account holder, account number (stored encrypted, shown
  as `••••1234`). Changing it starts a 48-hour cool-down before payouts, and finance verifies it.
- **Early payout:** at least Rs. 1,000 (configurable), at most the available amount, to a verified
  account. It goes `REQUESTED` → finance approval (a second approver above Rs. 50,000) → `SENT` →
  `PAID`, or `FAILED`. Weekly automatic payouts run as a job on Mondays.
- The Core API never stores balances. If the Payments service is unavailable, money endpoints return
  503 `service_unavailable` and nothing is charged twice when retried (idempotency keys end to end).

## Acceptance criteria

- **PAY-01** Given a wallet with Rs. 3,450, then `GET /v1/me/wallet` returns `amount_cents: 345000`.
- **PAY-02** Given a top-up of Rs. 50, then 422 `validation_failed`; Rs. 1,000 returns 201 with `checkout_url` and status `PENDING`, and the balance is unchanged.
- **PAY-03** Given the fake provider reports success, then the top-up is `SUCCEEDED` and the wallet grows by Rs. 1,000 exactly once, even if the webhook arrives twice.
- **PAY-04** Given the provider reports failure, then the top-up is `FAILED` and the balance is unchanged.
- **PAY-05** Given a wallet ride payment of Rs. 850 at 15%, then the driver's week shows gross Rs. 850, commission Rs. 127.50, net Rs. 722.50, and the ledger transaction balances.
- **PAY-06** Given a week of earnings grossing Rs. 18,400 at 15%, then earnings show commission Rs. 2,760 and net Rs. 15,640 (the prototype's numbers).
- **PAY-07** Given available earnings of Rs. 800, when requesting a Rs. 1,000 early payout, then 409 `payout_above_available`; requesting Rs. 500 returns 422 `payout_below_minimum`.
- **PAY-08** Given an unverified payout account, when requesting a payout, then 409 `payout_account_unverified`.
- **PAY-09** Given a payout request of Rs. 60,000, then it needs two different finance approvers before `SENT`.
- **PAY-10** Given a customer, when they call `/v1/driver/earnings`, then 403 `forbidden`.
- **PAY-11** Given the same payment request retried after a timeout, then the wallet is charged once.

## Data

Payments database: `ledger.*`, `payments.payment_intents`, `provider_events`, `earning_items`,
`settlements`, `payout_accounts`, `payouts`, `commission_rules`. Core: `trips.bookings.payment_status`
(a projection). No schema change.

## Out of scope

Saved cards and paying by card for rides (S-card), refunds initiated by customers (staff only, see ADM),
loyalty rewards.
