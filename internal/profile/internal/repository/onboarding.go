package repository

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

// Errors the onboarding service acts on.
var (
	ErrNumberTaken = errors.New("profile: document number used by another account")
	ErrStale       = errors.New("profile: status changed meanwhile")
)

// DriverDocument is an NIC or driving licence.
type DriverDocument struct {
	ID              uuid.UUID
	Type            string
	Status          string
	NumberHint      string
	IssuedOn        *time.Time
	ExpiresOn       *time.Time
	RejectionReason *string
	CreatedAt       time.Time
}

// DriverDocuments returns the driver's documents except superseded ones, newest first.
func (r *Repository) DriverDocuments(ctx context.Context, driverID uuid.UUID) ([]DriverDocument, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT id, document_type_code, status, coalesce(document_number_hint, ''), issued_on, expires_on, rejection_reason, created_at
		  FROM profile.driver_documents
		 WHERE driver_user_id = $1 AND status <> 'SUPERSEDED'
		 ORDER BY created_at DESC, id`, driverID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (DriverDocument, error) {
		var d DriverDocument
		return d, r.Scan(&d.ID, &d.Type, &d.Status, &d.NumberHint, &d.IssuedOn, &d.ExpiresOn, &d.RejectionReason, &d.CreatedAt)
	})
}

// DocumentNumberTaken reports whether another driver has a live document of the type with the
// number's blind index (one NIC or licence per account, ONB-04).
func (r *Repository) DocumentNumberTaken(ctx context.Context, driverID uuid.UUID, docType string, bidx []byte) (bool, error) {
	var taken bool
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM profile.driver_documents
		                WHERE document_type_code = $2 AND document_number_bidx = $3
		                  AND status IN ('PENDING', 'APPROVED') AND driver_user_id <> $1)`, driverID, docType, bidx).Scan(&taken)
	return taken, err
}

// NewDriverDocument is a document to register with its files. The number arrives encrypted.
type NewDriverDocument struct {
	DriverID   uuid.UUID
	Type       string
	NumberEnc  []byte
	NumberBidx []byte
	NumberHint string
	IssuedOn   *time.Time
	ExpiresOn  *time.Time
	Files      []DocumentFile
}

// DocumentFile is a verified upload attached to a driver document.
type DocumentFile struct {
	Side        string // FRONT, BACK or SINGLE
	ObjectKey   string
	ContentType string
	Size        int
	SHA256      []byte
}

// AddDriverDocument supersedes the driver's live document of the same type and stores the new
// one. ErrNumberTaken when another account holds the number. Run it in a transaction.
func (r *Repository) AddDriverDocument(ctx context.Context, d NewDriverDocument) (DriverDocument, error) {
	q := db.Q(ctx, r.pool)
	if _, err := q.Exec(ctx, `
		UPDATE profile.driver_documents SET status = 'SUPERSEDED'
		 WHERE driver_user_id = $1 AND document_type_code = $2 AND status IN ('PENDING', 'APPROVED')`, d.DriverID, d.Type); err != nil {
		return DriverDocument{}, err
	}
	out := DriverDocument{Type: d.Type, Status: "PENDING", NumberHint: d.NumberHint, IssuedOn: d.IssuedOn, ExpiresOn: d.ExpiresOn}
	err := q.QueryRow(ctx, `
		INSERT INTO profile.driver_documents (driver_user_id, document_type_code, document_number_enc, document_number_bidx,
		                                      document_number_hint, issued_on, expires_on)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id, created_at`,
		d.DriverID, d.Type, d.NumberEnc, d.NumberBidx, d.NumberHint, d.IssuedOn, d.ExpiresOn).Scan(&out.ID, &out.CreatedAt)
	if c, ok := db.ConstraintError(err, db.CodeUniqueViolation); ok && c == "driver_documents_number_key" {
		return DriverDocument{}, ErrNumberTaken
	}
	if err != nil {
		return DriverDocument{}, err
	}
	for _, f := range d.Files {
		if _, err := q.Exec(ctx, `
			INSERT INTO profile.driver_document_files (document_id, side, object_key, content_type, size_bytes, sha256)
			VALUES ($1, $2, $3, $4, $5, $6)`, out.ID, f.Side, f.ObjectKey, f.ContentType, f.Size, f.SHA256); err != nil {
			return DriverDocument{}, err
		}
	}
	return out, nil
}

// SetDriverStatus moves a driver profile from one status to another; the trigger records it in
// driver_status_history. ErrStale when the profile is no longer in from.
func (r *Repository) SetDriverStatus(ctx context.Context, driverID uuid.UUID, from, to string) error {
	tag, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE profile.driver_profiles SET status = $3 WHERE user_id = $1 AND status = $2`, driverID, from, to)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrStale
	}
	return nil
}

// DriverRejection returns the reason of the driver's latest rejection, or nil.
func (r *Repository) DriverRejection(ctx context.Context, driverID uuid.UUID) (*string, error) {
	var reason *string
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT reason FROM profile.driver_status_history
		 WHERE driver_user_id = $1 AND to_status = 'REJECTED'
		 ORDER BY occurred_at DESC, id DESC LIMIT 1`, driverID).Scan(&reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return reason, err
}
