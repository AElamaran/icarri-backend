package service

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/identity/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/pii"
	"github.com/icarri/icarri-backend/internal/platform/problem"
)

// Account is what other modules may know about a user's identity.
type Account struct {
	UserID    uuid.UUID
	Status    string // ACTIVE, SUSPENDED, PENDING_DELETION
	PhoneHint string
	EmailHint *string
	Language  string
	Roles     []string
}

// ErrNoAccount means the user doesn't exist.
var ErrNoAccount = errors.New("identity: no such account")

// Account returns a user's identity data.
// UserByPhone finds a user by exact phone number through the blind index; the number is never
// compared in clear (ADM-11).
func (s *Service) UserByPhone(ctx context.Context, phone string) (uuid.UUID, bool, error) {
	u, err := s.repo.UserByPhoneIndex(ctx, s.pii.BlindIndex(pii.DomainPhone, phone))
	if errors.Is(err, repository.ErrNotFound) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, err
	}
	return u.ID, true, nil
}

// Phone returns the user's phone number in E.164, for showing to the other party of an active
// booking. Callers must not log or store it.
func (s *Service) Phone(ctx context.Context, userID uuid.UUID) (string, error) {
	enc, err := s.repo.PhoneEnc(ctx, userID)
	if errors.Is(err, repository.ErrNotFound) {
		return "", ErrNoAccount
	}
	if err != nil {
		return "", err
	}
	return s.pii.Open(enc, columnPhone)
}

func (s *Service) Account(ctx context.Context, userID uuid.UUID) (Account, error) {
	u, err := s.repo.UserByID(ctx, userID)
	if errors.Is(err, repository.ErrNotFound) {
		return Account{}, ErrNoAccount
	}
	if err != nil {
		return Account{}, err
	}
	roles, err := s.repo.ActiveRoles(ctx, userID)
	if err != nil {
		return Account{}, err
	}
	return Account{UserID: u.ID, Status: u.Status, PhoneHint: u.PhoneHint, EmailHint: u.EmailHint, Language: u.Language, Roles: roles}, nil
}

// Contact is a change to email and language; nil fields stay as they are.
type Contact struct {
	SetEmail bool    // true to change the email
	Email    *string // the new email, or nil to remove it
	Language *string
}

// UpdateContact changes email and language. It joins the caller's transaction.
func (s *Service) UpdateContact(ctx context.Context, userID uuid.UUID, c Contact) error {
	var email *repository.Email
	if c.SetEmail {
		email = &repository.Email{}
		if c.Email != nil {
			addr := strings.ToLower(strings.TrimSpace(*c.Email))
			enc, err := s.pii.Seal(addr, columnEmail)
			if err != nil {
				return err
			}
			hint := pii.EmailHint(addr)
			email = &repository.Email{Enc: enc, Bidx: s.pii.BlindIndex(pii.DomainEmail, addr), Hint: &hint}
		}
	}
	err := s.repo.UpdateContact(ctx, userID, email, c.Language)
	if _, dup := db.ConstraintError(err, db.CodeUniqueViolation); dup {
		return problem.Conflict(problem.CodeConflict, "This email is already used by another account.")
	}
	return err
}

// GrantRole gives the user a role (the driver application uses it).
func (s *Service) GrantRole(ctx context.Context, userID uuid.UUID, role string) error {
	return s.repo.GrantRole(ctx, userID, role)
}

// Permissions lists the user's permission codes (staff screens).
func (s *Service) Permissions(ctx context.Context, userID uuid.UUID) ([]string, error) {
	return s.repo.Permissions(ctx, userID)
}
