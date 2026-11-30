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
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// TestFinanceAgainstPostgres runs the finance queries on a real database as msr_payments_app:
// the payout queue and its status changes (with the two-person rule and the status history),
// account verification, refunds and commission rule scheduling with the exclusion constraint.
func TestFinanceAgainstPostgres(t *testing.T) {
	pool := dbtest.Payments(t)
	repo := repository.New(pool)
	tx := db.Pool{Pool: pool}
	staffOne, staffTwo, driver, customer := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	ctx := reqctx.WithActorKind(reqctx.WithPrincipal(context.Background(), reqctx.Principal{UserID: staffOne}), "STAFF")
	in := func(fn func(ctx context.Context) error) error { return tx.InTx(ctx, fn) }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	// A verified account and a payout waiting for approval.
	var account repository.PayoutAccount
	var payout repository.Payout
	must(in(func(ctx context.Context) error {
		var err error
		account, err = repo.SavePayoutAccount(ctx, repository.NewPayoutAccount{DriverID: driver, BankCode: "7010", BranchCode: "001", Holder: "N Perera",
			NumberEnc: []byte("enc"), NumberBidx: []byte("bidx-finance"), NumberHint: "••••7890", CoolDown: time.Hour})
		return err
	}))
	if account.OwnerID != driver || account.Status != "PENDING_VERIFICATION" {
		t.Fatalf("account: %+v", account)
	}
	must(in(func(ctx context.Context) error {
		a, err := repo.VerifyAccount(ctx, account.ID, staffOne)
		if err != nil || a.Status != "VERIFIED" {
			t.Errorf("verify: %+v %v", a, err)
		}
		return err
	}))
	if err := in(func(ctx context.Context) error { _, err := repo.VerifyAccount(ctx, account.ID, staffOne); return err }); !errors.Is(err, repository.ErrStale) {
		t.Fatalf("verify twice: %v", err)
	}
	if _, err := repo.PayoutAccountByID(ctx, uuid.New()); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("unknown account: %v", err)
	}
	must(in(func(ctx context.Context) error {
		var err error
		payout, err = repo.CreatePayout(ctx, repository.NewPayout{Ref: "PO-FIN00001", DriverID: driver, AccountID: account.ID, Amount: 6000000, IdempotencyKey: "payout:fin-1"})
		return err
	}))

	queue, err := repo.PayoutQueue(ctx, []string{"REQUESTED", "PENDING_APPROVAL"}, nil, 10)
	if err != nil || len(queue) != 1 || queue[0].ID != payout.ID || queue[0].Account.ID != account.ID || queue[0].ApprovedBy != nil {
		t.Fatalf("queue: %+v %v", queue, err)
	}
	if later, err := repo.PayoutQueue(ctx, []string{"REQUESTED"}, &repository.PayoutCursor{CreatedAt: queue[0].RequestedAt, ID: queue[0].ID}, 10); err != nil || len(later) != 0 {
		t.Fatalf("after the last: %+v %v", later, err)
	}

	change := func(c repository.PayoutChange) error {
		return in(func(ctx context.Context) error {
			if _, err := repo.StaffPayout(ctx, payout.ID, true); err != nil {
				return err
			}
			return repo.ChangePayout(ctx, payout.ID, c)
		})
	}
	must(change(repository.PayoutChange{From: []string{"REQUESTED"}, To: "PENDING_APPROVAL", Approver: &staffOne}))
	// The database refuses the same person as both approvers, whatever the service does.
	if err := change(repository.PayoutChange{From: []string{"PENDING_APPROVAL"}, To: "APPROVED", Second: &staffOne}); err == nil {
		t.Fatal("the same second approver was accepted")
	}
	must(change(repository.PayoutChange{From: []string{"PENDING_APPROVAL"}, To: "APPROVED", Second: &staffTwo}))
	if err := change(repository.PayoutChange{From: []string{"PENDING_APPROVAL"}, To: "APPROVED", Second: &staffTwo}); !errors.Is(err, repository.ErrStale) {
		t.Fatalf("approve twice: %v", err)
	}

	// Sent through the clearing account, then paid with the bank reference.
	earnings, clearing, bank := account3(t, repo, ctx, driver)
	var sent uuid.UUID
	must(in(func(ctx context.Context) error {
		if _, err := repo.Post(ctx, repository.Posting{Type: "ADJUSTMENT", ReferenceType: "PAYOUT", ReferenceID: payout.ID, IdempotencyKey: "fin:seed",
			Memo: ptr("seed earnings"), Entries: pairOf(bank.ID, earnings.ID, 6000000)}); err != nil {
			return err
		}
		var err error
		if sent, err = repo.Post(ctx, repository.Posting{Type: "PAYOUT", ReferenceType: "PAYOUT", ReferenceID: payout.ID, IdempotencyKey: "fin:sent",
			Entries: pairOf(earnings.ID, clearing.ID, 6000000)}); err != nil {
			return err
		}
		return repo.ChangePayout(ctx, payout.ID, repository.PayoutChange{From: []string{"APPROVED"}, To: "SENT", LedgerTxnID: &sent})
	}))
	ref := "CEFT-20261130-000123"
	must(change(repository.PayoutChange{From: []string{"SENT"}, To: "PAID", BankReference: &ref}))
	p, err := repo.StaffPayout(ctx, payout.ID, false)
	if err != nil || p.Status != "PAID" || p.PaidAt == nil || p.BankReference == nil || *p.BankReference != ref ||
		p.LedgerTxnID == nil || *p.LedgerTxnID != sent || p.ApprovedBy == nil || *p.SecondApprover != staffTwo {
		t.Fatalf("paid payout: %+v %v", p, err)
	}
	var steps int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM payments.payout_status_history WHERE payout_id = $1`, payout.ID).Scan(&steps); err != nil || steps < 4 {
		t.Fatalf("status history: %d %v", steps, err)
	}

	// A reversal names what it undoes, at most once.
	reverse := func(key string) error {
		return in(func(ctx context.Context) error {
			_, err := repo.Post(ctx, repository.Posting{Type: "REVERSAL", ReferenceType: "PAYOUT", ReferenceID: payout.ID, IdempotencyKey: key,
				Reverses: &sent, Entries: pairOf(clearing.ID, earnings.ID, 100)})
			return err
		})
	}
	must(reverse("fin:rev-1"))
	if err := reverse("fin:rev-2"); err == nil {
		t.Fatal("a transaction was reversed twice")
	}

	// Refunds: the booking's charge is locked; one refund per key.
	booking := uuid.New()
	var intent repository.Intent
	must(in(func(ctx context.Context) error {
		var err error
		intent, err = repo.CreateIntent(ctx, repository.NewIntent{Ref: "PI-FIN00001", Purpose: "BOOKING", PayerID: customer, PayeeID: &driver,
			ReferenceType: "BOOKING", ReferenceID: booking, Amount: 85000, Currency: "LKR", Method: "WALLET", Status: "SUCCEEDED", IdempotencyKey: "fin:pay"})
		return err
	}))
	must(in(func(ctx context.Context) error {
		locked, err := repo.LockBookingPayment(ctx, booking)
		if err != nil || locked.ID != intent.ID {
			t.Errorf("locked payment: %+v %v", locked, err)
		}
		txn, err := repo.Post(ctx, repository.Posting{Type: "REFUND", ReferenceType: "BOOKING", ReferenceID: booking, IdempotencyKey: "booking:fin:refund",
			Entries: pairOf(bank.ID, clearing.ID, 85000)})
		if err != nil {
			return err
		}
		_, err = repo.CreateRefund(ctx, repository.NewRefund{IntentID: intent.ID, Amount: 85000, ReasonCode: "ADMIN", IdempotencyKey: "refund:fin-1", LedgerTxnID: txn})
		return err
	}))
	if err := in(func(ctx context.Context) error {
		_, err := repo.CreateRefund(ctx, repository.NewRefund{IntentID: intent.ID, Amount: 1, ReasonCode: "ADMIN", IdempotencyKey: "refund:fin-1", LedgerTxnID: sent})
		return err
	}); !errors.Is(err, repository.ErrDuplicate) {
		t.Fatalf("same refund key: %v", err)
	}
	if total, err := repo.RefundedAmount(ctx, intent.ID); err != nil || total != 85000 {
		t.Fatalf("refunded: %d %v", total, err)
	}
	if f, err := repo.RefundByKey(ctx, "refund:fin-1"); err != nil || f.Amount != 85000 || f.IntentID != intent.ID {
		t.Fatalf("by key: %+v %v", f, err)
	}
	if m, err := repo.BookingRefunds(ctx, []uuid.UUID{booking, uuid.New()}); err != nil || len(m) != 1 || m[booking] != 85000 {
		t.Fatalf("booking refunds: %v %v", m, err)
	}
	if _, err := repo.LockBookingPayment(ctx, uuid.New()); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("no payment: %v", err)
	}

	// Commission: end the open rate and add the next; an overlap is refused.
	from := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
	van := "VAN"
	must(in(func(ctx context.Context) error {
		if _, err := repo.AddRule(ctx, "SEAT_BOOKING", &van, 1500, time.Now().Add(-time.Hour)); err != nil {
			return err
		}
		open, err := repo.LockOpenRule(ctx, "SEAT_BOOKING", &van)
		if err != nil {
			return err
		}
		if err := repo.EndRule(ctx, open.ID, from); err != nil {
			return err
		}
		next, err := repo.AddRule(ctx, "SEAT_BOOKING", &van, 1200, from)
		if err != nil || next.Until != nil || !next.From.Equal(from) {
			t.Errorf("next rule: %+v %v", next, err)
		}
		return err
	}))
	if err := in(func(ctx context.Context) error {
		_, err := repo.AddRule(ctx, "SEAT_BOOKING", &van, 1300, from.Add(time.Hour))
		return err
	}); !errors.Is(err, repository.ErrOverlap) {
		t.Fatalf("overlapping rule: %v", err)
	}
	rules, err := repo.CommissionRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var vans []repository.CommissionRuleRow
	for _, r := range rules {
		if r.VehicleType != nil && *r.VehicleType == "VAN" {
			vans = append(vans, r)
		}
	}
	if len(vans) != 2 || vans[0].Until == nil || !vans[0].Until.Equal(from) || vans[1].Bps != 1200 {
		t.Fatalf("van rules: %+v", vans)
	}
	if rule, err := repo.CommissionRule(ctx, "SEAT_BOOKING", "VAN", time.Now()); err != nil || rule.Bps != 1500 {
		t.Fatalf("today's van rate: %+v %v", rule, err)
	}
	if rule, err := repo.CommissionRule(ctx, "SEAT_BOOKING", "VAN", from.Add(time.Minute)); err != nil || rule.Bps != 1200 {
		t.Fatalf("tomorrow's van rate: %+v %v", rule, err)
	}
	if _, err := repo.LockOpenRule(ctx, "PARCEL", &van); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("no open parcel van rule: %v", err)
	}
}

func account3(t *testing.T, repo *repository.Repository, ctx context.Context, driver uuid.UUID) (earnings, clearing, bank repository.Account) {
	t.Helper()
	var err error
	if earnings, err = repo.EnsureUserAccount(ctx, repository.DriverEarnings, driver, "LKR"); err != nil {
		t.Fatal(err)
	}
	if clearing, err = repo.PlatformAccount(ctx, repository.PayoutClearing, "LKR"); err != nil {
		t.Fatal(err)
	}
	if bank, err = repo.PlatformAccount(ctx, repository.PlatformBank, "LKR"); err != nil {
		t.Fatal(err)
	}
	return earnings, clearing, bank
}

func pairOf(debit, credit uuid.UUID, cents int64) []repository.Entry {
	return []repository.Entry{
		{AccountID: debit, Side: "DEBIT", Amount: cents, Currency: "LKR"},
		{AccountID: credit, Side: "CREDIT", Amount: cents, Currency: "LKR"},
	}
}

func ptr(s string) *string { return &s }

// TestWeeklySettlementAgainstPostgres: a past week is due, gets one WEEKLY payout and moves on.
func TestWeeklySettlementAgainstPostgres(t *testing.T) {
	pool := dbtest.Payments(t)
	repo := repository.New(pool)
	tx := db.Pool{Pool: pool}
	ctx := context.Background()
	in := func(fn func(ctx context.Context) error) error { return tx.InTx(ctx, fn) }
	driver := uuid.New()
	monday := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	var week uuid.UUID
	var account repository.PayoutAccount
	if err := in(func(ctx context.Context) error {
		var err error
		if week, err = repo.OpenSettlement(ctx, driver, monday, monday.AddDate(0, 0, 7)); err != nil {
			return err
		}
		account, err = repo.SavePayoutAccount(ctx, repository.NewPayoutAccount{DriverID: driver, BankCode: "7010", BranchCode: "001", Holder: "N Perera",
			NumberEnc: []byte("enc"), NumberBidx: []byte("bidx-weekly"), NumberHint: "••••7890", CoolDown: time.Hour})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	has := func(list []repository.Settlement) bool {
		for _, s := range list {
			if s.ID == week {
				return true
			}
		}
		return false
	}
	if due, err := repo.DueSettlements(ctx, monday.AddDate(0, 0, 6), 100000); err != nil || has(due) {
		t.Fatalf("due before the week ends: %v", err)
	}
	due, err := repo.DueSettlements(ctx, monday.AddDate(0, 0, 7), 100000)
	if err != nil || !has(due) {
		t.Fatalf("due: %+v %v", due, err)
	}
	if err := in(func(ctx context.Context) error {
		st, err := repo.LockSettlement(ctx, week)
		if err != nil || st.Status != "OPEN" || st.DriverID != driver || !st.PeriodEnd.Equal(monday.AddDate(0, 0, 7)) {
			t.Errorf("lock: %+v %v", st, err)
		}
		p, err := repo.CreatePayout(ctx, repository.NewPayout{Ref: "PO-WEEK0001", DriverID: driver, AccountID: account.ID, Amount: 850000,
			IdempotencyKey: "weekly:" + week.String(), SettlementID: &week})
		if err != nil || p.Kind != "WEEKLY" {
			t.Errorf("weekly payout: %+v %v", p, err)
		}
		return repo.SetSettlementStatus(ctx, week, "PAYOUT_CREATED")
	}); err != nil {
		t.Fatal(err)
	}
	if err := in(func(ctx context.Context) error {
		_, err := repo.CreatePayout(ctx, repository.NewPayout{Ref: "PO-WEEK0002", DriverID: driver, AccountID: account.ID, Amount: 1,
			IdempotencyKey: "weekly:again", SettlementID: &week})
		return err
	}); !errors.Is(err, repository.ErrDuplicate) {
		t.Fatalf("a week paid twice: %v", err)
	}
	if again, _ := repo.DueSettlements(ctx, monday.AddDate(0, 0, 7), 100000); has(again) {
		t.Fatal("still due after the payout")
	}
}
