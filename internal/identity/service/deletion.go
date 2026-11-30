package service

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/identity/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/audit"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/problem"
)

// DeletionBlocker is a module that can hold up an account deletion: trips (an active booking or
// trip, an unpaid ride), dispatch (a ride request, an open shift), wallet (money owed). It
// returns why the account can't be deleted yet, or "".
type DeletionBlocker interface {
	DeletionBlocker(ctx context.Context, userID uuid.UUID) (string, error)
}

// DeletionRepository is the storage account deletion needs.
type DeletionRepository interface {
	SetUserStatus(ctx context.Context, id uuid.UUID, from, to string, reason *string) error
	RevokeUserSessions(ctx context.Context, userID uuid.UUID, reason string) error
	CreateDeletionRequest(ctx context.Context, userID uuid.UUID, dueAt time.Time) error
	CurrentLegalVersions(ctx context.Context) ([]repository.LegalVersion, error)
	DueDeletions(ctx context.Context, now time.Time, limit int) ([]repository.DueDeletion, error)
	AnonymiseUser(ctx context.Context, userID uuid.UUID) error
	CompleteDeletion(ctx context.Context, requestID uuid.UUID) error
}

// Deletion handles PDPA account deletion requests (PROF-09) and the legal documents in force.
type Deletion struct {
	tx          db.Transactor
	repo        DeletionRepository
	audit       audit.Recorder
	grace       time.Duration
	blockers    []DeletionBlocker
	anonymisers []Anonymiser
	now         func() time.Time
}

// DefaultDeletionGrace is how long a deletion waits for the user to change their mind.
const DefaultDeletionGrace = 30 * 24 * time.Hour

// NewDeletion returns the service; grace 0 means DefaultDeletionGrace.
func NewDeletion(tx db.Transactor, repo DeletionRepository, rec audit.Recorder, grace time.Duration) *Deletion {
	if grace <= 0 {
		grace = DefaultDeletionGrace
	}
	return &Deletion{tx: tx, repo: repo, audit: rec, grace: grace, now: time.Now}
}

// UseBlockers sets the modules that can hold up a deletion (they depend on identity).
func (d *Deletion) UseBlockers(b ...DeletionBlocker) { d.blockers = append(d.blockers, b...) }

// RequestDeletion schedules the account's deletion: refused (409 invalid_state) while another
// module holds it up; otherwise the account is PENDING_DELETION, every session ends, and it is
// anonymised after the grace period unless the user signs in again. It returns that time.
func (d *Deletion) RequestDeletion(ctx context.Context, userID uuid.UUID) (time.Time, error) {
	for _, b := range d.blockers {
		why, err := b.DeletionBlocker(ctx, userID)
		if err != nil {
			return time.Time{}, err
		}
		if why != "" {
			return time.Time{}, problem.InvalidState(why)
		}
	}
	after := d.now().Add(d.grace).UTC().Truncate(time.Second)
	err := d.tx.InTx(ctx, func(ctx context.Context) error {
		if err := d.repo.SetUserStatus(ctx, userID, "ACTIVE", "PENDING_DELETION", nil); err != nil {
			return err
		}
		if err := d.repo.RevokeUserSessions(ctx, userID, revokeLogout); err != nil {
			return err
		}
		if err := d.repo.CreateDeletionRequest(ctx, userID, after); err != nil {
			return err
		}
		return d.audit.Record(ctx, audit.Entry{Action: "account.delete_request", TargetType: "USER", TargetID: userID.String(),
			After: map[string]any{"status": "PENDING_DELETION", "delete_after": after}})
	})
	if errors.Is(err, repository.ErrStale) {
		return time.Time{}, problem.InvalidState("This account can't be deleted in its current state.")
	}
	return after, err
}

// LegalDocuments returns the Terms of Service and Privacy Policy versions in force.
func (d *Deletion) LegalDocuments(ctx context.Context) ([]repository.LegalVersion, error) {
	return d.repo.CurrentLegalVersions(ctx)
}
