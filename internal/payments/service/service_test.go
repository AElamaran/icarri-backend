package service_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/payments/service"
	"github.com/icarri/icarri-backend/internal/payments/service/servicetest"
	"github.com/icarri/icarri-backend/internal/platform/audit"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/pii"
	"github.com/icarri/icarri-backend/internal/platform/problem"
)

type checkout struct{}

func (checkout) Name() string          { return "FAKE" }
func (checkout) URL(ref string) string { return "http://localhost:8090/fake-checkout/" + ref }
func lkr(cents int64) service.Money    { return service.Money{Cents: cents, Currency: "LKR"} }
func key() string                      { return uuid.NewString() }
func ctx() context.Context             { return context.Background() }

type fixture struct {
	svc  *service.Service
	repo *servicetest.Repository
}

func setup(t *testing.T) fixture {
	t.Helper()
	cipher, err := pii.New(map[string][]byte{"k1": bytes.Repeat([]byte{1}, 32)}, "k1", bytes.Repeat([]byte{2}, 32))
	if err != nil {
		t.Fatal(err)
	}
	repo := servicetest.NewRepository()
	return fixture{svc: service.New(service.DefaultConfig(), db.NoTx{}, repo, cipher, checkout{}, &audit.Memory{}), repo: repo}
}

func wantProblem(t *testing.T, err error, status int, code string) *problem.Problem {
	t.Helper()
	p, ok := problem.As(err)
	if !ok || p.Status != status || p.Code != code {
		t.Fatalf("want %d %s, got %v", status, code, err)
	}
	return p
}

// topUp tops a wallet up through the fake provider, as a customer paying on the checkout page.
func (f fixture) topUp(t *testing.T, user uuid.UUID, cents int64) service.TopUp {
	t.Helper()
	tu, err := f.svc.CreateTopUp(ctx(), user, lkr(cents), key())
	if err != nil {
		t.Fatal(err)
	}
	f.notify(t, tu, true)
	return tu
}

func (f fixture) notify(t *testing.T, tu service.TopUp, ok bool) {
	t.Helper()
	ref := (*tu.CheckoutURL)[len("http://localhost:8090/fake-checkout/"):]
	status := "FAILED"
	if ok {
		status = "PAID"
	}
	if err := f.svc.HandleNotification(ctx(), service.Notification{Provider: "FAKE", EventKey: ref + ":" + status, OrderRef: ref,
		Succeeded: ok, PaymentID: "FAKE-" + ref, Amount: tu.Amount, SignatureValid: true}); err != nil {
		t.Fatal(err)
	}
}

func ride(customer, driver uuid.UUID, fare int64) service.Ride {
	return service.Ride{BookingID: uuid.New(), CustomerID: customer, DriverID: driver, Fare: lkr(fare), ServiceType: "SEAT_BOOKING",
		VehicleType: "VAN", RouteLabel: "Colombo → Kandy", EarnedAt: time.Now()}
}

func balance(t *testing.T, f fixture, user uuid.UUID) int64 {
	t.Helper()
	w, err := f.svc.Wallet(ctx(), user)
	if err != nil {
		t.Fatal(err)
	}
	return w.Balance.Cents
}

// PAY-01, PAY-02, PAY-03: a top-up credits the wallet once, only when the provider confirms.
func TestTopUpCreditsOnceAfterConfirmation(t *testing.T) {
	f := setup(t)
	user := uuid.New()
	if w, _ := f.svc.Wallet(ctx(), user); w.Balance.Cents != 0 || w.Status != "ACTIVE" || w.MinTopUp.Cents != 10000 {
		t.Fatalf("new wallet: %+v", w)
	}

	_, err := f.svc.CreateTopUp(ctx(), user, lkr(5000), key())
	wantProblem(t, err, 422, problem.CodeValidationFailed)

	k := key()
	tu, err := f.svc.CreateTopUp(ctx(), user, lkr(100000), k)
	if err != nil || tu.Status != "PENDING" || tu.CheckoutURL == nil || balance(t, f, user) != 0 {
		t.Fatalf("pending top-up: %+v %v", tu, err)
	}
	if again, _ := f.svc.CreateTopUp(ctx(), user, lkr(100000), k); again.ID != tu.ID {
		t.Fatal("the same idempotency key must return the same top-up")
	}
	_, err = f.svc.CreateTopUp(ctx(), user, lkr(200000), k)
	wantProblem(t, err, 409, problem.CodeIdempotencyKeyReused)

	f.notify(t, tu, true)
	f.notify(t, tu, true) // the provider repeats itself
	if got := balance(t, f, user); got != 100000 {
		t.Fatalf("balance %d, want 100000 exactly once", got)
	}
	if got, _ := f.svc.TopUp(ctx(), user, tu.ID); got.Status != "SUCCEEDED" || got.CheckoutURL != nil {
		t.Fatalf("top-up: %+v", got)
	}
	if _, err := f.svc.TopUp(ctx(), uuid.New(), tu.ID); err == nil {
		t.Fatal("someone else's top-up must be 404")
	}
	if len(f.repo.Outbox) != 1 || f.repo.Outbox[0].Type != "wallet.topped_up" {
		t.Fatalf("outbox: %+v", f.repo.Outbox)
	}
}

// PAY-04: a failed payment leaves the balance alone.
func TestFailedTopUp(t *testing.T) {
	f := setup(t)
	user := uuid.New()
	tu, _ := f.svc.CreateTopUp(ctx(), user, lkr(100000), key())
	f.notify(t, tu, false)
	got, _ := f.svc.TopUp(ctx(), user, tu.ID)
	if got.Status != "FAILED" || got.FailureReason == nil || balance(t, f, user) != 0 {
		t.Fatalf("top-up: %+v", got)
	}
	// A success arriving after the failure is kept for reconciliation, not credited.
	f.notify(t, tu, true)
	if balance(t, f, user) != 0 {
		t.Fatal("a late success must not credit an ended top-up")
	}
}

func TestNotificationsAreChecked(t *testing.T) {
	f := setup(t)
	user := uuid.New()
	tu, _ := f.svc.CreateTopUp(ctx(), user, lkr(100000), key())
	ref := (*tu.CheckoutURL)[len("http://localhost:8090/fake-checkout/"):]

	err := f.svc.HandleNotification(ctx(), service.Notification{Provider: "FAKE", EventKey: "forged", OrderRef: ref, Succeeded: true, Amount: tu.Amount})
	if !errors.Is(err, service.ErrInvalidSignature) || balance(t, f, user) != 0 {
		t.Fatalf("forged notification: %v", err)
	}
	_ = f.svc.HandleNotification(ctx(), service.Notification{Provider: "FAKE", EventKey: "short", OrderRef: ref, Succeeded: true, Amount: lkr(1), SignatureValid: true})
	if balance(t, f, user) != 0 || f.repo.EventError("FAKE", "short") == nil {
		t.Fatal("an amount that differs from the order must not be credited")
	}
	if err := f.svc.HandleNotification(ctx(), service.Notification{Provider: "FAKE", EventKey: "x", OrderRef: "PI-UNKNOWN", SignatureValid: true}); err != nil {
		t.Fatalf("unknown order: %v", err)
	}
}

func TestTopUpLimits(t *testing.T) {
	f := setup(t)
	user := uuid.New()
	f.topUp(t, user, 5000000)
	f.topUp(t, user, 5000000) // Rs. 100,000: the limit
	_, err := f.svc.CreateTopUp(ctx(), user, lkr(10000), key())
	wantProblem(t, err, 422, problem.CodeLimitReached)
	_, err = f.svc.CreateTopUp(ctx(), user, service.Money{Cents: 100000, Currency: "USD"}, key())
	wantProblem(t, err, 422, problem.CodeValidationFailed)
}

// PAY-05 and BOOK-13: a wallet ride payment of Rs. 850 at 15%.
func TestPAY05_WalletRidePayment(t *testing.T) {
	f := setup(t)
	customer, driver := uuid.New(), uuid.New()
	f.topUp(t, customer, 345000)

	r := ride(customer, driver, 85000)
	k := key()
	paid, err := f.svc.PayFromWallet(ctx(), r, k)
	if err != nil {
		t.Fatal(err)
	}
	if paid.WalletBalance.Cents != 260000 || paid.Earning.Gross != 85000 || paid.Earning.Commission != 12750 || paid.Earning.Net != 72250 {
		t.Fatalf("payment: %+v", paid)
	}
	e, err := f.svc.Earnings(ctx(), driver, "")
	if err != nil || e.Gross.Cents != 85000 || e.Commission.Cents != 12750 || e.Net.Cents != 72250 || e.RateBps != 1500 ||
		e.RideCount != 1 || e.Available.Cents != 72250 || len(e.Items) != 1 {
		t.Fatalf("earnings: %+v %v", e, err)
	}

	// PAY-11: the retry after a timeout charges once.
	again, err := f.svc.PayFromWallet(ctx(), r, k)
	if err != nil || again.PaymentID != paid.PaymentID || balance(t, f, customer) != 260000 {
		t.Fatalf("retry: %+v %v", again, err)
	}
	// Paying the same booking again with a new key is refused.
	_, err = f.svc.PayFromWallet(ctx(), r, key())
	wantProblem(t, err, 409, problem.CodeInvalidState)
}

// BOOK-14: too little in the wallet changes nothing.
func TestInsufficientFunds(t *testing.T) {
	f := setup(t)
	customer, driver := uuid.New(), uuid.New()
	f.topUp(t, customer, 50000)
	r := ride(customer, driver, 85000)
	_, err := f.svc.PayFromWallet(ctx(), r, key())
	wantProblem(t, err, 409, problem.CodeInsufficientFunds)
	if balance(t, f, customer) != 50000 {
		t.Fatal("the wallet must be unchanged")
	}
	if e, _ := f.svc.Earnings(ctx(), driver, ""); e.Gross.Cents != 0 {
		t.Fatalf("no earning may be recorded: %+v", e)
	}
	// No wallet at all is the same answer.
	_, err = f.svc.PayFromWallet(ctx(), ride(uuid.New(), driver, 85000), key())
	wantProblem(t, err, 409, problem.CodeInsufficientFunds)
}

// PAY-06: the prototype's week, 14 rides and 6 parcels grossing Rs. 18,400 at 15%.
func TestPAY06_Week(t *testing.T) {
	f := setup(t)
	customer, driver := uuid.New(), uuid.New()
	f.topUp(t, customer, 5000000)
	type line struct {
		service string
		fare    int64
		times   int
	}
	for _, l := range []line{
		{"SEAT_BOOKING", 85000, 1}, {"SEAT_BOOKING", 65000, 1}, {"SEAT_BOOKING", 40000, 1}, {"SEAT_BOOKING", 120000, 11},
		{"PARCEL", 45000, 1}, {"PARCEL", 25000, 1}, {"PARCEL", 65000, 4},
	} {
		for range l.times {
			r := ride(customer, driver, l.fare)
			r.ServiceType = l.service
			if _, err := f.svc.PayFromWallet(ctx(), r, key()); err != nil {
				t.Fatal(err)
			}
		}
	}
	e, _ := f.svc.Earnings(ctx(), driver, "")
	if e.Gross.Cents != 1840000 || e.Commission.Cents != 276000 || e.Net.Cents != 1564000 || e.RideCount != 14 || e.ParcelCount != 6 {
		t.Fatalf("week: gross %d commission %d net %d rides %d parcels %d", e.Gross.Cents, e.Commission.Cents, e.Net.Cents, e.RideCount, e.ParcelCount)
	}
}

// TRIP-13: a cash ride of Rs. 850 leaves the driver owing Rs. 127.50.
func TestCashRide(t *testing.T) {
	f := setup(t)
	customer, driver := uuid.New(), uuid.New()
	r := ride(customer, driver, 85000)
	k := key()
	paid, err := f.svc.RecordCash(ctx(), r, "CASH", k)
	if err != nil || paid.WalletBalance != nil || paid.Earning.Collection != "CASH" || paid.Earning.Commission != 12750 {
		t.Fatalf("cash: %+v %v", paid, err)
	}
	e, _ := f.svc.Earnings(ctx(), driver, "")
	if e.Gross.Cents != 85000 || e.CashCommissionOwed.Cents != 12750 || e.Available.Cents != 0 {
		t.Fatalf("earnings: %+v", e)
	}
	if again, err := f.svc.RecordCash(ctx(), r, "CASH", k); err != nil || again.PaymentID != paid.PaymentID {
		t.Fatalf("retry: %v", err)
	}
	_, err = f.svc.RecordCash(ctx(), r, "CASH", key())
	wantProblem(t, err, 409, problem.CodeInvalidState)

	// The commission owed comes off the next online earnings.
	f.topUp(t, customer, 100000)
	if _, err := f.svc.PayFromWallet(ctx(), ride(customer, driver, 100000), key()); err != nil {
		t.Fatal(err)
	}
	if e, _ := f.svc.Earnings(ctx(), driver, ""); e.Available.Cents != 85000-12750 {
		t.Fatalf("available: %d", e.Available.Cents)
	}
}

func TestEarningsWeeks(t *testing.T) {
	for _, c := range []struct{ in, monday string }{
		{"2026-W36", "2026-08-31"}, {"2026-W01", "2025-12-29"}, {"2026-W53", "2026-12-28"},
	} {
		m, err := service.ParseWeek(c.in)
		if err != nil || m.Format(time.DateOnly) != c.monday {
			t.Errorf("%s: %s %v", c.in, m.Format(time.DateOnly), err)
		}
	}
	for _, bad := range []string{"2025-W53", "2026-W00", "2026-36", "2026-W5"} {
		if _, err := service.ParseWeek(bad); err == nil {
			t.Errorf("%s should be refused", bad)
		}
	}
	f := setup(t)
	e, err := f.svc.Earnings(ctx(), uuid.New(), "2026-W36")
	if err != nil || e.Week != "2026-W36" || e.Start.Format(time.DateOnly) != "2026-08-31" || e.End.Format(time.DateOnly) != "2026-09-06" ||
		e.NextPayout.Weekday() != time.Monday || len(e.Items) != 0 {
		t.Fatalf("empty week: %+v %v", e, err)
	}
	_, err = f.svc.Earnings(ctx(), uuid.New(), "2026-W99")
	wantProblem(t, err, 422, problem.CodeValidationFailed)
}

func TestCommission(t *testing.T) {
	for _, c := range []struct {
		fare int64
		bps  int
		want int64
	}{{85000, 1500, 12750}, {1840000, 1500, 276000}, {101, 1500, 15}, {103, 1500, 15}, {110, 1500, 17}, {85000, 0, 0}} {
		if got := service.Commission(c.fare, c.bps); got != c.want {
			t.Errorf("Commission(%d, %d) = %d, want %d", c.fare, c.bps, got, c.want)
		}
	}
	if got := service.FormatLKR(12750); got != "Rs. 127.50" {
		t.Errorf("FormatLKR: %s", got)
	}
	if got := service.FormatLKR(10000000); got != "Rs. 100,000" {
		t.Errorf("FormatLKR: %s", got)
	}
}

// PAY-07, PAY-08: payouts need a verified account and enough available.
func TestPayouts(t *testing.T) {
	f := setup(t)
	customer, driver := uuid.New(), uuid.New()
	f.topUp(t, customer, 200000)
	// Rs. 941.18 at 15% leaves Rs. 800 net.
	if _, err := f.svc.PayFromWallet(ctx(), ride(customer, driver, 94118), key()); err != nil {
		t.Fatal(err)
	}

	_, err := f.svc.RequestPayout(ctx(), driver, lkr(100000), key())
	wantProblem(t, err, 409, problem.CodePayoutAccountUnverified)

	acc, err := f.svc.SetPayoutAccount(ctx(), driver, service.BankAccount{BankCode: "7010", BranchCode: "001", Holder: " N  Perera ", Number: "001234567890"})
	if err != nil || acc.NumberHint != "••••7890" || acc.Status != "PENDING_VERIFICATION" || acc.Holder != "N Perera" {
		t.Fatalf("account: %+v %v", acc, err)
	}
	_, err = f.svc.RequestPayout(ctx(), driver, lkr(100000), key())
	wantProblem(t, err, 409, problem.CodePayoutAccountUnverified) // PAY-08
	f.repo.VerifyPayoutAccount(driver)

	_, err = f.svc.RequestPayout(ctx(), driver, lkr(50000), key())
	wantProblem(t, err, 422, problem.CodePayoutBelowMinimum) // PAY-07
	p := wantProblem(t, func() error { _, err := f.svc.RequestPayout(ctx(), driver, lkr(100000), key()); return err }(), 409, problem.CodePayoutAboveAvailable)
	if p.Title != "You can withdraw up to Rs. 800 now." {
		t.Fatalf("title: %q", p.Title)
	}

	// Enough earnings: the payout is requested, and the money is spoken for.
	if _, err := f.svc.PayFromWallet(ctx(), ride(customer, driver, 100000), key()); err != nil {
		t.Fatal(err)
	}
	k := key()
	payout, err := f.svc.RequestPayout(ctx(), driver, lkr(100000), k)
	if err != nil || payout.Status != "REQUESTED" || payout.Kind != "EARLY" || payout.Ref[:3] != "PO-" {
		t.Fatalf("payout: %+v %v", payout, err)
	}
	if again, _ := f.svc.RequestPayout(ctx(), driver, lkr(100000), k); again.ID != payout.ID {
		t.Fatal("the same key must return the same payout")
	}
	if e, _ := f.svc.Earnings(ctx(), driver, ""); e.Available.Cents != 80000+85000-100000 {
		t.Fatalf("available after the request: %d", e.Available.Cents)
	}
	items, next, err := f.svc.Payouts(ctx(), driver, 10, "")
	if err != nil || len(items) != 1 || next != "" {
		t.Fatalf("payouts: %v %q %v", items, next, err)
	}
}

func TestChangingTheAccountRestartsVerification(t *testing.T) {
	f := setup(t)
	driver := uuid.New()
	first, _ := f.svc.SetPayoutAccount(ctx(), driver, service.BankAccount{BankCode: "7010", BranchCode: "001", Holder: "N Perera", Number: "001234567890"})
	f.repo.VerifyPayoutAccount(driver)
	same, _ := f.svc.SetPayoutAccount(ctx(), driver, service.BankAccount{BankCode: "7010", BranchCode: "001", Holder: "N Perera", Number: "001234567890"})
	if same.Status != "VERIFIED" || same.ID != first.ID {
		t.Fatalf("saving the same details must change nothing: %+v", same)
	}
	changed, _ := f.svc.SetPayoutAccount(ctx(), driver, service.BankAccount{BankCode: "7056", BranchCode: "002", Holder: "N Perera", Number: "009876543210"})
	if changed.Status != "PENDING_VERIFICATION" || changed.ID == first.ID || !changed.AllowedAfter.After(time.Now().Add(47*time.Hour)) {
		t.Fatalf("a new account waits 48 hours: %+v", changed)
	}
	if got, _ := f.svc.PayoutAccount(ctx(), driver); got.ID != changed.ID {
		t.Fatal("the new account is the payout account")
	}
	_, err := f.svc.SetPayoutAccount(ctx(), driver, service.BankAccount{BankCode: "70", BranchCode: "1", Holder: "N", Number: "12"})
	if p := wantProblem(t, err, 422, problem.CodeValidationFailed); len(p.Errors) != 4 {
		t.Fatalf("errors: %+v", p.Errors)
	}
}

func TestWalletHistory(t *testing.T) {
	f := setup(t)
	customer, driver := uuid.New(), uuid.New()
	f.topUp(t, customer, 430000)
	if _, err := f.svc.PayFromWallet(ctx(), ride(customer, driver, 85000), key()); err != nil {
		t.Fatal(err)
	}
	f.topUp(t, customer, 10000)

	page, next, err := f.svc.Transactions(ctx(), customer, 2, "")
	if err != nil || len(page) != 2 || next == "" {
		t.Fatalf("first page: %+v %q %v", page, next, err)
	}
	if page[0].Type != "TOP_UP" || page[0].BalanceAfter.Cents != 355000 || page[1].Type != "RIDE_PAYMENT" ||
		page[1].Direction != "DEBIT" || page[1].BalanceAfter.Cents != 345000 || page[1].ReferenceType != "BOOKING" {
		t.Fatalf("first page: %+v", page)
	}
	rest, next, err := f.svc.Transactions(ctx(), customer, 2, next)
	if err != nil || len(rest) != 1 || next != "" || rest[0].BalanceAfter.Cents != 430000 || rest[0].ReferenceType != "TOP_UP" {
		t.Fatalf("last page: %+v %q %v", rest, next, err)
	}
	_, _, err = f.svc.Transactions(ctx(), customer, 2, "!!")
	wantProblem(t, err, 422, problem.CodeValidationFailed)
}
