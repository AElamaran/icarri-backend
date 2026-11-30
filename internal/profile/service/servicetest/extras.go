package servicetest

import (
	"bytes"
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/profile/internal/repository"
)

// extras are saved addresses and emergency contacts, kept like the database: one HOME and one
// WORK address, one default, one primary contact, a number once per user.
type extras struct {
	addresses map[uuid.UUID][]repository.Address
	contacts  map[uuid.UUID][]contactRow
}

type contactRow struct {
	repository.Contact
	bidx []byte
}

func (r *Repository) ex() *extras {
	if r.extras == nil {
		r.extras = &extras{addresses: map[uuid.UUID][]repository.Address{}, contacts: map[uuid.UUID][]contactRow{}}
	}
	return r.extras
}

func (r *Repository) LockProfile(_ context.Context, userID uuid.UUID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.Profiles[userID]; !ok {
		return repository.ErrNotFound
	}
	return nil
}

func (r *Repository) Addresses(_ context.Context, userID uuid.UUID) ([]repository.Address, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out, rest []repository.Address
	for _, a := range r.ex().addresses[userID] {
		if a.Default {
			out = append(out, a)
		} else {
			rest = append(rest, a)
		}
	}
	return append(out, rest...), nil
}

func (r *Repository) Address(_ context.Context, userID, id uuid.UUID) (repository.Address, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range r.ex().addresses[userID] {
		if a.ID == id {
			return a, nil
		}
	}
	return repository.Address{}, repository.ErrNotFound
}

func (r *Repository) ClearDefaultAddress(_ context.Context, userID uuid.UUID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.ex().addresses[userID] {
		r.ex().addresses[userID][i].Default = false
	}
	return nil
}

// knownPlace says whether the in-memory trips places include the id (1, 2, 3, 41, 63).
func knownPlace(id *int32) bool {
	if id == nil {
		return true
	}
	switch *id {
	case 1, 2, 3, 41, 63:
		return true
	}
	return false
}

func (r *Repository) CreateAddress(_ context.Context, userID uuid.UUID, f repository.AddressFields) (uuid.UUID, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.ex().addresses[userID]
	for _, a := range list {
		if *f.Kind != "OTHER" && a.Kind == *f.Kind {
			return uuid.Nil, repository.ErrDuplicate
		}
		if a.Default && f.Default != nil && *f.Default {
			panic("servicetest: saved_addresses_default_key")
		}
	}
	if !knownPlace(f.PlaceID) {
		return uuid.Nil, repository.ErrNoPlace
	}
	a := repository.Address{ID: uuid.New(), Kind: *f.Kind, Label: f.Label, Text: *f.Text, PlaceID: f.PlaceID, Lat: *f.Lat, Lng: *f.Lng,
		Default: f.Default != nil && *f.Default, CreatedAt: time.Now()}
	r.ex().addresses[userID] = append(list, a)
	return a.ID, nil
}

func (r *Repository) UpdateAddress(_ context.Context, userID, id uuid.UUID, f repository.AddressFields) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.ex().addresses[userID]
	for i := range list {
		a := &list[i]
		if a.ID != id {
			continue
		}
		if f.SetPlace && !knownPlace(f.PlaceID) {
			return repository.ErrNoPlace
		}
		if f.SetLabel {
			a.Label = f.Label
		}
		if f.Text != nil {
			a.Text = *f.Text
		}
		if f.SetPlace {
			a.PlaceID = f.PlaceID
		}
		if f.Lat != nil && f.Lng != nil {
			a.Lat, a.Lng = *f.Lat, *f.Lng
		}
		if f.Default != nil {
			a.Default = *f.Default
		}
		return nil
	}
	return repository.ErrNotFound
}

func (r *Repository) DeleteAddress(_ context.Context, userID, id uuid.UUID) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.ex().addresses[userID]
	for i, a := range list {
		if a.ID == id {
			r.ex().addresses[userID] = append(list[:i:i], list[i+1:]...)
			return true, nil
		}
	}
	return false, nil
}

func (r *Repository) Contacts(_ context.Context, userID uuid.UUID) ([]repository.Contact, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out, rest []repository.Contact
	for _, c := range r.ex().contacts[userID] {
		if c.Primary {
			out = append(out, c.Contact)
		} else {
			rest = append(rest, c.Contact)
		}
	}
	return append(out, rest...), nil
}

func (r *Repository) ClearPrimaryContact(_ context.Context, userID uuid.UUID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.ex().contacts[userID] {
		r.ex().contacts[userID][i].Primary = false
	}
	return nil
}

func (r *Repository) CreateContact(_ context.Context, n repository.NewContact) (repository.Contact, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.ex().contacts[n.UserID] {
		if bytes.Equal(c.bidx, n.PhoneBidx) {
			return repository.Contact{}, repository.ErrDuplicate
		}
	}
	c := repository.Contact{ID: uuid.New(), FullName: n.FullName, Relationship: n.Relationship, PhoneHint: n.PhoneHint, Primary: n.Primary}
	r.ex().contacts[n.UserID] = append(r.ex().contacts[n.UserID], contactRow{Contact: c, bidx: n.PhoneBidx})
	return c, nil
}

func (r *Repository) DeleteContact(_ context.Context, userID, id uuid.UUID) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.ex().contacts[userID]
	for i, c := range list {
		if c.ID != id {
			continue
		}
		list = append(list[:i:i], list[i+1:]...)
		if c.Primary && len(list) > 0 {
			list[0].Primary = true
		}
		r.ex().contacts[userID] = list
		return true, nil
	}
	return false, nil
}

func (r *Repository) Anonymise(_ context.Context, userID uuid.UUID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.Profiles[userID]; ok {
		r.Profiles[userID] = repository.Names{FullName: "Anonymous"}
	}
	delete(r.ex().addresses, userID)
	delete(r.ex().contacts, userID)
	return nil
}
