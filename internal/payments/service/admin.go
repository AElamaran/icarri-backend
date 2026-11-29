package service

import (
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/payments/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/audit"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// AdminRepository is the storage the finance side needs.
type AdminRepository interface {
	PayoutQueue(ctx context.Context, statuses []string, after *repository.PayoutCursor, limit int) ([]repository.StaffPayout, error)
	StaffPayout(ctx context.Context, id uuid.UUID, lock bool) (repository.StaffPayout, error)
	ChangePayout(ctx context.Context, id uuid.UUID, c repository.PayoutChange) error
	PayoutAccountByID(ctx context.Context, id uuid.UUID) (repository.PayoutAccount, error)
	VerifyAccount(ctx context.Context, id, staff uuid.UUID) (repository.PayoutAccount, error)
	LockBookingPayment(ctx context.Context, bookingID uuid.UUID) (repository.Intent, error)
	RefundByKey(ctx context.Context, key string) (repository.Refund, error)
	RefundedAmount(ctx context.Context, intentID uuid.UUID) (int64, error)
	CreateRefund(ctx context.Context, n repository.NewRefund) (repository.Refund, error)
	BookingRefunds(ctx context.Context, bookingIDs []uuid.UUID) (map[uuid.UUID]int64, error)
	CommissionRules(ctx context.Context) ([]repository.CommissionRuleRow, error)
	LockOpenRule(ctx context.Context, serviceType string, vehicleType *string) (repository.CommissionRuleRow, error)
	EndRule(ctx context.Context, id uuid.UUID, at time.Time) error
	AddRule(ctx context.Context, serviceType string, vehicleType *string, bps int, from time.Time) (repository.CommissionRuleRow, error)
}

// Finance types the handler maps to the contract.
type (
	CommissionRule = repository.CommissionRuleRow
)

// StaffPayout is a payout as finance sees it.
type StaffPayout struct {
	repository.StaffPayout
	NeedsSecond bool // above the two-person threshold and waiting for the second approval
}

// Payout statuses finance works with.
const (
	payoutRequested       = "REQUESTED"
	payoutPendingApproval = "PENDING_APPROVAL"
	payoutApproved        = "APPROVED"
	payoutSent            = "SENT"
	payoutPaid            = "PAID"
	payoutFailed          = "FAILED"
)

var payoutStatuses = []string{payoutRequested, payoutPendingApproval, payoutApproved, payoutSent, payoutPaid, payoutFailed, "CANCELLED"}

func (s *Service) staffView(p repository.StaffPayout) StaffPayout {
	waiting := p.Status == payoutRequested || p.Status == payoutPendingApproval
	return StaffPayout{StaffPayout: p, NeedsSecond: waiting && p.Amount > s.cfg.SecondApprovalAbove && p.SecondApprover == nil}
}

func decodePayoutCursor(cursor string) (*repository.PayoutCursor, error) {
	if cursor == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	at, id, ok := strings.Cut(string(raw), "|")
	if err != nil || !ok {
		return nil, badCursor
	}
	t, terr := time.Parse(time.RFC3339Nano, at)
	u, uerr := uuid.Parse(id)
	if terr != nil || uerr != nil {
		return nil, badCursor
	}
	return &repository.PayoutCursor{CreatedAt: t, ID: u}, nil
}

func encodePayoutCursor(at time.Time, id uuid.UUID) string {
	return base64.RawURLEncoding.EncodeToString([]byte(at.UTC().Format(time.RFC3339Nano) + "|" + id.String()))
}

func checkText(field, value string, min, max int, message string) (string, error) {
	v := strings.TrimSpace(value)
	if n := utf8.RuneCountInString(v); n < min || n > max {
		return "", problem.Validation(problem.FieldError{Field: field, Code: "length", Message: message})
	}
	return v, nil
}

// PayoutQueue lists payouts for finance, oldest first: in the status, or waiting for approval.
func (s *Service) PayoutQueue(ctx context.Context, status string, limit int, cursor string) ([]StaffPayout, string, error) {
	statuses := []string{payoutRequested, payoutPendingApproval}
	if status != "" {
		if !slices.Contains(payoutStatuses, status) {
			return nil, "", problem.Validation(problem.FieldError{Field: "status", Code: "enum", Message: "Unknown status."})
		}
		statuses = []string{status}
	}
	after, err := decodePayoutCursor(cursor)
	if err != nil {
		return nil, "", err
	}
	n := pageSize(limit)
	rows, err := s.repo.PayoutQueue(ctx, statuses, after, n+1)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(rows) > n {
		rows = rows[:n]
		next = encodePayoutCursor(rows[n-1].RequestedAt, rows[n-1].ID)
	}
	out := make([]StaffPayout, len(rows))
	for i, p := range rows {
		out[i] = s.staffView(p)
	}
	return out, next, nil
}

// payoutAction runs a change to one payout, locked, with its audit entry, in one transaction.
func (s *Service) payoutAction(ctx context.Context, id uuid.UUID, action string, reason *string,
	change func(ctx context.Context, p repository.StaffPayout) (string, error)) (StaffPayout, error) {
	if reason != nil {
		ctx = reqctx.WithReason(ctx, *reason)
	}
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		p, err := s.repo.StaffPayout(ctx, id, true)
		if errors.Is(err, repository.ErrNotFound) {
			return problem.NotFound()
		}
		if err != nil {
			return err
		}
		to, err := change(ctx, p)
		if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, audit.Entry{Action: action, TargetType: "PAYOUT", TargetID: id.String(), Reason: reason,
			Before: map[string]string{"status": p.Status}, After: map[string]string{"status": to}}); err != nil {
			return err
		}
		return s.repo.Emit(ctx, "payout", id, "payout."+strings.ToLower(to), map[string]any{
			"payout_id": id, "driver_id": p.DriverID, "amount_cents": p.Amount, "currency": s.cfg.Currency, "status": to,
		})
	})
	if errors.Is(err, repository.ErrStale) {
		return StaffPayout{}, problem.InvalidState("This payout changed meanwhile. Reload and try again.")
	}
	if err != nil {
		return StaffPayout{}, err
	}
	p, err := s.repo.StaffPayout(ctx, id, false)
	return s.staffView(p), err
}

// ApprovePayout approves a payout. Above the threshold (Rs. 50,000) it needs two different
// approvers: the first moves it to PENDING_APPROVAL, and the same person again gets 409
// second_approver_required (ADM-08, PAY-09). Nobody approves their own payout.
func (s *Service) ApprovePayout(ctx context.Context, id, staff uuid.UUID) (StaffPayout, error) {
	return s.payoutAction(ctx, id, "payout.approve", nil, func(ctx context.Context, p repository.StaffPayout) (string, error) {
		if p.DriverID == staff {
			return "", problem.Forbidden()
		}
		switch {
		case p.Status == payoutRequested && p.Amount > s.cfg.SecondApprovalAbove:
			return payoutPendingApproval, s.repo.ChangePayout(ctx, id, repository.PayoutChange{From: []string{payoutRequested}, To: payoutPendingApproval, Approver: &staff})
		case p.Status == payoutRequested:
			return payoutApproved, s.repo.ChangePayout(ctx, id, repository.PayoutChange{From: []string{payoutRequested}, To: payoutApproved, Approver: &staff})
		case p.Status == payoutPendingApproval && p.ApprovedBy != nil && *p.ApprovedBy == staff:
			return "", problem.Conflict(problem.CodeSecondApproverRequired, "A different finance approver must approve this payout too.")
		case p.Status == payoutPendingApproval:
			return payoutApproved, s.repo.ChangePayout(ctx, id, repository.PayoutChange{From: []string{payoutPendingApproval}, To: payoutApproved, Second: &staff})
		}
		return "", problem.InvalidState("Only a requested payout can be approved.")
	})
}

// MarkPayoutSent records that the bank transfer was initiated: the amount moves from the
// driver's earnings to the payout clearing account, so it can't be paid out twice.
func (s *Service) MarkPayoutSent(ctx context.Context, id, staff uuid.UUID) (StaffPayout, error) {
	return s.payoutAction(ctx, id, "payout.mark_sent", nil, func(ctx context.Context, p repository.StaffPayout) (string, error) {
		if p.Status != payoutApproved {
			return "", problem.InvalidState("Only an approved payout can be sent.")
		}
		earnings, err := s.repo.UserAccount(ctx, repository.DriverEarnings, p.DriverID, s.cfg.Currency)
		if errors.Is(err, repository.ErrNotFound) {
			return "", problem.Conflict(problem.CodePayoutAboveAvailable, "The driver has no earnings to pay out.")
		}
		if err != nil {
			return "", err
		}
		clearing, err := s.repo.PlatformAccount(ctx, repository.PayoutClearing, s.cfg.Currency)
		if err != nil {
			return "", err
		}
		txn, err := s.repo.Post(ctx, repository.Posting{Type: "PAYOUT", ReferenceType: "PAYOUT", ReferenceID: id,
			IdempotencyKey: "payout:" + id.String() + ":sent", Entries: pair(earnings.ID, clearing.ID, p.Amount, s.cfg.Currency)})
		if errors.Is(err, repository.ErrInsufficientFunds) {
			return "", problem.Conflict(problem.CodePayoutAboveAvailable, "The driver's earnings no longer cover this payout.")
		}
		if err != nil {
			return "", err
		}
		return payoutSent, s.repo.ChangePayout(ctx, id, repository.PayoutChange{From: []string{payoutApproved}, To: payoutSent, LedgerTxnID: &txn})
	})
}

// MarkPayoutPaid records the bank's confirmation and its reference; the clearing account is
// settled against the platform's bank account.
func (s *Service) MarkPayoutPaid(ctx context.Context, id, staff uuid.UUID, bankReference string) (StaffPayout, error) {
	ref, err := checkText("bank_reference", bankReference, 3, 60, "Enter the bank's transfer reference.")
	if err != nil {
		return StaffPayout{}, err
	}
	return s.payoutAction(ctx, id, "payout.mark_paid", nil, func(ctx context.Context, p repository.StaffPayout) (string, error) {
		if p.Status != payoutSent {
			return "", problem.InvalidState("Only a sent payout can be marked paid.")
		}
		clearing, err := s.repo.PlatformAccount(ctx, repository.PayoutClearing, s.cfg.Currency)
		if err != nil {
			return "", err
		}
		bank, err := s.repo.PlatformAccount(ctx, repository.PlatformBank, s.cfg.Currency)
		if err != nil {
			return "", err
		}
		if _, err := s.repo.Post(ctx, repository.Posting{Type: "PAYOUT_SETTLED", ReferenceType: "PAYOUT", ReferenceID: id,
			IdempotencyKey: "payout:" + id.String() + ":paid", Memo: &ref, Entries: pair(clearing.ID, bank.ID, p.Amount, s.cfg.Currency)}); err != nil {
			return "", err
		}
		return payoutPaid, s.repo.ChangePayout(ctx, id, repository.PayoutChange{From: []string{payoutSent}, To: payoutPaid, BankReference: &ref})
	})
}

// MarkPayoutFailed records a failed transfer. A sent payout's posting is reversed, so the amount
// returns to the driver's available earnings.
func (s *Service) MarkPayoutFailed(ctx context.Context, id, staff uuid.UUID, reason string) (StaffPayout, error) {
	why, err := checkText("reason", reason, 3, 500, "Give a reason (3 to 500 characters).")
	if err != nil {
		return StaffPayout{}, err
	}
	return s.payoutAction(ctx, id, "payout.mark_failed", &why, func(ctx context.Context, p repository.StaffPayout) (string, error) {
		if p.Status != payoutApproved && p.Status != payoutSent {
			return "", problem.InvalidState("Only an approved or sent payout can fail.")
		}
		if p.Status == payoutSent && p.LedgerTxnID != nil {
			earnings, err := s.repo.UserAccount(ctx, repository.DriverEarnings, p.DriverID, s.cfg.Currency)
			if err != nil {
				return "", err
			}
			clearing, err := s.repo.PlatformAccount(ctx, repository.PayoutClearing, s.cfg.Currency)
			if err != nil {
				return "", err
			}
			if _, err := s.repo.Post(ctx, repository.Posting{Type: "REVERSAL", ReferenceType: "PAYOUT", ReferenceID: id, Reverses: p.LedgerTxnID,
				IdempotencyKey: "payout:" + id.String() + ":reversal", Memo: &why, Entries: pair(clearing.ID, earnings.ID, p.Amount, s.cfg.Currency)}); err != nil {
				return "", err
			}
		}
		return payoutFailed, s.repo.ChangePayout(ctx, id, repository.PayoutChange{From: []string{payoutApproved, payoutSent}, To: payoutFailed, FailureReason: &why})
	})
}

// VerifyPayoutAccount marks a driver's bank account as verified; payouts to it open after its
// cool-down. Nobody verifies their own account.
func (s *Service) VerifyPayoutAccount(ctx context.Context, accountID, staff uuid.UUID) (PayoutAccount, error) {
	var out PayoutAccount
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		a, err := s.repo.PayoutAccountByID(ctx, accountID)
		if errors.Is(err, repository.ErrNotFound) {
			return problem.NotFound()
		}
		if err != nil {
			return err
		}
		if a.OwnerID == staff {
			return problem.Forbidden()
		}
		if out, err = s.repo.VerifyAccount(ctx, accountID, staff); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, audit.Entry{Action: "payout_account.verify", TargetType: "PAYOUT_ACCOUNT", TargetID: accountID.String(),
			Before: map[string]string{"status": a.Status}, After: map[string]string{"status": out.Status}}); err != nil {
			return err
		}
		return s.repo.Emit(ctx, "payout_account", accountID, "payout_account.verified", map[string]any{"account_id": accountID, "driver_id": a.OwnerID})
	})
	if errors.Is(err, repository.ErrStale) {
		return PayoutAccount{}, problem.InvalidState("This account isn't waiting for verification.")
	}
	return out, err
}

// Refund is the result of refunding a booking.
type Refund struct {
	ID            uuid.UUID
	Refunded      Money
	WalletBalance Money
}

var alreadyRefunded = problem.Conflict(problem.CodeConflict, "This booking has already been refunded.")

// RefundBooking refunds a wallet-paid booking to the customer's wallet: once, and at most the
// amount paid (ADM-10). The platform bears it: the refund comes out of platform revenue, and the
// driver's earning stands. A retry with the same key returns the first result.
func (s *Service) RefundBooking(ctx context.Context, bookingID uuid.UUID, amount Money, reason string, staff uuid.UUID, idempotencyKey string) (Refund, error) {
	if f := s.checkCurrency("amount", amount); f != nil {
		return Refund{}, problem.Validation(*f)
	}
	if amount.Cents <= 0 {
		return Refund{}, problem.Validation(problem.FieldError{Field: "amount", Code: "range", Message: "Enter an amount above zero."})
	}
	why, err := checkText("reason", reason, 3, 500, "Give a reason (3 to 500 characters).")
	if err != nil {
		return Refund{}, err
	}
	key := "refund:" + bookingID.String() + ":" + idempotencyKey
	if r, done, err := s.refundReplay(ctx, key, amount); done || err != nil {
		return r, err
	}
	var out Refund
	err = s.tx.InTx(reqctx.WithReason(ctx, why), func(ctx context.Context) error {
		intent, err := s.repo.LockBookingPayment(ctx, bookingID)
		if errors.Is(err, repository.ErrNotFound) {
			return problem.Conflict(problem.CodeConflict, "This booking has no payment to refund.")
		}
		if err != nil {
			return err
		}
		if intent.Method != "WALLET" {
			return problem.Conflict(problem.CodeConflict, "Only wallet payments can be refunded to the wallet.")
		}
		if refunded, err := s.repo.RefundedAmount(ctx, intent.ID); err != nil {
			return err
		} else if refunded > 0 {
			return alreadyRefunded
		}
		if amount.Cents > intent.Amount {
			return problem.Validation(problem.FieldError{Field: "amount", Code: "range", Message: "Refund at most the amount paid, " + FormatLKR(intent.Amount) + "."})
		}
		wallet, err := s.repo.EnsureUserAccount(ctx, repository.CustomerWallet, intent.PayerID, s.cfg.Currency)
		if err != nil {
			return err
		}
		revenue, err := s.repo.PlatformAccount(ctx, repository.PlatformRevenue, s.cfg.Currency)
		if err != nil {
			return err
		}
		// One refund per booking, also in the ledger: the key is the booking's.
		txn, err := s.repo.Post(ctx, repository.Posting{Type: "REFUND", ReferenceType: "BOOKING", ReferenceID: bookingID,
			IdempotencyKey: "booking:" + bookingID.String() + ":refund", Memo: &why, Entries: pair(revenue.ID, wallet.ID, amount.Cents, s.cfg.Currency)})
		if errors.Is(err, repository.ErrDuplicate) {
			return alreadyRefunded
		}
		if err != nil {
			return err
		}
		refund, err := s.repo.CreateRefund(ctx, repository.NewRefund{IntentID: intent.ID, Amount: amount.Cents, ReasonCode: "ADMIN", IdempotencyKey: key, LedgerTxnID: txn})
		if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, audit.Entry{Action: "booking.refund", TargetType: "BOOKING", TargetID: bookingID.String(), Reason: &why,
			After: map[string]any{"refund_id": refund.ID, "amount_cents": amount.Cents, "currency": amount.Currency}}); err != nil {
			return err
		}
		if err := s.repo.Emit(ctx, "refund", refund.ID, "booking.refunded", map[string]any{
			"booking_id": bookingID, "refund_id": refund.ID, "amount_cents": amount.Cents, "currency": amount.Currency,
		}); err != nil {
			return err
		}
		if wallet, err = s.repo.UserAccount(ctx, repository.CustomerWallet, intent.PayerID, s.cfg.Currency); err != nil {
			return err
		}
		out = Refund{ID: refund.ID, Refunded: amount, WalletBalance: s.money(wallet.Balance)}
		return nil
	})
	if errors.Is(err, repository.ErrDuplicate) { // the same key, concurrently
		r, _, err := s.refundReplay(ctx, key, amount)
		return r, err
	}
	return out, err
}

// refundReplay returns the result of an earlier refund with the key, if there was one.
func (s *Service) refundReplay(ctx context.Context, key string, amount Money) (Refund, bool, error) {
	r, err := s.repo.RefundByKey(ctx, key)
	if errors.Is(err, repository.ErrNotFound) {
		return Refund{}, false, nil
	}
	if err != nil {
		return Refund{}, true, err
	}
	if r.Amount != amount.Cents {
		return Refund{}, true, idempotencyKeyReused()
	}
	out := Refund{ID: r.ID, Refunded: amount}
	return out, true, nil
}

// BookingRefunds returns the refunded total of each of the bookings that has a refund.
func (s *Service) BookingRefunds(ctx context.Context, bookingIDs []uuid.UUID) (map[uuid.UUID]Money, error) {
	out := map[uuid.UUID]Money{}
	if len(bookingIDs) == 0 {
		return out, nil
	}
	totals, err := s.repo.BookingRefunds(ctx, bookingIDs)
	if err != nil {
		return nil, err
	}
	for id, cents := range totals {
		out[id] = s.money(cents)
	}
	return out, nil
}

// CommissionRules lists every commission rate, past, current and scheduled.
func (s *Service) CommissionRules(ctx context.Context) ([]CommissionRule, error) {
	return s.repo.CommissionRules(ctx)
}

// ScheduleCommissionRule starts a rate at a future time for the service and vehicle type (nil:
// every type) and ends the open-ended rate then. History is never rewritten: a rate scheduled
// after an already scheduled one is refused (409 conflict).
func (s *Service) ScheduleCommissionRule(ctx context.Context, serviceType string, vehicleType *string, bps int, from time.Time, staff uuid.UUID) (CommissionRule, error) {
	var errs []problem.FieldError
	if !serviceTypes[serviceType] {
		errs = append(errs, problem.FieldError{Field: "service_type", Code: "enum", Message: "Choose a service."})
	}
	if bps < 0 || bps > 10000 {
		errs = append(errs, problem.FieldError{Field: "rate_bps", Code: "range", Message: "The rate is 0 to 10000 basis points (0% to 100%)."})
	}
	if !from.After(s.now()) {
		errs = append(errs, problem.FieldError{Field: "effective_from", Code: "future", Message: "Rates start in the future; past rates never change."})
	}
	if len(errs) > 0 {
		return CommissionRule{}, problem.Validation(errs...)
	}
	var out CommissionRule
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		before := map[string]any{}
		open, err := s.repo.LockOpenRule(ctx, serviceType, vehicleType)
		switch {
		case err == nil:
			if !open.From.Before(from) {
				return problem.Conflict(problem.CodeConflict, "A later rate is already scheduled from "+open.From.UTC().Format(time.RFC3339)+".")
			}
			if err := s.repo.EndRule(ctx, open.ID, from); err != nil {
				return err
			}
			before["rate_bps"], before["rule_id"] = open.Bps, open.ID
		case !errors.Is(err, repository.ErrNotFound):
			return err
		}
		if out, err = s.repo.AddRule(ctx, serviceType, vehicleType, bps, from); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, audit.Entry{Action: "commission_rule.schedule", TargetType: "COMMISSION_RULE", TargetID: out.ID.String(),
			Before: before, After: map[string]any{"rate_bps": bps, "effective_from": from.UTC()}}); err != nil {
			return err
		}
		return s.repo.Emit(ctx, "commission_rule", out.ID, "commission_rule.scheduled", map[string]any{
			"rule_id": out.ID, "service_type": serviceType, "vehicle_type": vehicleType, "rate_bps": bps, "effective_from": from.UTC(),
		})
	})
	if errors.Is(err, repository.ErrOverlap) {
		return CommissionRule{}, problem.Conflict(problem.CodeConflict, "This rate overlaps another rate for the same service.")
	}
	return out, err
}

// AuditLog reads the service's audit entries, newest first (the Core API merges them with its own).
func (s *Service) AuditLog(ctx context.Context, f audit.Filter, before *audit.Cursor, limit int) ([]audit.Stored, error) {
	return s.audit.Read(ctx, f, before, min(max(limit, 1), 101))
}
