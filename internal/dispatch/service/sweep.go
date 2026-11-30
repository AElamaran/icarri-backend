package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/dispatch/internal/repository"
)

// sweepBatch bounds one sweep; the next run continues.
const sweepBatch = 200

// Sweep is the dispatch.sweep job: it closes shifts whose heartbeat stopped (JOB-05) and
// refreshes every searching request, so offers expire, the next drivers get offers and requests
// past their 10 minutes end even when nobody polls (JOB-04). Each change is its own transaction.
func (s *Service) Sweep(ctx context.Context) error {
	cutoff := s.now().Add(-s.cfg.HeartbeatTimeout)
	stale, err := s.repo.StaleShifts(ctx, cutoff, sweepBatch)
	if err != nil {
		return err
	}
	var errs []error
	for _, sh := range stale {
		err := s.tx.InTx(ctx, func(ctx context.Context) error {
			now, err := s.repo.OpenShiftByID(ctx, sh.ID) // a heartbeat may have come in meanwhile
			if errors.Is(err, repository.ErrNotFound) || (err == nil && !now.LastSeenAt.Before(cutoff)) {
				return nil
			}
			if err != nil {
				return err
			}
			return s.repo.CloseShift(ctx, now, "HEARTBEAT_TIMEOUT")
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("shift %s: %w", sh.ID, err))
		}
	}
	ids, err := s.repo.SearchingRequests(ctx, sweepBatch)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, id := range ids {
		if err := s.tx.InTx(ctx, func(ctx context.Context) error { return s.refresh(ctx, id) }); err != nil {
			errs = append(errs, fmt.Errorf("ride request %s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// RequestFacts is what Recent Activity says about a ride request.
type RequestFacts struct {
	ID         uuid.UUID
	CustomerID uuid.UUID
	Status     string
	From, To   string
}

// RequestFacts describes a ride request for Recent Activity.
func (s *Service) RequestFacts(ctx context.Context, id uuid.UUID) (RequestFacts, error) {
	r, err := s.repo.Request(ctx, id)
	if err != nil {
		return RequestFacts{}, err
	}
	return RequestFacts{ID: r.ID, CustomerID: r.CustomerID, Status: r.Status, From: r.Pickup.Label, To: r.Dropoff.Label}, nil
}

// Anonymise blurs the places of the user's ride requests.
func (s *Service) Anonymise(ctx context.Context, userID uuid.UUID) error {
	return s.tx.InTx(ctx, func(ctx context.Context) error { return s.repo.Anonymise(ctx, userID) })
}
