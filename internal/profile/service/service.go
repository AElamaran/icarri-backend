// Package service holds the profile module's business rules: the signed-in user's profile and
// modes, completing the profile after the first sign-in, editing it, and becoming a driver.
package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"unicode"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/identity"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
	"github.com/icarri/icarri-backend/internal/profile/internal/repository"
)

// Repository is the storage the service needs.
type Repository interface {
	Names(ctx context.Context, userID uuid.UUID) (repository.Names, error)
	CreateProfile(ctx context.Context, userID uuid.UUID, n repository.Names) error
	UpdateNames(ctx context.Context, userID uuid.UUID, fullName *string, setPreferred bool, preferred *string) error
	Customer(ctx context.Context, userID uuid.UUID) (repository.Customer, error)
	Driver(ctx context.Context, userID uuid.UUID) (repository.Driver, error)
	CreateDriver(ctx context.Context, userID uuid.UUID, operatorKind string, businessName *string) error
	IDVerified(ctx context.Context, userID uuid.UUID) (bool, error)
	SetRating(ctx context.Context, userID uuid.UUID, role string, avg *float64, count int) error
}

// Accounts is what the service needs from the identity module.
type Accounts interface {
	Account(ctx context.Context, userID uuid.UUID) (identity.Account, error)
	UpdateContact(ctx context.Context, userID uuid.UUID, c identity.Contact) error
	GrantRole(ctx context.Context, userID uuid.UUID, role string) error
}

// Service is the profile module's business logic.
type Service struct {
	tx       db.Transactor
	repo     Repository
	accounts Accounts
}

// New returns the service.
func New(tx db.Transactor, repo Repository, accounts Accounts) *Service {
	return &Service{tx: tx, repo: repo, accounts: accounts}
}

// Me is the signed-in user as the apps see them.
type Me struct {
	ID              uuid.UUID
	FullName        *string
	PreferredName   *string
	DisplayName     string
	Initials        string
	PhoneHint       string
	EmailHint       *string
	Language        string
	Status          string
	ProfileComplete bool
	IDVerified      bool
	Roles           []string // CUSTOMER and DRIVER only
	CustomerMode    bool
	Driver          *DriverMode
	Customer        *repository.Customer
}

// DriverMode is the driver side of the profile.
type DriverMode struct {
	Status       string
	OperatorKind string
	BusinessName *string
	RatingAvg    *float64
	RatingCount  int
}

// Me returns the user's profile, roles and modes (PROF-01, PROF-02).
func (s *Service) Me(ctx context.Context, userID uuid.UUID) (Me, error) {
	acc, err := s.accounts.Account(ctx, userID)
	if errors.Is(err, identity.ErrNoAccount) {
		return Me{}, problem.NotFound()
	}
	if err != nil {
		return Me{}, err
	}
	m := Me{ID: userID, PhoneHint: acc.PhoneHint, EmailHint: acc.EmailHint, Language: acc.Language, Status: acc.Status}
	for _, r := range acc.Roles {
		if r == reqctx.RoleCustomer || r == reqctx.RoleDriver {
			m.Roles = append(m.Roles, r)
		}
	}
	if m.Roles == nil {
		m.Roles = []string{}
	}
	m.CustomerMode = slices.Contains(m.Roles, reqctx.RoleCustomer) && acc.Status == "ACTIVE"

	names, err := s.repo.Names(ctx, userID)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		m.DisplayName = acc.PhoneHint
	case err != nil:
		return Me{}, err
	default:
		m.ProfileComplete = true
		m.FullName, m.PreferredName = &names.FullName, names.PreferredName
		m.DisplayName, m.Initials = names.FullName, initials(names.FullName)
		if names.PreferredName != nil && *names.PreferredName != "" {
			m.DisplayName = *names.PreferredName
		}
		if c, err := s.repo.Customer(ctx, userID); err == nil {
			m.Customer = &c
		} else if !errors.Is(err, repository.ErrNotFound) {
			return Me{}, err
		}
	}

	if slices.Contains(m.Roles, reqctx.RoleDriver) {
		d, err := s.repo.Driver(ctx, userID)
		switch {
		case errors.Is(err, repository.ErrNotFound):
			// Signed up as a driver but hasn't saved a name yet: the profile is created then.
			m.Driver = &DriverMode{Status: "ONBOARDING", OperatorKind: "INDIVIDUAL"}
		case err != nil:
			return Me{}, err
		default:
			m.Driver = &DriverMode{Status: d.Status, OperatorKind: d.OperatorKind, BusinessName: d.BusinessName, RatingAvg: d.RatingAvg, RatingCount: d.RatingCount}
		}
	}

	if m.IDVerified, err = s.repo.IDVerified(ctx, userID); err != nil {
		return Me{}, err
	}
	return m, nil
}

// Update is a change to the profile. Set* fields say whether a nullable value is written.
type Update struct {
	FullName         *string
	SetPreferredName bool
	PreferredName    *string
	SetEmail         bool
	Email            *string
	Language         *string
}

// Update edits the profile, completing it on the first save (PROF-03, PROF-04, PROF-10, PROF-12).
func (s *Service) Update(ctx context.Context, userID uuid.UUID, u Update) (Me, error) {
	if u.FullName != nil {
		name := strings.TrimSpace(*u.FullName)
		if n := len([]rune(name)); n < 2 || n > 120 {
			return Me{}, problem.Validation(problem.FieldError{Field: "full_name", Code: "length", Message: "Enter a name of 2 to 120 characters."})
		}
		u.FullName = &name
	}
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		_, err := s.repo.Names(ctx, userID)
		complete := err == nil
		if err != nil && !errors.Is(err, repository.ErrNotFound) {
			return err
		}
		if !complete {
			if u.FullName == nil {
				return problem.Validation(problem.FieldError{Field: "full_name", Code: "required", Message: "Enter your name."})
			}
			if err := s.complete(ctx, userID, *u.FullName, u.PreferredName); err != nil {
				return err
			}
		} else if u.FullName != nil || u.SetPreferredName {
			if err := s.repo.UpdateNames(ctx, userID, u.FullName, u.SetPreferredName, u.PreferredName); err != nil {
				return err
			}
		}
		if u.SetEmail || u.Language != nil {
			return s.accounts.UpdateContact(ctx, userID, identity.Contact{SetEmail: u.SetEmail, Email: u.Email, Language: u.Language})
		}
		return nil
	})
	if err != nil {
		return Me{}, err
	}
	return s.Me(ctx, userID)
}

// complete creates the profile rows, and the driver profile for users who signed up as drivers.
func (s *Service) complete(ctx context.Context, userID uuid.UUID, fullName string, preferred *string) error {
	if err := s.repo.CreateProfile(ctx, userID, repository.Names{FullName: fullName, PreferredName: preferred}); err != nil {
		return err
	}
	acc, err := s.accounts.Account(ctx, userID)
	if err != nil {
		return err
	}
	if slices.Contains(acc.Roles, reqctx.RoleDriver) {
		return s.repo.CreateDriver(ctx, userID, "INDIVIDUAL", nil)
	}
	return nil
}

// ApplyAsDriver makes a customer a driver in ONBOARDING (PROF-05).
func (s *Service) ApplyAsDriver(ctx context.Context, userID uuid.UUID, operatorKind string, businessName *string) (Me, error) {
	if operatorKind == "BUSINESS" && (businessName == nil || strings.TrimSpace(*businessName) == "") {
		return Me{}, problem.Validation(problem.FieldError{Field: "business_name", Code: "required", Message: "Enter the business name."})
	}
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		if _, err := s.repo.Names(ctx, userID); errors.Is(err, repository.ErrNotFound) {
			return problem.ProfileIncomplete()
		} else if err != nil {
			return err
		}
		if _, err := s.repo.Driver(ctx, userID); err == nil {
			return problem.InvalidState("You already have a driver profile.")
		} else if !errors.Is(err, repository.ErrNotFound) {
			return err
		}
		if err := s.accounts.GrantRole(ctx, userID, reqctx.RoleDriver); err != nil {
			return err
		}
		return s.repo.CreateDriver(ctx, userID, operatorKind, businessName)
	})
	if err != nil {
		return Me{}, err
	}
	return s.Me(ctx, userID)
}

// Card is how a person appears to the other party of a trip.
type Card struct {
	DisplayName         string // business name for business operators, else the full name
	Verified            bool   // approved driver
	DriverRatingAvg     *float64
	DriverRatingCount   int
	CustomerRatingAvg   *float64
	CustomerRatingCount int
	CashPaymentAllowed  bool
}

// Card returns the user's card (trips keeps a copy for search results and passenger lists).
func (s *Service) Card(ctx context.Context, userID uuid.UUID) (Card, error) {
	names, err := s.repo.Names(ctx, userID)
	if errors.Is(err, repository.ErrNotFound) {
		return Card{}, problem.ProfileIncomplete()
	}
	if err != nil {
		return Card{}, err
	}
	c := Card{DisplayName: names.FullName, CashPaymentAllowed: true}
	switch d, err := s.repo.Driver(ctx, userID); {
	case err == nil:
		c.Verified, c.DriverRatingAvg, c.DriverRatingCount = d.Status == "APPROVED", d.RatingAvg, d.RatingCount
		if d.BusinessName != nil && *d.BusinessName != "" {
			c.DisplayName = *d.BusinessName
		}
	case !errors.Is(err, repository.ErrNotFound):
		return Card{}, err
	}
	switch cp, err := s.repo.Customer(ctx, userID); {
	case err == nil:
		c.CustomerRatingAvg, c.CustomerRatingCount, c.CashPaymentAllowed = cp.RatingAvg, cp.RatingCount, cp.CashPaymentAllowed
	case !errors.Is(err, repository.ErrNotFound):
		return Card{}, err
	}
	return c, nil
}

// SetRating stores a person's new average rating as a DRIVER or CUSTOMER (reviews); it joins the
// caller's transaction.
func (s *Service) SetRating(ctx context.Context, userID uuid.UUID, role string, avg *float64, count int) error {
	if role != "DRIVER" && role != "CUSTOMER" {
		return problem.Internal()
	}
	return s.tx.InTx(ctx, func(ctx context.Context) error { return s.repo.SetRating(ctx, userID, role, avg, count) })
}

// DriverApproved reports whether the user's driver profile is approved.
func (s *Service) DriverApproved(ctx context.Context, userID uuid.UUID) (bool, error) {
	d, err := s.repo.Driver(ctx, userID)
	if errors.Is(err, repository.ErrNotFound) {
		return false, nil
	}
	return err == nil && d.Status == "APPROVED", err
}

// Complete reports whether the user has saved their name (PROF-11 guard).
func (s *Service) Complete(ctx context.Context, userID uuid.UUID) (bool, error) {
	_, err := s.repo.Names(ctx, userID)
	if errors.Is(err, repository.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// initials returns up to two capital initials: "Ishan Fernando" → "IF".
func initials(name string) string {
	var out []rune
	for _, w := range strings.Fields(name) {
		r := []rune(w)[0]
		if unicode.IsLetter(r) {
			out = append(out, unicode.ToUpper(r))
		}
		if len(out) == 2 {
			break
		}
	}
	return string(out)
}
