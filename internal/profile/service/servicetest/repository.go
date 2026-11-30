// Package servicetest provides an in-memory profile repository for tests.
package servicetest

import (
	"context"
	"sync"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/profile/internal/repository"
)

// Repository is an in-memory profile repository.
type Repository struct {
	mu        sync.Mutex
	Profiles  map[uuid.UUID]repository.Names
	Customers map[uuid.UUID]repository.Customer
	Drivers   map[uuid.UUID]repository.Driver
	Verified  map[uuid.UUID]bool

	// Onboarding.
	docs       []doc
	Files      []repository.DocumentFile
	Rejections map[uuid.UUID]string // driver → reason of the latest rejection

	// Staff review.
	metas map[uuid.UUID]*driverMeta

	extras *extras // saved addresses and emergency contacts
}

// NewRepository returns an empty repository.
func NewRepository() *Repository {
	return &Repository{
		Profiles: map[uuid.UUID]repository.Names{}, Customers: map[uuid.UUID]repository.Customer{},
		Drivers: map[uuid.UUID]repository.Driver{}, Verified: map[uuid.UUID]bool{},
		Rejections: map[uuid.UUID]string{}, metas: map[uuid.UUID]*driverMeta{},
	}
}

func (r *Repository) Names(_ context.Context, id uuid.UUID) (repository.Names, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n, ok := r.Profiles[id]
	if !ok {
		return repository.Names{}, repository.ErrNotFound
	}
	return n, nil
}

func (r *Repository) CreateProfile(_ context.Context, id uuid.UUID, n repository.Names) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Profiles[id] = n
	r.Customers[id] = repository.Customer{CashPaymentAllowed: true}
	r.meta(id)
	return nil
}

func (r *Repository) UpdateNames(_ context.Context, id uuid.UUID, full *string, setPreferred bool, preferred *string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.Profiles[id]
	if full != nil {
		n.FullName = *full
	}
	if setPreferred {
		n.PreferredName = preferred
	}
	r.Profiles[id] = n
	return nil
}

func (r *Repository) Customer(_ context.Context, id uuid.UUID) (repository.Customer, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.Customers[id]
	if !ok {
		return repository.Customer{}, repository.ErrNotFound
	}
	return c, nil
}

func (r *Repository) Driver(_ context.Context, id uuid.UUID) (repository.Driver, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.Drivers[id]
	if !ok {
		return repository.Driver{}, repository.ErrNotFound
	}
	return d, nil
}

func (r *Repository) SetRating(_ context.Context, id uuid.UUID, role string, avg *float64, count int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if role == "DRIVER" {
		d := r.Drivers[id]
		d.RatingAvg, d.RatingCount = avg, count
		r.Drivers[id] = d
		return nil
	}
	c := r.Customers[id]
	c.RatingAvg, c.RatingCount = avg, count
	r.Customers[id] = c
	return nil
}

// ApproveDriver approves a driver profile, as staff review would (tests).
func (r *Repository) ApproveDriver(id uuid.UUID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	d := r.Drivers[id]
	d.Status = "APPROVED"
	r.Drivers[id] = d
}

func (r *Repository) CreateDriver(_ context.Context, id uuid.UUID, kind string, business *string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Drivers[id] = repository.Driver{Status: "ONBOARDING", OperatorKind: kind, BusinessName: business}
	r.meta(id)
	return nil
}

func (r *Repository) IDVerified(_ context.Context, id uuid.UUID) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.Verified[id], nil
}
