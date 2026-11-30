package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/icarri/icarri-backend/internal/payments/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/lktime"
)

// Settlement is a driver's week of earnings.
type Settlement = repository.Settlement

// WeeklyPayouts is the payouts.weekly job ("weekly automatic payouts run on Mondays"). Every week
// that has ended (Monday 00:00, Sri Lanka time) is settled once. When the driver's available
// earnings reach the minimum payout and their bank account is verified and past its cool-down,
// a WEEKLY payout request for the whole available amount goes to finance, who approve it like an
// early one; otherwise the money stays available and the week is marked CALCULATED. Each week is
// its own transaction.
func (s *Service) WeeklyPayouts(ctx context.Context) error {
	due, err := s.repo.DueSettlements(ctx, lktime.Today(s.now()), 100)
	if err != nil {
		return err
	}
	var errs []error
	for _, st := range due {
		if err := s.tx.InTx(ctx, func(ctx context.Context) error { return s.settle(ctx, st) }); err != nil {
			errs = append(errs, fmt.Errorf("settlement %s: %w", st.ID, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Service) settle(ctx context.Context, st Settlement) error {
	st, err := s.repo.LockSettlement(ctx, st.ID)
	if err != nil || st.Status != "OPEN" {
		return err
	}
	earnings, err := s.repo.EnsureUserAccount(ctx, repository.DriverEarnings, st.DriverID, s.cfg.Currency)
	if err != nil {
		return err
	}
	// The same lock as an early payout request, so the two can't spend the same money.
	if err := s.repo.LockAccount(ctx, earnings.ID); err != nil {
		return err
	}
	_, available, err := s.available(ctx, st.DriverID)
	if err != nil {
		return err
	}
	account, err := s.repo.PayoutAccount(ctx, st.DriverID)
	reason := ""
	switch {
	case available < s.cfg.MinPayout:
		reason = "BELOW_MINIMUM"
	case errors.Is(err, repository.ErrNotFound):
		reason = "NO_PAYOUT_ACCOUNT"
	case err != nil:
		return err
	case account.Status != "VERIFIED" || s.now().Before(account.AllowedAfter):
		reason = "PAYOUT_ACCOUNT_NOT_READY"
	}
	if reason != "" {
		if err := s.repo.SetSettlementStatus(ctx, st.ID, "CALCULATED"); err != nil {
			return err
		}
		return s.repo.Emit(ctx, "settlement", st.ID, "settlement.carried_over", map[string]any{
			"settlement_id": st.ID, "driver_id": st.DriverID, "reason": reason, "available_cents": available, "currency": s.cfg.Currency,
		})
	}
	id := st.ID
	payout, err := s.repo.CreatePayout(ctx, repository.NewPayout{
		Ref: newRef("PO"), DriverID: st.DriverID, AccountID: account.ID, Amount: available,
		IdempotencyKey: "weekly:" + st.ID.String(), SettlementID: &id,
	})
	if err != nil {
		return err
	}
	if err := s.repo.SetSettlementStatus(ctx, st.ID, "PAYOUT_CREATED"); err != nil {
		return err
	}
	return s.repo.Emit(ctx, "payout", payout.ID, "payout.requested", map[string]any{
		"payout_id": payout.ID, "driver_id": st.DriverID, "amount_cents": available, "currency": s.cfg.Currency, "kind": "WEEKLY",
	})
}
