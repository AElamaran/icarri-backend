package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/payments/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/lktime"
	"github.com/icarri/icarri-backend/internal/platform/problem"
)

// Ride is a completed ride being paid for.
type Ride struct {
	BookingID   uuid.UUID
	CustomerID  uuid.UUID
	DriverID    uuid.UUID
	Fare        Money
	ServiceType string // SEAT_BOOKING, ON_DEMAND_RIDE, PARCEL
	VehicleType string
	RouteLabel  string
	EarnedAt    time.Time
}

// Earning is a driver's earning from one ride.
type Earning = repository.Earning

// RidePayment is the result of paying for a ride.
type RidePayment struct {
	PaymentID     uuid.UUID
	WalletBalance *Money // wallet payments only
	Earning       Earning
}

var serviceTypes = map[string]bool{"SEAT_BOOKING": true, "ON_DEMAND_RIDE": true, "PARCEL": true}

func (s *Service) checkRide(r Ride) error {
	var errs []problem.FieldError
	if r.BookingID == uuid.Nil || r.CustomerID == uuid.Nil || r.DriverID == uuid.Nil {
		errs = append(errs, problem.FieldError{Field: "ride", Code: "required", Message: "Booking, customer and driver are required."})
	}
	if f := s.checkCurrency("ride.fare", r.Fare); f != nil {
		errs = append(errs, *f)
	}
	if r.Fare.Cents <= 0 {
		errs = append(errs, problem.FieldError{Field: "ride.fare", Code: "minimum", Message: "The fare must be more than zero."})
	}
	if !serviceTypes[r.ServiceType] {
		errs = append(errs, problem.FieldError{Field: "ride.service_type", Code: "enum", Message: "Unknown service type."})
	}
	if strings.TrimSpace(r.RouteLabel) == "" || r.EarnedAt.IsZero() {
		errs = append(errs, problem.FieldError{Field: "ride", Code: "required", Message: "Route and time are required."})
	}
	if len(errs) > 0 {
		return problem.Validation(errs...)
	}
	return nil
}

// week returns the Monday-to-Monday dates of the earnings week holding t (Asia/Colombo).
func week(t time.Time) (start, end time.Time) {
	day := lktime.Date(t.In(lktime.Zone))
	start = day.AddDate(0, 0, -((int(day.Weekday()) + 6) % 7))
	return start, start.AddDate(0, 0, 7)
}

// rule finds the commission rule for the ride; missing rules are a configuration error.
func (s *Service) rule(ctx context.Context, r Ride) (repository.Rule, error) {
	rule, err := s.repo.CommissionRule(ctx, r.ServiceType, r.VehicleType, r.EarnedAt)
	if errors.Is(err, repository.ErrNotFound) {
		return repository.Rule{}, fmt.Errorf("payments: no commission rule for %s at %s: finance must set one", r.ServiceType, r.EarnedAt.Format(time.RFC3339))
	}
	return rule, err
}

var alreadyPaid = problem.InvalidState("This booking is already paid.")

// PayFromWallet charges a completed ride to the customer's wallet and pays the driver the fare
// after commission (PAY-05), all in one transaction. A balance too low changes nothing (409
// insufficient_funds); a retry with the same key returns the first result (PAY-11).
func (s *Service) PayFromWallet(ctx context.Context, r Ride, idempotencyKey string) (RidePayment, error) {
	if err := s.checkRide(r); err != nil {
		return RidePayment{}, err
	}
	key := "ride:" + idempotencyKey
	if out, done, err := s.replay(ctx, r, key, "WALLET"); done || err != nil {
		return out, err
	}

	var out RidePayment
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		wallet, err := s.repo.UserAccount(ctx, repository.CustomerWallet, r.CustomerID, s.cfg.Currency)
		if errors.Is(err, repository.ErrNotFound) {
			return repository.ErrInsufficientFunds
		}
		if err != nil {
			return err
		}
		if wallet.Status != "ACTIVE" {
			return problem.InvalidState("Your wallet is frozen. Please pay by cash or contact support.")
		}
		rule, err := s.rule(ctx, r)
		if err != nil {
			return err
		}
		escrow, err := s.repo.PlatformAccount(ctx, repository.BookingEscrow, s.cfg.Currency)
		if err != nil {
			return err
		}
		revenue, err := s.repo.PlatformAccount(ctx, repository.PlatformRevenue, s.cfg.Currency)
		if err != nil {
			return err
		}
		earnings, err := s.repo.EnsureUserAccount(ctx, repository.DriverEarnings, r.DriverID, s.cfg.Currency)
		if err != nil {
			return err
		}
		fare, commission := r.Fare.Cents, Commission(r.Fare.Cents, rule.Bps)
		booking := r.BookingID.String()
		memo := r.RouteLabel
		// The fare goes through escrow, like every booking charge; the ride is complete, so it
		// is released to the driver at once and the commission taken.
		charge, err := s.repo.Post(ctx, repository.Posting{Type: "BOOKING_CHARGE", ReferenceType: "BOOKING", ReferenceID: r.BookingID,
			IdempotencyKey: "booking:" + booking + ":charge", Memo: &memo, Entries: pair(wallet.ID, escrow.ID, fare, s.cfg.Currency)})
		if err != nil {
			return err
		}
		release, err := s.repo.Post(ctx, repository.Posting{Type: "BOOKING_RELEASE", ReferenceType: "BOOKING", ReferenceID: r.BookingID,
			IdempotencyKey: "booking:" + booking + ":release", Memo: &memo, Entries: pair(escrow.ID, earnings.ID, fare, s.cfg.Currency)})
		if err != nil {
			return err
		}
		if commission > 0 {
			if _, err := s.repo.Post(ctx, repository.Posting{Type: "COMMISSION", ReferenceType: "BOOKING", ReferenceID: r.BookingID,
				IdempotencyKey: "booking:" + booking + ":commission", Entries: pair(earnings.ID, revenue.ID, commission, s.cfg.Currency)}); err != nil {
				return err
			}
		}
		if out, err = s.recordRide(ctx, r, key, "WALLET", "ONLINE", rule, commission, &charge, &release); err != nil {
			return err
		}
		if wallet, err = s.repo.UserAccount(ctx, repository.CustomerWallet, r.CustomerID, s.cfg.Currency); err != nil {
			return err
		}
		balance := s.money(wallet.Balance)
		out.WalletBalance = &balance
		return nil
	})
	switch {
	case errors.Is(err, repository.ErrInsufficientFunds):
		return RidePayment{}, problem.Conflict(problem.CodeInsufficientFunds, "Your wallet balance is too low for this ride. Top up or pay by cash.")
	case errors.Is(err, repository.ErrDuplicate), errors.Is(err, repository.ErrAlreadyPaid):
		return RidePayment{}, alreadyPaid
	}
	return out, err
}

// RecordCash records a ride the driver was paid for in cash or by bank transfer. The driver holds
// the fare, so their earning is recorded and the commission is added to what they owe, to be
// taken from their next payout (TRIP-13).
func (s *Service) RecordCash(ctx context.Context, r Ride, method, idempotencyKey string) (RidePayment, error) {
	if err := s.checkRide(r); err != nil {
		return RidePayment{}, err
	}
	if method != "CASH" && method != "BANK_TRANSFER" {
		return RidePayment{}, problem.Validation(problem.FieldError{Field: "method", Code: "enum", Message: "Choose cash or bank transfer."})
	}
	key := "cash:" + idempotencyKey
	if out, done, err := s.replay(ctx, r, key, method); done || err != nil {
		return out, err
	}

	var out RidePayment
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		rule, err := s.rule(ctx, r)
		if err != nil {
			return err
		}
		commission := Commission(r.Fare.Cents, rule.Bps)
		var due *uuid.UUID
		if commission > 0 {
			receivable, err := s.repo.EnsureUserAccount(ctx, repository.CashReceivable, r.DriverID, s.cfg.Currency)
			if err != nil {
				return err
			}
			revenue, err := s.repo.PlatformAccount(ctx, repository.PlatformRevenue, s.cfg.Currency)
			if err != nil {
				return err
			}
			txn, err := s.repo.Post(ctx, repository.Posting{Type: "CASH_COMMISSION_DUE", ReferenceType: "BOOKING", ReferenceID: r.BookingID,
				IdempotencyKey: "booking:" + r.BookingID.String() + ":cash-commission", Entries: pair(receivable.ID, revenue.ID, commission, s.cfg.Currency)})
			if err != nil {
				return err
			}
			due = &txn
		}
		out, err = s.recordRide(ctx, r, key, method, "CASH", rule, commission, due, due)
		return err
	})
	if errors.Is(err, repository.ErrDuplicate) || errors.Is(err, repository.ErrAlreadyPaid) {
		return RidePayment{}, alreadyPaid
	}
	return out, err
}

// pair is a two-entry posting: debit one account, credit the other.
func pair(debit, credit uuid.UUID, cents int64, currency string) []repository.Entry {
	return []repository.Entry{
		{AccountID: debit, Side: "DEBIT", Amount: cents, Currency: currency},
		{AccountID: credit, Side: "CREDIT", Amount: cents, Currency: currency},
	}
}

// recordRide stores the payment intent, the earning in the week's settlement and the event.
func (s *Service) recordRide(ctx context.Context, r Ride, key, method, collection string, rule repository.Rule, commission int64,
	intentTxn, earningTxn *uuid.UUID) (RidePayment, error) {
	driver := r.DriverID
	intent, err := s.repo.CreateIntent(ctx, repository.NewIntent{
		Ref: newRef("PI"), Purpose: "BOOKING", PayerID: r.CustomerID, PayeeID: &driver, ReferenceType: "BOOKING", ReferenceID: r.BookingID,
		Amount: r.Fare.Cents, Currency: r.Fare.Currency, Method: method, Status: "SUCCEEDED", IdempotencyKey: key, LedgerTxnID: intentTxn,
	})
	if err != nil {
		return RidePayment{}, err
	}
	start, end := week(r.EarnedAt)
	settlement, err := s.repo.OpenSettlement(ctx, r.DriverID, start, end)
	if err != nil {
		return RidePayment{}, err
	}
	earning, err := s.repo.AddEarning(ctx, repository.NewEarning{
		DriverID: r.DriverID, BookingID: r.BookingID, ServiceType: r.ServiceType, Collection: collection, RouteLabel: r.RouteLabel,
		Gross: r.Fare.Cents, Rule: rule, Commission: commission, EarnedAt: r.EarnedAt, SettlementID: settlement, LedgerTxnID: earningTxn,
	})
	if err != nil {
		return RidePayment{}, err
	}
	err = s.repo.Emit(ctx, "payment_intent", intent.ID, "booking.paid", map[string]any{
		"booking_id": r.BookingID, "payment_id": intent.ID, "method": method, "amount_cents": r.Fare.Cents, "currency": r.Fare.Currency,
	})
	return RidePayment{PaymentID: intent.ID, Earning: earning}, err
}

// replay returns the result of an earlier call with the same idempotency key, if there was one.
func (s *Service) replay(ctx context.Context, r Ride, key, method string) (RidePayment, bool, error) {
	intent, err := s.repo.IntentByKey(ctx, r.CustomerID, key)
	if errors.Is(err, repository.ErrNotFound) {
		return RidePayment{}, false, nil
	}
	if err != nil {
		return RidePayment{}, true, err
	}
	if intent.ReferenceID != r.BookingID || intent.Amount != r.Fare.Cents || intent.Method != method {
		return RidePayment{}, true, idempotencyKeyReused()
	}
	earning, err := s.repo.EarningByBooking(ctx, r.BookingID)
	if err != nil {
		return RidePayment{}, true, err
	}
	out := RidePayment{PaymentID: intent.ID, Earning: earning}
	if method == "WALLET" {
		wallet, err := s.repo.UserAccount(ctx, repository.CustomerWallet, r.CustomerID, s.cfg.Currency)
		if err != nil {
			return RidePayment{}, true, err
		}
		balance := s.money(wallet.Balance)
		out.WalletBalance = &balance
	}
	return out, true, nil
}
