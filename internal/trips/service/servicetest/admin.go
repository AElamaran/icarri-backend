package servicetest

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/trips/internal/repository"
)

// before reports whether (at, id) comes before the cursor in a newest-first list.
func before(at time.Time, id uuid.UUID, c *repository.Cursor) bool {
	return c == nil || at.Before(c.At) || at.Equal(c.At) && id.String() < c.ID.String()
}

func (r *Repository) AdminTrips(_ context.Context, f repository.TripFilter, c *repository.Cursor, limit int) ([]repository.Trip, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []repository.Trip
	for _, t := range r.trips {
		switch {
		case f.Ref != nil && t.Ref != *f.Ref,
			f.DriverID != nil && t.DriverID != *f.DriverID,
			f.From != nil && t.DepartureAt.Before(*f.From),
			f.To != nil && !t.DepartureAt.Before(*f.To),
			!before(t.DepartureAt, t.ID, c):
			continue
		}
		out = append(out, r.view(t))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].DepartureAt.Equal(out[j].DepartureAt) {
			return out[i].DepartureAt.After(out[j].DepartureAt)
		}
		return out[i].ID.String() > out[j].ID.String()
	})
	return out[:min(len(out), limit)], nil
}

func (r *Repository) AdminBookings(_ context.Context, f repository.BookingFilter, c *repository.Cursor, limit int) ([]repository.Booking, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []repository.Booking
	for _, b := range r.bookings {
		switch {
		case f.Ref != nil && b.Ref != *f.Ref,
			f.CustomerID != nil && b.CustomerID != *f.CustomerID,
			f.TripID != nil && b.TripID != *f.TripID,
			!before(b.CreatedAt, b.ID, c):
			continue
		}
		out = append(out, r.bview(b))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID.String() > out[j].ID.String()
	})
	return out[:min(len(out), limit)], nil
}

func (r *Repository) SOSAlerts(_ context.Context, status string, c *repository.Cursor, limit int) ([]repository.SOSAlert, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []repository.SOSAlert
	for _, s := range r.sos {
		if s.Status == status && (c == nil || s.CreatedAt.After(c.At) || s.CreatedAt.Equal(c.At) && s.ID.String() > c.ID.String()) {
			out = append(out, *s)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID.String() < out[j].ID.String()
	})
	return out[:min(len(out), limit)], nil
}

func (r *Repository) SOSAlertByID(_ context.Context, id uuid.UUID) (repository.SOSAlert, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sos[id]
	if !ok {
		return repository.SOSAlert{}, repository.ErrNotFound
	}
	return *s, nil
}

func (r *Repository) AcknowledgeSOS(_ context.Context, id, staff uuid.UUID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sos[id]
	switch {
	case !ok:
		return repository.ErrNotFound
	case s.Status != "OPEN":
		return repository.ErrStale
	}
	now := time.Now()
	s.Status, s.AcknowledgedAt, s.AcknowledgedBy = "ACKNOWLEDGED", &now, &staff
	return nil
}

func (r *Repository) ResolveSOS(_ context.Context, id uuid.UUID, outcome, notes string, staff uuid.UUID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sos[id]
	switch {
	case !ok:
		return repository.ErrNotFound
	case s.Status != "OPEN" && s.Status != "ACKNOWLEDGED":
		return repository.ErrStale
	}
	now := time.Now()
	s.Status, s.Notes, s.ResolvedAt = outcome, &notes, &now
	if s.AcknowledgedAt == nil {
		s.AcknowledgedAt, s.AcknowledgedBy = &now, &staff
	}
	return nil
}

func (r *Repository) adminPlace(p place) repository.AdminPlace {
	out := repository.AdminPlace{Place: p.Place, ParentID: p.parent, Slug: p.slug, Rank: p.rank, Active: !p.inactive}
	if out.Slug == "" {
		out.Slug = strings.ToLower(strings.ReplaceAll(p.Name, " ", "-"))
	}
	out.ParentName = nil
	for _, q := range r.places {
		if p.parent != nil && q.ID == *p.parent {
			name := q.Name
			out.ParentName = &name
		}
	}
	return out
}

func (r *Repository) AdminPlaces(_ context.Context, query *string, after int32, limit int) ([]repository.AdminPlace, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []repository.AdminPlace
	sorted := slices.Clone(r.places)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	for _, p := range sorted {
		if p.ID > after && (query == nil || strings.Contains(strings.ToLower(p.Name), strings.ToLower(*query))) && len(out) < limit {
			out = append(out, r.adminPlace(p))
		}
	}
	return out, nil
}

func (r *Repository) AdminPlace(_ context.Context, id int32) (repository.AdminPlace, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.places {
		if p.ID == id {
			return r.adminPlace(p), nil
		}
	}
	return repository.AdminPlace{}, repository.ErrNotFound
}

func (r *Repository) PlaceAncestors(_ context.Context, id int32) ([]int32, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []int32
	for next := &id; next != nil; {
		var found *place
		for i := range r.places {
			if r.places[i].ID == *next {
				found = &r.places[i]
			}
		}
		if found == nil || slices.Contains(out, found.ID) {
			break
		}
		out = append(out, found.ID)
		next = found.parent
	}
	return out, nil
}

func (r *Repository) CreatePlace(_ context.Context, f repository.PlaceFields) (int32, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var id int32
	for _, p := range r.places {
		if p.slug == *f.Slug || strings.EqualFold(strings.ReplaceAll(p.Name, " ", "-"), *f.Slug) {
			return 0, repository.ErrDuplicate
		}
		id = max(id, p.ID)
	}
	id++
	p := place{Place: repository.Place{ID: id, Name: *f.Name, NameSi: f.NameSi, NameTa: f.NameTa, Kind: *f.Kind, Lat: *f.Lat, Lng: *f.Lng},
		parent: f.ParentID, slug: *f.Slug}
	if f.Rank != nil {
		p.rank = *f.Rank
	}
	r.places = append(r.places, p)
	return id, nil
}

func (r *Repository) UpdatePlace(_ context.Context, id int32, f repository.PlaceFields) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.places {
		p := &r.places[i]
		if p.ID != id {
			continue
		}
		if f.Name != nil {
			p.Name = *f.Name
		}
		if f.SetNameSi {
			p.NameSi = f.NameSi
		}
		if f.SetNameTa {
			p.NameTa = f.NameTa
		}
		if f.SetParent {
			p.parent = f.ParentID
		}
		if f.Lat != nil && f.Lng != nil {
			p.Lat, p.Lng = *f.Lat, *f.Lng
		}
		if f.Rank != nil {
			p.rank = *f.Rank
		}
		if f.Active != nil {
			p.inactive = !*f.Active
		}
		return nil
	}
	return repository.ErrNotFound
}

func (r *Repository) UnpaidBookings(_ context.Context, customerID uuid.UUID) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, b := range r.bookings {
		if b.CustomerID == customerID && b.Status == "COMPLETED" && (b.PaymentStatus == "PENDING" || b.PaymentStatus == "FAILED") {
			n++
		}
	}
	return n, nil
}

func (r *Repository) Anonymise(_ context.Context, userID uuid.UUID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.Cards[userID]; ok {
		c.DisplayName = "Anonymous"
		r.Cards[userID] = c
	}
	for _, b := range r.bookings {
		if b.CustomerID == userID {
			b.Pickup, b.Dropoff = nil, nil
			if b.CancelledBy != nil && *b.CancelledBy == "CUSTOMER" {
				b.CancelReason = nil
			}
		}
	}
	return nil
}
