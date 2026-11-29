package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/payments/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/pii"
	"github.com/icarri/icarri-backend/internal/platform/problem"
)

// Public storage types the handler maps to the contract.
type (
	PayoutAccount = repository.PayoutAccount
	Payout        = repository.Payout
)

// accountNumberColumn binds encrypted account numbers to their column (cmd/devdb uses the same).
const accountNumberColumn = "payments.payout_accounts.account_number"

// PayoutAccount returns the driver's payout bank account, or 404.
func (s *Service) PayoutAccount(ctx context.Context, driverID uuid.UUID) (PayoutAccount, error) {
	a, err := s.repo.PayoutAccount(ctx, driverID)
	if errors.Is(err, repository.ErrNotFound) {
		return PayoutAccount{}, problem.NotFound()
	}
	return a, err
}

// BankAccount is what a driver enters for payouts.
type BankAccount struct {
	BankCode, BranchCode, Holder, Number string
}

var (
	bankCode      = regexp.MustCompile(`^[0-9]{4}$`)
	branchCode    = regexp.MustCompile(`^[0-9]{3}$`)
	accountNumber = regexp.MustCompile(`^[0-9]{6,20}$`)
)

// SetPayoutAccount sets the driver's payout account. The number is stored encrypted and shown as
// its last four digits. Any change waits for finance to verify it and starts a 48-hour cool-down;
// saving the same details again changes nothing.
func (s *Service) SetPayoutAccount(ctx context.Context, driverID uuid.UUID, in BankAccount) (PayoutAccount, error) {
	in.Holder = strings.Join(strings.Fields(in.Holder), " ")
	var errs []problem.FieldError
	if !bankCode.MatchString(in.BankCode) {
		errs = append(errs, problem.FieldError{Field: "bank_code", Code: "format", Message: "Choose your bank."})
	}
	if !branchCode.MatchString(in.BranchCode) {
		errs = append(errs, problem.FieldError{Field: "branch_code", Code: "format", Message: "Enter the 3-digit branch code."})
	}
	if n := utf8.RuneCountInString(in.Holder); n < 2 || n > 120 {
		errs = append(errs, problem.FieldError{Field: "account_holder_name", Code: "length", Message: "Enter the name on the account."})
	}
	if !accountNumber.MatchString(in.Number) {
		errs = append(errs, problem.FieldError{Field: "account_number", Code: "format", Message: "Enter the account number (6 to 20 digits)."})
	}
	if len(errs) > 0 {
		return PayoutAccount{}, problem.Validation(errs...)
	}
	bidx := s.cipher.BlindIndex(pii.DomainAccount, in.Number)
	current, err := s.repo.PayoutAccount(ctx, driverID)
	switch {
	case err == nil && bytes.Equal(current.NumberBidx, bidx) && current.BankCode == in.BankCode &&
		current.BranchCode == in.BranchCode && current.Holder == in.Holder:
		return current, nil
	case err != nil && !errors.Is(err, repository.ErrNotFound):
		return PayoutAccount{}, err
	}
	enc, err := s.cipher.Seal(in.Number, accountNumberColumn)
	if err != nil {
		return PayoutAccount{}, err
	}
	var saved PayoutAccount
	err = s.tx.InTx(ctx, func(ctx context.Context) error {
		var err error
		saved, err = s.repo.SavePayoutAccount(ctx, repository.NewPayoutAccount{
			DriverID: driverID, BankCode: in.BankCode, BranchCode: in.BranchCode, Holder: in.Holder,
			NumberEnc: enc, NumberBidx: bidx, NumberHint: pii.NumberHint(in.Number), CoolDown: s.cfg.PayoutCoolDown,
		})
		if err != nil {
			return err
		}
		return s.repo.Emit(ctx, "payout_account", saved.ID, "payout_account.changed", map[string]any{"driver_id": driverID, "account_id": saved.ID})
	})
	return saved, err
}

// Payouts pages through the driver's payouts, newest first.
func (s *Service) Payouts(ctx context.Context, driverID uuid.UUID, limit int, cursor string) ([]Payout, string, error) {
	var after *repository.PayoutCursor
	if cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		at, id, ok := strings.Cut(string(raw), "|")
		if err != nil || !ok {
			return nil, "", badCursor
		}
		t, terr := time.Parse(time.RFC3339Nano, at)
		u, uerr := uuid.Parse(id)
		if terr != nil || uerr != nil {
			return nil, "", badCursor
		}
		after = &repository.PayoutCursor{CreatedAt: t, ID: u}
	}
	n := pageSize(limit)
	items, err := s.repo.Payouts(ctx, driverID, after, n+1)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(items) > n {
		items = items[:n]
		last := items[n-1]
		next = base64.RawURLEncoding.EncodeToString([]byte(last.RequestedAt.UTC().Format(time.RFC3339Nano) + "|" + last.ID.String()))
	}
	return items, next, nil
}

// RequestPayout asks for an early payout: at least the minimum (422 payout_below_minimum), to a
// verified account past its cool-down (409 payout_account_unverified), and no more than is
// available (409 payout_above_available). PAY-07, PAY-08. Finance approves it.
func (s *Service) RequestPayout(ctx context.Context, driverID uuid.UUID, amount Money, idempotencyKey string) (Payout, error) {
	if f := s.checkCurrency("amount", amount); f != nil {
		return Payout{}, problem.Validation(*f)
	}
	if amount.Cents < s.cfg.MinPayout {
		return Payout{}, problem.Unprocessable(problem.CodePayoutBelowMinimum, "The minimum payout is "+FormatLKR(s.cfg.MinPayout)+".")
	}
	key := "payout:" + driverID.String() + ":" + idempotencyKey
	if existing, err := s.repo.PayoutByKey(ctx, key); err == nil {
		if existing.Amount != amount.Cents {
			return Payout{}, idempotencyKeyReused()
		}
		return existing, nil
	} else if !errors.Is(err, repository.ErrNotFound) {
		return Payout{}, err
	}
	account, err := s.repo.PayoutAccount(ctx, driverID)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return Payout{}, problem.Conflict(problem.CodePayoutAccountUnverified, "Add your bank account before requesting a payout.")
	case err != nil:
		return Payout{}, err
	case account.Status != "VERIFIED":
		return Payout{}, problem.Conflict(problem.CodePayoutAccountUnverified, "Your bank account is waiting for verification.")
	case s.now().Before(account.AllowedAfter):
		return Payout{}, problem.Conflict(problem.CodePayoutAccountUnverified, "Your bank account was changed recently. Payouts open 48 hours after a change.")
	}

	var payout Payout
	err = s.tx.InTx(ctx, func(ctx context.Context) error {
		earnings, err := s.repo.EnsureUserAccount(ctx, repository.DriverEarnings, driverID, s.cfg.Currency)
		if err != nil {
			return err
		}
		// One request at a time per driver, so two requests can't both spend the same money.
		if err := s.repo.LockAccount(ctx, earnings.ID); err != nil {
			return err
		}
		_, available, err := s.available(ctx, driverID)
		if err != nil {
			return err
		}
		if amount.Cents > available {
			return problem.Conflict(problem.CodePayoutAboveAvailable, "You can withdraw up to "+FormatLKR(available)+" now.")
		}
		payout, err = s.repo.CreatePayout(ctx, repository.NewPayout{
			Ref: newRef("PO"), DriverID: driverID, AccountID: account.ID, Amount: amount.Cents, IdempotencyKey: key,
		})
		if err != nil {
			return err
		}
		return s.repo.Emit(ctx, "payout", payout.ID, "payout.requested", map[string]any{
			"payout_id": payout.ID, "driver_id": driverID, "amount_cents": amount.Cents, "currency": amount.Currency,
		})
	})
	if errors.Is(err, repository.ErrDuplicate) {
		return s.repo.PayoutByKey(ctx, key)
	}
	return payout, err
}
