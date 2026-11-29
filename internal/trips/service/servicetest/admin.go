package servicetest

import (
	"context"
	"sort"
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
