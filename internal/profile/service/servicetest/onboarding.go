package servicetest

import (
	"bytes"
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/profile/internal/repository"
)

// doc is a stored driver document; like the database, one live (PENDING or APPROVED) document
// per driver and type, and one live holder per number.
type doc struct {
	repository.DriverDocument
	driver     uuid.UUID
	bidx       []byte
	reviewedAt *time.Time
	files      []fileRow
}

func live(status string) bool { return status == "PENDING" || status == "APPROVED" }

func (r *Repository) DriverDocuments(_ context.Context, driverID uuid.UUID) ([]repository.DriverDocument, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []repository.DriverDocument
	for i := len(r.docs) - 1; i >= 0; i-- {
		if d := r.docs[i]; d.driver == driverID && d.Status != "SUPERSEDED" {
			out = append(out, d.DriverDocument)
		}
	}
	return out, nil
}

func (r *Repository) DocumentNumberTaken(_ context.Context, driverID uuid.UUID, docType string, bidx []byte) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.numberTaken(driverID, docType, bidx), nil
}

func (r *Repository) numberTaken(driverID uuid.UUID, docType string, bidx []byte) bool {
	for _, d := range r.docs {
		if d.driver != driverID && d.Type == docType && live(d.Status) && bytes.Equal(d.bidx, bidx) {
			return true
		}
	}
	return false
}

func (r *Repository) AddDriverDocument(_ context.Context, n repository.NewDriverDocument) (repository.DriverDocument, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.numberTaken(n.DriverID, n.Type, n.NumberBidx) {
		return repository.DriverDocument{}, repository.ErrNumberTaken
	}
	for i, d := range r.docs {
		if d.driver == n.DriverID && d.Type == n.Type && live(d.Status) {
			r.docs[i].Status = "SUPERSEDED"
		}
	}
	d := repository.DriverDocument{ID: uuid.New(), Type: n.Type, Status: "PENDING", NumberHint: n.NumberHint,
		IssuedOn: n.IssuedOn, ExpiresOn: n.ExpiresOn, CreatedAt: time.Now()}
	files := make([]fileRow, len(n.Files))
	for i, f := range n.Files {
		files[i] = fileRow{FileRow: repository.FileRow{ID: uuid.New(), ContentType: f.ContentType, Size: f.Size}, key: f.ObjectKey}
	}
	r.docs = append(r.docs, doc{DriverDocument: d, driver: n.DriverID, bidx: n.NumberBidx, files: files})
	r.Files = append(r.Files, n.Files...)
	return d, nil
}

// SetDocumentStatus sets a document's status and rejection reason directly (tests).
func (r *Repository) SetDocumentStatus(id uuid.UUID, status string, reason *string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.docs {
		if r.docs[i].ID == id {
			r.docs[i].Status, r.docs[i].RejectionReason = status, reason
		}
	}
}

func (r *Repository) SetDriverStatus(_ context.Context, driverID uuid.UUID, from, to string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.Drivers[driverID]
	if !ok || d.Status != from {
		return repository.ErrStale
	}
	d.Status = to
	r.Drivers[driverID] = d
	if to == "PENDING_REVIEW" {
		now := time.Now()
		r.meta(driverID).submitted = &now
	}
	return nil
}

func (r *Repository) DriverRejection(_ context.Context, driverID uuid.UUID) (*string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if reason, ok := r.Rejections[driverID]; ok {
		return &reason, nil
	}
	return nil, nil
}
