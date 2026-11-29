package repository_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/payments/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/dbtest"
)

// TestRepositoryAgainstPostgres runs every Payments query on a real database as msr_payments_app,
// including the refusals the service relies on: overdraft, duplicate posts, double payment.
func TestRepositoryAgainstPostgres(t *testing.T) {
	pool := dbtest.Payments(t)
	repo := repository.New(pool)
	tx := db.Pool{Pool: pool}
	ctx := context.Background()
	in := func(fn func(ctx context.Context) error) error { return tx.InTx(ctx, fn) }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	customer, driver := uuid.New(), uuid.New()

	// Accounts: user accounts open on demand; platform accounts come with the migrations.
	var wallet, clearing, escrow, revenue repository.Account
	must(in(func(ctx context.Context) error {
		var err error
		if wallet, err = repo.EnsureUserAccount(ctx, repository.CustomerWallet, customer, "LKR"); err != nil {
			return err
		}
		again, err := repo.EnsureUserAccount(ctx, repository.CustomerWallet, customer, "LKR")
		if err != nil || again.ID != wallet.ID {
			t.Fatalf("ensure twice: %v %v", again, err)
		}
		return repo.LockAccount(ctx, wallet.ID)
	}))
	for typ, acc := range map[string]*repository.Account{repository.CardClearing: &clearing, repository.BookingEscrow: &escrow, repository.PlatformRevenue: &revenue} {
		a, err := repo.PlatformAccount(ctx, typ, "LKR")
		must(err)
		*acc = a
	}
	if _, err := repo.UserAccount(ctx, repository.DriverEarnings, driver, "LKR"); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("no earnings account yet: %v", err)
	}

	// Postings move balances; a key posts once; an overdraft is refused.
	post := func(key string, debit, credit uuid.UUID, cents int64) (uuid.UUID, error) {
		var id uuid.UUID
		err := in(func(ctx context.Context) error {
			var err error
			id, err = repo.Post(ctx, repository.Posting{Type: "WALLET_TOPUP", ReferenceType: "PAYMENT_INTENT", ReferenceID: uuid.New(), IdempotencyKey: key,
				Entries: []repository.Entry{{AccountID: debit, Side: "DEBIT", Amount: cents, Currency: "LKR"}, {AccountID: credit, Side: "CREDIT", Amount: cents, Currency: "LKR"}}})
			return err
		})
		return id, err
	}
	topUpTxn, err := post("test:topup:1", clearing.ID, wallet.ID, 100000)
	must(err)
	if _, err := post("test:topup:1", clearing.ID, wallet.ID, 100000); !errors.Is(err, repository.ErrDuplicate) {
		t.Fatalf("same key twice: %v", err)
	}
	if _, err := post("test:overdraft", wallet.ID, escrow.ID, 200000); !errors.Is(err, repository.ErrInsufficientFunds) {
		t.Fatalf("overdraft: %v", err)
	}
	if w, _ := repo.UserAccount(ctx, repository.CustomerWallet, customer, "LKR"); w.Balance != 100000 {
		t.Fatalf("balance: %d", w.Balance)
	}
	entries, err := repo.WalletEntries(ctx, wallet.ID, 0, 10)
	if err != nil || len(entries) != 1 || entries[0].BalanceAfter != 100000 || entries[0].Side != "CREDIT" || entries[0].TxnType != "WALLET_TOPUP" {
		t.Fatalf("entries: %+v %v", entries, err)
	}
	if more, _ := repo.WalletEntries(ctx, wallet.ID, entries[0].EntryID, 10); len(more) != 0 {
		t.Fatalf("after the last entry: %+v", more)
	}

	// Intents: one per payer and key; one live payment per booking.
	provider, ref := "FAKE", "PI-TEST0001"
	expires := time.Now().Add(10 * time.Minute)
	var intent repository.Intent
	must(in(func(ctx context.Context) error {
		var err error
		intent, err = repo.CreateIntent(ctx, repository.NewIntent{Ref: ref, Purpose: "WALLET_TOPUP", PayerID: customer, ReferenceType: "WALLET",
			ReferenceID: wallet.ID, Amount: 100000, Currency: "LKR", Method: "CARD", Status: "REQUIRES_ACTION", Provider: &provider,
			ProviderOrderID: &ref, IdempotencyKey: "topup:k1", ExpiresAt: &expires})
		return err
	}))
	err = in(func(ctx context.Context) error {
		_, err := repo.CreateIntent(ctx, repository.NewIntent{Ref: "PI-TEST0002", Purpose: "WALLET_TOPUP", PayerID: customer, ReferenceType: "WALLET",
			ReferenceID: wallet.ID, Amount: 100000, Currency: "LKR", Method: "CARD", Status: "REQUIRES_ACTION", Provider: &provider, IdempotencyKey: "topup:k1"})
		return err
	})
	if !errors.Is(err, repository.ErrDuplicate) {
		t.Fatalf("same key twice: %v", err)
	}
	if got, err := repo.IntentByKey(ctx, customer, "topup:k1"); err != nil || got.ID != intent.ID {
		t.Fatalf("by key: %v", err)
	}
	if _, err := repo.PayerIntent(ctx, uuid.New(), intent.ID); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("someone else's intent: %v", err)
	}
	if got, err := repo.IntentByRef(ctx, ref); err != nil || got.Status != "REQUIRES_ACTION" || got.ExpiresAt == nil {
		t.Fatalf("by ref: %+v %v", got, err)
	}
	must(in(func(ctx context.Context) error {
		locked, err := repo.LockIntentByRef(ctx, ref)
		if err != nil {
			return err
		}
		return repo.SucceedIntent(ctx, locked.ID, topUpTxn, "FAKE-PAY-1")
	}))
	if got, _ := repo.PayerIntent(ctx, customer, intent.ID); got.Status != "SUCCEEDED" || got.SucceededAt == nil {
		t.Fatalf("succeeded: %+v", got)
	}

	booking := uuid.New()
	payBooking := func(key string) error {
		return in(func(ctx context.Context) error {
			_, err := repo.CreateIntent(ctx, repository.NewIntent{Ref: "PI-" + key, Purpose: "BOOKING", PayerID: customer, PayeeID: &driver,
				ReferenceType: "BOOKING", ReferenceID: booking, Amount: 85000, Currency: "LKR", Method: "CASH", Status: "SUCCEEDED", IdempotencyKey: key})
			return err
		})
	}
	must(payBooking("cash:k1"))
	if err := payBooking("cash:k2"); !errors.Is(err, repository.ErrAlreadyPaid) {
		t.Fatalf("second payment of a booking: %v", err)
	}

	// Provider events are recorded once.
	must(in(func(ctx context.Context) error {
		fresh, err := repo.RecordProviderEvent(ctx, "FAKE", ref+":PAID", &intent.ID, true, []byte(`{"order_id":"PI-TEST0001"}`))
		if err != nil || !fresh {
			t.Fatalf("first event: %v %v", fresh, err)
		}
		again, err := repo.RecordProviderEvent(ctx, "FAKE", ref+":PAID", &intent.ID, true, []byte(`{}`))
		if err != nil || again {
			t.Fatalf("repeated event: %v %v", again, err)
		}
		return repo.ProviderEventProcessed(ctx, "FAKE", ref+":PAID", nil)
	}))

	// Commission rules: the vehicle-specific rule wins over the general one.
	_, err = pool.Exec(ctx, `
		INSERT INTO payments.commission_rules (service_type, vehicle_type_code, rate_bps, effective_during) VALUES
		 ('SEAT_BOOKING', NULL, 1500, tstzrange('2026-01-01 00:00:00+00', NULL)),
		 ('SEAT_BOOKING', 'VAN', 1000, tstzrange('2026-01-01 00:00:00+00', NULL))`)
	must(err)
	now := time.Now()
	if r, err := repo.CommissionRule(ctx, "SEAT_BOOKING", "CAR", now); err != nil || r.Bps != 1500 {
		t.Fatalf("general rule: %+v %v", r, err)
	}
	rule, err := repo.CommissionRule(ctx, "SEAT_BOOKING", "VAN", now)
	if err != nil || rule.Bps != 1000 {
		t.Fatalf("van rule: %+v %v", rule, err)
	}
	if _, err := repo.CommissionRule(ctx, "PARCEL", "", now); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("no parcel rule: %v", err)
	}

	// Earnings go into the week's settlement.
	monday := time.Date(2026, 8, 31, 0, 0, 0, 0, time.UTC)
	var earning repository.Earning
	must(in(func(ctx context.Context) error {
		settlement, err := repo.OpenSettlement(ctx, driver, monday, monday.AddDate(0, 0, 7))
		if err != nil {
			return err
		}
		if again, err := repo.OpenSettlement(ctx, driver, monday, monday.AddDate(0, 0, 7)); err != nil || again != settlement {
			t.Fatalf("open twice: %v %v", again, err)
		}
		earning, err = repo.AddEarning(ctx, repository.NewEarning{DriverID: driver, BookingID: booking, ServiceType: "SEAT_BOOKING", Collection: "ONLINE",
			RouteLabel: "Colombo → Kandy", Gross: 85000, Rule: rule, Commission: 8500, EarnedAt: monday.Add(10 * time.Hour), SettlementID: settlement})
		if err != nil {
			return err
		}
		var gross, net int64
		var rides int
		if err := db.Q(ctx, pool).QueryRow(ctx, `SELECT online_gross_cents, net_payable_cents, ride_count FROM payments.settlements WHERE id = $1`, settlement).Scan(&gross, &net, &rides); err != nil {
			return err
		}
		if gross != 85000 || net != 76500 || rides != 1 {
			t.Fatalf("settlement: gross %d net %d rides %d", gross, net, rides)
		}
		return nil
	}))
	if earning.Net != 76500 || earning.Bps != 1000 {
		t.Fatalf("earning: %+v", earning)
	}
	err = in(func(ctx context.Context) error {
		settlement, _ := repo.OpenSettlement(ctx, driver, monday, monday.AddDate(0, 0, 7))
		_, err := repo.AddEarning(ctx, repository.NewEarning{DriverID: driver, BookingID: booking, ServiceType: "SEAT_BOOKING", Collection: "ONLINE",
			RouteLabel: "x", Gross: 1, Rule: rule, EarnedAt: monday, SettlementID: settlement})
		return err
	})
	if !errors.Is(err, repository.ErrDuplicate) {
		t.Fatalf("second earning for a booking: %v", err)
	}
	if items, err := repo.Earnings(ctx, driver, monday, monday.AddDate(0, 0, 7)); err != nil || len(items) != 1 || items[0].ID != earning.ID {
		t.Fatalf("week: %+v %v", items, err)
	}
	if got, err := repo.EarningByBooking(ctx, booking); err != nil || got.ID != earning.ID {
		t.Fatalf("by booking: %v", err)
	}

	// Payout accounts: a new number disables the old one; an old number comes back.
	save := func(number string) repository.PayoutAccount {
		t.Helper()
		var a repository.PayoutAccount
		must(in(func(ctx context.Context) error {
			var err error
			a, err = repo.SavePayoutAccount(ctx, repository.NewPayoutAccount{DriverID: driver, BankCode: "7010", BranchCode: "001", Holder: "N Perera",
				NumberEnc: []byte("enc-" + number), NumberBidx: []byte("bidx-" + number), NumberHint: "••••" + number[len(number)-4:], CoolDown: 48 * time.Hour})
			return err
		}))
		return a
	}
	first := save("001234567890")
	if first.Status != "PENDING_VERIFICATION" || first.AllowedAfter.Before(time.Now().Add(47*time.Hour)) {
		t.Fatalf("first account: %+v", first)
	}
	second := save("009876543210")
	if cur, _ := repo.PayoutAccount(ctx, driver); cur.ID != second.ID {
		t.Fatalf("current account: %+v", cur)
	}
	if back := save("001234567890"); back.ID != first.ID {
		t.Fatalf("the old number is reused: %+v", back)
	}

	// Payouts.
	var payout repository.Payout
	must(in(func(ctx context.Context) error {
		var err error
		payout, err = repo.CreatePayout(ctx, repository.NewPayout{Ref: "PO-TEST0001", DriverID: driver, AccountID: first.ID, Amount: 100000, IdempotencyKey: "payout:k1"})
		return err
	}))
	err = in(func(ctx context.Context) error {
		_, err := repo.CreatePayout(ctx, repository.NewPayout{Ref: "PO-TEST0002", DriverID: driver, AccountID: first.ID, Amount: 100000, IdempotencyKey: "payout:k1"})
		return err
	})
	if !errors.Is(err, repository.ErrDuplicate) {
		t.Fatalf("same key twice: %v", err)
	}
	if total, err := repo.PayoutsInProgress(ctx, driver); err != nil || total != 100000 {
		t.Fatalf("in progress: %d %v", total, err)
	}
	if got, err := repo.PayoutByKey(ctx, "payout:k1"); err != nil || got.ID != payout.ID || got.Status != "REQUESTED" || got.Kind != "EARLY" {
		t.Fatalf("by key: %+v %v", got, err)
	}
	page, err := repo.Payouts(ctx, driver, nil, 10)
	if err != nil || len(page) != 1 {
		t.Fatalf("payouts: %+v %v", page, err)
	}
	if rest, err := repo.Payouts(ctx, driver, &repository.PayoutCursor{CreatedAt: page[0].RequestedAt, ID: page[0].ID}, 10); err != nil || len(rest) != 0 {
		t.Fatalf("after the last payout: %+v %v", rest, err)
	}

	// Events go to the outbox.
	must(in(func(ctx context.Context) error {
		return repo.Emit(ctx, "payout", payout.ID, "payout.requested", map[string]any{"payout_id": payout.ID, "amount_cents": 100000})
	}))
	var events int
	must(pool.QueryRow(ctx, `SELECT count(*) FROM platform.outbox_events WHERE aggregate_id = $1 AND event_type = 'payout.requested'`, payout.ID).Scan(&events))
	if events != 1 {
		t.Fatalf("outbox: %d", events)
	}

	// A failed intent records why.
	must(in(func(ctx context.Context) error {
		i, err := repo.CreateIntent(ctx, repository.NewIntent{Ref: "PI-TEST0003", Purpose: "WALLET_TOPUP", PayerID: customer, ReferenceType: "WALLET",
			ReferenceID: wallet.ID, Amount: 5000000, Currency: "LKR", Method: "CARD", Status: "REQUIRES_ACTION", Provider: &provider, IdempotencyKey: "topup:k3"})
		if err != nil {
			return err
		}
		return repo.EndIntent(ctx, i.ID, "FAILED", "DECLINED", "The payment was declined.")
	}))
	if got, _ := repo.IntentByKey(ctx, customer, "topup:k3"); got.Status != "FAILED" || got.FailureMessage == nil {
		t.Fatalf("failed intent: %+v", got)
	}
}
