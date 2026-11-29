package service

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/identity/internal/repository"
)

// StaffAccount is an account as staff screens show it: identifiers as hints only.
type StaffAccount struct {
	Account
	CreatedAt       time.Time
	LastLoginAt     *time.Time
	SuspendedReason *string
}

// ErrWrongStatus means the account isn't in a status the change allows.
var ErrWrongStatus = errors.New("identity: account not in that status")

// StaffAccounts returns the accounts of the users; ids that don't exist are left out.
func (s *Service) StaffAccounts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]StaffAccount, error) {
	out := make(map[uuid.UUID]StaffAccount, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	users, err := s.repo.StaffUsers(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, u := range users {
		out[u.ID] = StaffAccount{
			Account:   Account{UserID: u.ID, Status: u.Status, PhoneHint: u.PhoneHint, EmailHint: u.EmailHint, Language: u.Language, Roles: u.Roles},
			CreatedAt: u.CreatedAt, LastLoginAt: u.LastLoginAt, SuspendedReason: u.SuspendedReason,
		}
	}
	return out, nil
}

// Errors Allowed returns.
var (
	ErrSessionEnded = errors.New("identity: session ended")
	ErrSuspended    = errors.New("identity: account suspended")
)

// Allowed checks that an access token's session is still open and its account may use the API,
// so logout and suspension take effect at once rather than when the token expires. It returns
// ErrNoAccount, ErrSessionEnded or ErrSuspended otherwise.
func (s *Service) Allowed(ctx context.Context, userID, sessionID uuid.UUID) error {
	status, open, err := s.repo.SessionState(ctx, userID, sessionID)
	switch {
	case errors.Is(err, repository.ErrNotFound) || status == "ANONYMISED":
		return ErrNoAccount
	case err != nil:
		return err
	case status == "SUSPENDED":
		return ErrSuspended
	case !open:
		return ErrSessionEnded
	}
	return nil
}

// Suspend suspends an active account and revokes every session, so refresh tokens stop working
// (ADM-07). It joins the caller's transaction.
func (s *Service) Suspend(ctx context.Context, userID uuid.UUID, reason string) error {
	return s.tx.InTx(ctx, func(ctx context.Context) error {
		if err := s.setStatus(ctx, userID, "ACTIVE", "SUSPENDED", &reason); err != nil {
			return err
		}
		return s.repo.RevokeUserSessions(ctx, userID, revokeSuspended)
	})
}

// Reactivate makes a suspended account active again; the user signs in afresh.
func (s *Service) Reactivate(ctx context.Context, userID uuid.UUID) error {
	return s.tx.InTx(ctx, func(ctx context.Context) error { return s.setStatus(ctx, userID, "SUSPENDED", "ACTIVE", nil) })
}

func (s *Service) setStatus(ctx context.Context, userID uuid.UUID, from, to string, reason *string) error {
	err := s.repo.SetUserStatus(ctx, userID, from, to, reason)
	if !errors.Is(err, repository.ErrStale) {
		return err
	}
	if _, err := s.repo.UserStatus(ctx, userID); errors.Is(err, repository.ErrNotFound) {
		return ErrNoAccount
	} else if err != nil {
		return err
	}
	return ErrWrongStatus
}
