package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/identity/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/audit"
)

// Anonymiser removes a user's personal data from a module, in the caller's transaction: profile
// (names, addresses, emergency contacts), trips (name on cards, pickup and drop-off), dispatch
// (request places), chat (messages), reviews (comments), activity (their feed). Records the
// business must keep (bookings, trips, payments, ratings' stars) stay, without the person.
type Anonymiser interface {
	Anonymise(ctx context.Context, userID uuid.UUID) error
}

// UseAnonymisers sets the modules that hold personal data (they depend on identity).
func (d *Deletion) UseAnonymisers(a ...Anonymiser) { d.anonymisers = append(d.anonymisers, a...) }

// AnonymiseDue is the identity.anonymise job: accounts whose deletion grace has passed are
// anonymised, each in its own transaction. A user who signed in again in the meantime has
// cancelled the request and is skipped. An account another module still holds up (it can't
// normally happen: the account can't book while pending) stays pending and is reported.
func (d *Deletion) AnonymiseDue(ctx context.Context) error {
	due, err := d.repo.DueDeletions(ctx, d.now(), 50)
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range due {
		if err := d.anonymise(ctx, r); err != nil {
			errs = append(errs, fmt.Errorf("deletion request %s: %w", r.RequestID, err))
		}
	}
	return errors.Join(errs...)
}

func (d *Deletion) anonymise(ctx context.Context, r repository.DueDeletion) error {
	for _, b := range d.blockers {
		why, err := b.DeletionBlocker(ctx, r.UserID)
		if err != nil {
			return err
		}
		if why != "" {
			return fmt.Errorf("held up by another module (%T)", b)
		}
	}
	err := d.tx.InTx(ctx, func(ctx context.Context) error {
		// Locks the account; ErrStale when it is no longer pending (the user signed in again).
		if err := d.repo.AnonymiseUser(ctx, r.UserID); err != nil {
			return err
		}
		for _, a := range d.anonymisers {
			if err := a.Anonymise(ctx, r.UserID); err != nil {
				return fmt.Errorf("%T: %w", a, err)
			}
		}
		if err := d.repo.CompleteDeletion(ctx, r.RequestID); err != nil {
			return err
		}
		return d.audit.Record(ctx, audit.Entry{Action: "account.anonymise", TargetType: "USER", TargetID: r.UserID.String(),
			After: map[string]any{"status": "ANONYMISED"}})
	})
	if errors.Is(err, repository.ErrStale) {
		return nil
	}
	return err
}
