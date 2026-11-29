package servicetest

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/reqctx"
	"github.com/icarri/icarri-backend/internal/profile/internal/repository"
)

// driverMeta is what staff screens show beyond repository.Driver.
type driverMeta struct {
	created, submitted, approved *time.Time
	suspendedReason              *string
}

// fileRow is a stored document file with its object key.
type fileRow struct {
	repository.FileRow
	key string
}

func (r *Repository) meta(id uuid.UUID) *driverMeta {
	m, ok := r.metas[id]
	if !ok {
		now := time.Now()
		m = &driverMeta{created: &now}
		r.metas[id] = m
	}
	return m
}

func (r *Repository) adminDriver(id uuid.UUID) (repository.AdminDriver, bool) {
	d, ok := r.Drivers[id]
	if !ok {
		return repository.AdminDriver{}, false
	}
	m := r.meta(id)
	out := repository.AdminDriver{
		UserID: id, FullName: r.Profiles[id].FullName, Status: d.Status, OperatorKind: d.OperatorKind,
		BusinessName: d.BusinessName, SubmittedAt: m.submitted, ApprovedAt: m.approved, SuspendedReason: m.suspendedReason,
		RatingAvg: d.RatingAvg, RatingCount: d.RatingCount, SortAt: *m.created,
	}
	if m.submitted != nil {
		out.SortAt = *m.submitted
	}
	if reason, ok := r.Rejections[id]; ok {
		out.RejectionReason = &reason
	}
	return out, true
}

func (r *Repository) AdminDrivers(_ context.Context, f repository.DriverFilter, after *repository.Cursor, limit int) ([]repository.AdminDriver, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []repository.AdminDriver
	for id := range r.Drivers {
		d, _ := r.adminDriver(id)
		switch {
		case f.Status != nil && d.Status != *f.Status,
			f.UserIDs != nil && !slices.Contains(f.UserIDs, id),
			f.Name != nil && !strings.Contains(strings.ToLower(d.FullName), strings.ToLower(*f.Name)),
			after != nil && !later(d.SortAt, id, after):
			continue
		}
		out = append(out, d)
	}
	slices.SortFunc(out, func(a, b repository.AdminDriver) int {
		if c := a.SortAt.Compare(b.SortAt); c != 0 {
			return c
		}
		return strings.Compare(a.UserID.String(), b.UserID.String())
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func later(at time.Time, id uuid.UUID, c *repository.Cursor) bool {
	return at.After(c.At) || at.Equal(c.At) && id.String() > c.ID.String()
}

func (r *Repository) AdminDriverByID(_ context.Context, userID uuid.UUID) (repository.AdminDriver, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.adminDriver(userID)
	if !ok {
		return repository.AdminDriver{}, repository.ErrNotFound
	}
	return d, nil
}

func (r *Repository) LockDriver(_ context.Context, userID uuid.UUID) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.Drivers[userID]
	if !ok {
		return "", repository.ErrNotFound
	}
	return d.Status, nil
}

// DecideDriver moves the driver like the database: the reason of a rejection comes from the
// request's change reason, as the status-history trigger records it.
func (r *Repository) DecideDriver(ctx context.Context, userID uuid.UUID, from []string, to string, _ uuid.UUID, suspendReason *string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.Drivers[userID]
	if !ok || !slices.Contains(from, d.Status) {
		return repository.ErrStale
	}
	d.Status = to
	r.Drivers[userID] = d
	m, now := r.meta(userID), time.Now()
	switch to {
	case "APPROVED":
		if m.approved == nil {
			m.approved = &now
		}
		m.suspendedReason = nil
	case "SUSPENDED":
		m.suspendedReason = suspendReason
	case "REJECTED":
		r.Rejections[userID] = reqctx.Reason(ctx)
	}
	return nil
}

func (r *Repository) AdminDocuments(_ context.Context, driverID uuid.UUID) ([]repository.ReviewedDocument, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []repository.ReviewedDocument
	for i := len(r.docs) - 1; i >= 0; i-- {
		d := r.docs[i]
		if d.driver != driverID {
			continue
		}
		rd := repository.ReviewedDocument{DriverDocument: d.DriverDocument, DriverID: d.driver, ReviewedAt: d.reviewedAt, Files: []repository.FileRow{}}
		for _, f := range d.files {
			rd.Files = append(rd.Files, f.FileRow)
		}
		out = append(out, rd)
	}
	return out, nil
}

func (r *Repository) LockDocument(_ context.Context, docID uuid.UUID) (uuid.UUID, string, string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range r.docs {
		if d.ID == docID {
			return d.driver, d.Type, d.Status, nil
		}
	}
	return uuid.Nil, "", "", repository.ErrNotFound
}

func (r *Repository) ReviewDocument(_ context.Context, docID uuid.UUID, to string, _ uuid.UUID, reason *string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.docs {
		if d := &r.docs[i]; d.ID == docID {
			if d.Status != "PENDING" {
				return repository.ErrStale
			}
			now := time.Now()
			d.Status, d.RejectionReason, d.reviewedAt = to, reason, &now
			return nil
		}
	}
	return repository.ErrStale
}

func (r *Repository) FileKey(_ context.Context, fileID uuid.UUID) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range r.docs {
		for _, f := range d.files {
			if f.ID == fileID {
				return f.key, nil
			}
		}
	}
	return "", repository.ErrNotFound
}

func (r *Repository) UsersByName(_ context.Context, part string, after *repository.Cursor, limit int) ([]repository.NamedUser, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []repository.NamedUser
	for id, n := range r.Profiles {
		created := *r.meta(id).created
		if !strings.Contains(strings.ToLower(n.FullName), strings.ToLower(part)) || after != nil && !later(created, id, after) {
			continue
		}
		out = append(out, repository.NamedUser{UserID: id, FullName: n.FullName, CreatedAt: created})
	}
	slices.SortFunc(out, func(a, b repository.NamedUser) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.UserID.String(), b.UserID.String())
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (r *Repository) UserFacts(_ context.Context, userID uuid.UUID) (repository.UserFacts, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n, ok := r.Profiles[userID]
	if !ok {
		return repository.UserFacts{}, repository.ErrNotFound
	}
	c := r.Customers[userID]
	f := repository.UserFacts{FullName: n.FullName, CashAllowed: c.CashPaymentAllowed}
	if d, ok := r.Drivers[userID]; ok {
		f.DriverStatus = &d.Status
	}
	return f, nil
}
