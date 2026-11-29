package service_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/payments/service"
	"github.com/icarri/icarri-backend/internal/platform/problem"
)

// readyDriver gives the driver Rs. 2,550 of earnings (a Rs. 3,000 ride at 15%) and a bank
// account waiting for verification.
func readyDriver(t *testing.T, f fixture) (driver, accountID uuid.UUID) {
	t.Helper()
	customer := uuid.New()
	driver = uuid.New()
	f.topUp(t, customer, 300000)
	if _, err := f.svc.PayFromWallet(ctx(), ride(customer, driver, 300000), key()); err != nil {
		t.Fatal(err)
	}
	acc, err := f.svc.SetPayoutAccount(ctx(), driver, service.BankAccount{BankCode: "7010", BranchCode: "001", Holder: "N Perera", Number: "001234567890"})
	if err != nil {
		t.Fatal(err)
	}
	return driver, acc.ID
}

func platformBalance(t *testing.T, f fixture, typ string) int64 {
	t.Helper()
	a, err := f.repo.PlatformAccount(ctx(), typ, "LKR")
	if err != nil {
		t.Fatal(err)
	}
	return a.Balance
}

// Nobody approves their own payout or verifies their own bank account.
func TestStaffCantActOnTheirOwnMoney(t *testing.T) {
	f := setup(t)
	driver, accountID := readyDriver(t, f)
	_, err := f.svc.VerifyPayoutAccount(ctx(), accountID, driver)
	wantProblem(t, err, 403, problem.CodeForbidden)
	if a, err := f.svc.VerifyPayoutAccount(ctx(), accountID, uuid.New()); err != nil || a.Status != "VERIFIED" {
		t.Fatalf("verify: %+v %v", a, err)
	}
	f.repo.VerifyPayoutAccount(driver) // the cool-down has passed
	p, err := f.svc.RequestPayout(ctx(), driver, lkr(100000), key())
	if err == nil {
		err = func() error { _, err := f.svc.ApprovePayout(ctx(), p.ID, driver); return err }()
	}
	wantProblem(t, err, 403, problem.CodeForbidden)
	_, err = f.svc.ApprovePayout(ctx(), uuid.New(), uuid.New())
	wantProblem(t, err, 404, problem.CodeNotFound)
}

// A payout moves through the clearing account to the bank, and the ledger balances at each step;
// a failure before sending touches no money.
func TestPayoutLedger(t *testing.T) {
	f := setup(t)
	driver, _ := readyDriver(t, f)
	f.repo.VerifyPayoutAccount(driver)
	finance := uuid.New()
	p, err := f.svc.RequestPayout(ctx(), driver, lkr(100000), key())
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.MarkPayoutSent(ctx(), p.ID, finance)
	wantProblem(t, err, 409, problem.CodeInvalidState) // not approved yet
	if a, err := f.svc.ApprovePayout(ctx(), p.ID, finance); err != nil || a.Status != "APPROVED" || a.NeedsSecond {
		t.Fatalf("approve Rs. 1,000: %+v %v", a, err)
	}
	if _, err := f.svc.MarkPayoutSent(ctx(), p.ID, finance); err != nil {
		t.Fatal(err)
	}
	if got := platformBalance(t, f, "PAYOUT_CLEARING"); got != 100000 {
		t.Fatalf("clearing while sent: %d", got)
	}
	if _, err := f.svc.MarkPayoutPaid(ctx(), p.ID, finance, "CEFT-1"); err != nil {
		t.Fatal(err)
	}
	if clearing, bank := platformBalance(t, f, "PAYOUT_CLEARING"), platformBalance(t, f, "PLATFORM_BANK"); clearing != 0 || bank != -100000 {
		t.Fatalf("after paying: clearing %d, bank %d", clearing, bank)
	}

	// A second payout that fails before it is sent moves no money.
	q, err := f.svc.RequestPayout(ctx(), driver, lkr(100000), key())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ApprovePayout(ctx(), q.ID, finance); err != nil {
		t.Fatal(err)
	}
	before := platformBalance(t, f, "PAYOUT_CLEARING")
	if out, err := f.svc.MarkPayoutFailed(ctx(), q.ID, finance, "Bank rejected"); err != nil || out.Status != "FAILED" {
		t.Fatalf("fail: %+v %v", out, err)
	}
	if got := platformBalance(t, f, "PAYOUT_CLEARING"); got != before {
		t.Fatalf("a failure before sending moved money: %d", got)
	}
}

// Only wallet payments are refunded to the wallet, once, and at most what was paid.
func TestRefundRules(t *testing.T) {
	f := setup(t)
	customer, driver, finance := uuid.New(), uuid.New(), uuid.New()
	f.topUp(t, customer, 200000)
	wallet := ride(customer, driver, 85000)
	if _, err := f.svc.PayFromWallet(ctx(), wallet, key()); err != nil {
		t.Fatal(err)
	}
	cash := ride(customer, driver, 85000)
	if _, err := f.svc.RecordCash(ctx(), cash, "CASH", key()); err != nil {
		t.Fatal(err)
	}
	refund := func(b uuid.UUID, cents int64, k string) (service.Refund, error) {
		return f.svc.RefundBooking(ctx(), b, lkr(cents), "Driver was very late", finance, k)
	}
	_, err := refund(cash.BookingID, 85000, key())
	wantProblem(t, err, 409, problem.CodeConflict)
	_, err = refund(uuid.New(), 85000, key())
	wantProblem(t, err, 409, problem.CodeConflict)
	_, err = refund(wallet.BookingID, 85001, key())
	wantProblem(t, err, 422, problem.CodeValidationFailed)
	_, err = f.svc.RefundBooking(ctx(), wallet.BookingID, lkr(1000), "no", finance, key())
	wantProblem(t, err, 422, problem.CodeValidationFailed)

	k := key()
	r, err := refund(wallet.BookingID, 50000, k) // a partial refund
	if err != nil || r.Refunded.Cents != 50000 || r.WalletBalance.Cents != 200000-85000+50000 {
		t.Fatalf("refund: %+v %v", r, err)
	}
	if again, err := refund(wallet.BookingID, 50000, k); err != nil || again.ID != r.ID {
		t.Fatalf("replay: %+v %v", again, err)
	}
	_, err = refund(wallet.BookingID, 50000, k[:8]+"different")
	wantProblem(t, err, 409, problem.CodeConflict)
	_, err = refund(wallet.BookingID, 40000, k)
	wantProblem(t, err, 409, problem.CodeIdempotencyKeyReused)
	if got := balance(t, f, customer); got != 165000 {
		t.Fatalf("wallet: %d", got)
	}
	refunds, err := f.svc.BookingRefunds(ctx(), []uuid.UUID{wallet.BookingID, cash.BookingID})
	if err != nil || len(refunds) != 1 || refunds[wallet.BookingID].Cents != 50000 {
		t.Fatalf("booking refunds: %v %v", refunds, err)
	}
}

// A rate starts in the future and never before an already scheduled one.
func TestScheduleCommissionRule(t *testing.T) {
	f := setup(t)
	finance := uuid.New()
	_, err := f.svc.ScheduleCommissionRule(ctx(), "SEAT_BOOKING", nil, 1200, time.Now().Add(-time.Minute), finance)
	wantProblem(t, err, 422, problem.CodeValidationFailed)
	_, err = f.svc.ScheduleCommissionRule(ctx(), "TAXI", nil, 20000, time.Now().Add(time.Hour), finance)
	if p := wantProblem(t, err, 422, problem.CodeValidationFailed); len(p.Errors) != 2 {
		t.Fatalf("errors: %+v", p.Errors)
	}
	from := time.Now().Add(24 * time.Hour)
	r, err := f.svc.ScheduleCommissionRule(ctx(), "SEAT_BOOKING", nil, 1200, from, finance)
	if err != nil || r.Bps != 1200 || r.Until != nil {
		t.Fatalf("schedule: %+v %v", r, err)
	}
	_, err = f.svc.ScheduleCommissionRule(ctx(), "SEAT_BOOKING", nil, 1300, from.Add(-time.Hour), finance)
	wantProblem(t, err, 409, problem.CodeConflict)

	// Rides earn at today's rate until the new one starts.
	customer, driver := uuid.New(), uuid.New()
	f.topUp(t, customer, 200000)
	paid, err := f.svc.PayFromWallet(ctx(), ride(customer, driver, 100000), key())
	if err != nil || paid.Earning.Bps != 1500 {
		t.Fatalf("today's rate: %+v %v", paid.Earning, err)
	}
}
