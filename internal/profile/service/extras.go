package service

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/pii"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/profile/internal/repository"
)

// ExtrasRepository is the storage saved addresses and emergency contacts need.
type ExtrasRepository interface {
	Anonymise(ctx context.Context, userID uuid.UUID) error
	LockProfile(ctx context.Context, userID uuid.UUID) error
	Addresses(ctx context.Context, userID uuid.UUID) ([]repository.Address, error)
	Address(ctx context.Context, userID, id uuid.UUID) (repository.Address, error)
	ClearDefaultAddress(ctx context.Context, userID uuid.UUID) error
	CreateAddress(ctx context.Context, userID uuid.UUID, f repository.AddressFields) (uuid.UUID, error)
	UpdateAddress(ctx context.Context, userID, id uuid.UUID, f repository.AddressFields) error
	DeleteAddress(ctx context.Context, userID, id uuid.UUID) (bool, error)
	Contacts(ctx context.Context, userID uuid.UUID) ([]repository.Contact, error)
	ClearPrimaryContact(ctx context.Context, userID uuid.UUID) error
	CreateContact(ctx context.Context, n repository.NewContact) (repository.Contact, error)
	DeleteContact(ctx context.Context, userID, id uuid.UUID) (bool, error)
}

// Types the handler maps to the contract.
type (
	Address       = repository.Address
	AddressFields = repository.AddressFields
	Contact       = repository.Contact
)

// Extras are saved addresses and emergency contacts (spec PROF).
type Extras struct {
	tx     db.Transactor
	repo   ExtrasRepository
	cipher Cipher
}

// NewExtras returns the service.
func NewExtras(tx db.Transactor, repo ExtrasRepository, cipher Cipher) *Extras {
	return &Extras{tx: tx, repo: repo, cipher: cipher}
}

// Limits from the spec.
const (
	maxAddresses = 10
	maxContacts  = 3
)

// contactPhoneColumn binds encrypted contact numbers to their column.
const contactPhoneColumn = "profile.emergency_contacts.phone"

// locked runs fn in a transaction holding the user's profile lock; 403 profile_incomplete before
// the user has saved their name (the rows hang off the profile).
func (x *Extras) locked(ctx context.Context, userID uuid.UUID, fn func(ctx context.Context) error) error {
	return x.tx.InTx(ctx, func(ctx context.Context) error {
		if err := x.repo.LockProfile(ctx, userID); errors.Is(err, repository.ErrNotFound) {
			return problem.ProfileIncomplete()
		} else if err != nil {
			return err
		}
		return fn(ctx)
	})
}

// Addresses returns the user's saved addresses, the default first.
func (x *Extras) Addresses(ctx context.Context, userID uuid.UUID) ([]Address, error) {
	return x.repo.Addresses(ctx, userID)
}

// normalAddress trims the fields and checks them; an empty label counts as none.
func normalAddress(f AddressFields, kind string) (AddressFields, error) {
	var errs []problem.FieldError
	if f.Text != nil {
		t := strings.TrimSpace(*f.Text)
		f.Text = &t
		if n := utf8.RuneCountInString(t); n < 3 || n > 300 {
			errs = append(errs, problem.FieldError{Field: "address_text", Code: "length", Message: "Enter the address (3 to 300 characters)."})
		}
	}
	if f.Label != nil {
		if l := strings.TrimSpace(*f.Label); l == "" {
			f.Label = nil
		} else {
			f.Label = &l
		}
	}
	if kind == "OTHER" && f.SetLabel && f.Label == nil {
		errs = append(errs, problem.FieldError{Field: "label", Code: "required", Message: "Name this place, such as Gym."})
	}
	if (f.Lat == nil) != (f.Lng == nil) {
		errs = append(errs, problem.FieldError{Field: "lat", Code: "together", Message: "Send lat and lng together."})
	}
	if len(errs) > 0 {
		return f, problem.Validation(errs...)
	}
	return f, nil
}

func addressProblem(err error) error {
	switch {
	case errors.Is(err, repository.ErrDuplicate):
		return problem.Conflict(problem.CodeConflict, "You already have an address of this kind. Edit it instead.")
	case errors.Is(err, repository.ErrNoPlace):
		return problem.Validation(problem.FieldError{Field: "place_id", Code: "not_found", Message: "There is no such place."})
	}
	return err
}

// CreateAddress saves an address: one HOME and one WORK at most (409 conflict, PROF-08), ten in
// all (422 limit_reached), a label for OTHER. A new default replaces the old one.
func (x *Extras) CreateAddress(ctx context.Context, userID uuid.UUID, f AddressFields) (Address, error) {
	f.SetLabel = true
	f, err := normalAddress(f, *f.Kind)
	if err != nil {
		return Address{}, err
	}
	var out Address
	err = x.locked(ctx, userID, func(ctx context.Context) error {
		existing, err := x.repo.Addresses(ctx, userID)
		if err != nil {
			return err
		}
		if len(existing) >= maxAddresses {
			return problem.Unprocessable(problem.CodeLimitReached, "You can save up to 10 addresses. Remove one first.")
		}
		if f.Default != nil && *f.Default {
			if err := x.repo.ClearDefaultAddress(ctx, userID); err != nil {
				return err
			}
		}
		id, err := x.repo.CreateAddress(ctx, userID, f)
		if err != nil {
			return addressProblem(err)
		}
		out, err = x.repo.Address(ctx, userID, id)
		return err
	})
	return out, err
}

// UpdateAddress edits one of the user's addresses (404 for anyone else's, PROF-07).
func (x *Extras) UpdateAddress(ctx context.Context, userID, id uuid.UUID, f AddressFields) (Address, error) {
	var out Address
	err := x.locked(ctx, userID, func(ctx context.Context) error {
		current, err := x.repo.Address(ctx, userID, id)
		if errors.Is(err, repository.ErrNotFound) {
			return problem.NotFound()
		}
		if err != nil {
			return err
		}
		if f, err = normalAddress(f, current.Kind); err != nil {
			return err
		}
		if f.Default != nil && *f.Default && !current.Default {
			if err := x.repo.ClearDefaultAddress(ctx, userID); err != nil {
				return err
			}
		}
		if err := x.repo.UpdateAddress(ctx, userID, id, f); err != nil {
			return addressProblem(err)
		}
		out, err = x.repo.Address(ctx, userID, id)
		return err
	})
	return out, err
}

// DeleteAddress removes one of the user's addresses (404 for anyone else's, PROF-07).
func (x *Extras) DeleteAddress(ctx context.Context, userID, id uuid.UUID) error {
	gone, err := x.repo.DeleteAddress(ctx, userID, id)
	if err == nil && !gone {
		return problem.NotFound()
	}
	return err
}

// Contacts returns the user's emergency contacts, the primary first.
func (x *Extras) Contacts(ctx context.Context, userID uuid.UUID) ([]Contact, error) {
	return x.repo.Contacts(ctx, userID)
}

// NewContact is an emergency contact as the user enters it.
type NewContact struct {
	FullName     string
	Relationship *string
	Phone        string // E.164, checked by the contract
	Primary      bool
}

// CreateContact adds an emergency contact: three at most (422 limit_reached), each number once
// (409 conflict, PROF-06). The first contact is the primary one; a new primary replaces the old.
func (x *Extras) CreateContact(ctx context.Context, userID uuid.UUID, in NewContact) (Contact, error) {
	in.FullName = strings.Join(strings.Fields(in.FullName), " ")
	if n := utf8.RuneCountInString(in.FullName); n < 2 || n > 120 {
		return Contact{}, problem.Validation(problem.FieldError{Field: "full_name", Code: "length", Message: "Enter their name (2 to 120 characters)."})
	}
	if in.Relationship != nil {
		if r := strings.TrimSpace(*in.Relationship); r == "" {
			in.Relationship = nil
		} else {
			in.Relationship = &r
		}
	}
	enc, err := x.cipher.Seal(in.Phone, contactPhoneColumn)
	if err != nil {
		return Contact{}, err
	}
	var out Contact
	err = x.locked(ctx, userID, func(ctx context.Context) error {
		existing, err := x.repo.Contacts(ctx, userID)
		if err != nil {
			return err
		}
		if len(existing) >= maxContacts {
			return problem.Unprocessable(problem.CodeLimitReached, "You can have up to 3 emergency contacts. Remove one first.")
		}
		primary := in.Primary || len(existing) == 0
		if primary {
			if err := x.repo.ClearPrimaryContact(ctx, userID); err != nil {
				return err
			}
		}
		out, err = x.repo.CreateContact(ctx, repository.NewContact{
			UserID: userID, FullName: in.FullName, Relationship: in.Relationship, PhoneEnc: enc,
			PhoneBidx: x.cipher.BlindIndex(pii.DomainPhone, in.Phone), PhoneHint: pii.PhoneHint(in.Phone), Primary: primary,
		})
		if errors.Is(err, repository.ErrDuplicate) {
			return problem.Conflict(problem.CodeConflict, "This number is already one of your emergency contacts.")
		}
		return err
	})
	return out, err
}

// DeleteContact removes one of the user's contacts; if it was the primary one, the oldest
// remaining contact becomes primary.
func (x *Extras) DeleteContact(ctx context.Context, userID, id uuid.UUID) error {
	return x.locked(ctx, userID, func(ctx context.Context) error {
		gone, err := x.repo.DeleteContact(ctx, userID, id)
		if err == nil && !gone {
			return problem.NotFound()
		}
		return err
	})
}

// Anonymise removes the user's names, photo, saved addresses and emergency contacts.
func (e *Extras) Anonymise(ctx context.Context, userID uuid.UUID) error {
	return e.tx.InTx(ctx, func(ctx context.Context) error { return e.repo.Anonymise(ctx, userID) })
}
