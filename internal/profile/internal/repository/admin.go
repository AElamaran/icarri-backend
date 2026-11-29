package repository

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

// AdminDriver is a driver as staff see them.
type AdminDriver struct {
	UserID             uuid.UUID
	FullName           string
	Status             string
	OperatorKind       string
	BusinessName       *string
	SubmittedAt        *time.Time // the latest move to PENDING_REVIEW
	ApprovedAt         *time.Time
	SuspendedReason    *string
	RejectionReason    *string // the latest rejection's reason
	RatingAvg          *float64
	RatingCount        int
	CompletedTripCount int
	SortAt             time.Time // queue position: submitted, else created
}

const adminDriverSelect = `
	WITH d AS (
	    SELECT dp.user_id, up.full_name, dp.status, dp.operator_kind, dp.business_name,
	           (SELECT max(h.occurred_at) FROM profile.driver_status_history h
	             WHERE h.driver_user_id = dp.user_id AND h.to_status = 'PENDING_REVIEW') AS submitted_at,
	           dp.approved_at, dp.suspended_reason,
	           (SELECT h.reason FROM profile.driver_status_history h
	             WHERE h.driver_user_id = dp.user_id AND h.to_status = 'REJECTED' ORDER BY h.occurred_at DESC, h.id DESC LIMIT 1) AS rejection_reason,
	           dp.rating_avg::float8 AS rating_avg, dp.rating_count, dp.completed_trip_count, dp.created_at
	      FROM profile.driver_profiles dp JOIN profile.user_profiles up ON up.user_id = dp.user_id)
	SELECT user_id, full_name, status, operator_kind, business_name, submitted_at, approved_at, suspended_reason,
	       rejection_reason, rating_avg, rating_count, completed_trip_count, coalesce(submitted_at, created_at)
	  FROM d`

func scanAdminDriver(row pgx.Row) (AdminDriver, error) {
	var d AdminDriver
	err := row.Scan(&d.UserID, &d.FullName, &d.Status, &d.OperatorKind, &d.BusinessName, &d.SubmittedAt, &d.ApprovedAt,
		&d.SuspendedReason, &d.RejectionReason, &d.RatingAvg, &d.RatingCount, &d.CompletedTripCount, &d.SortAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return AdminDriver{}, ErrNotFound
	}
	return d, err
}

// DriverFilter narrows the driver list.
type DriverFilter struct {
	Status  *string
	UserIDs []uuid.UUID // nil: any; from an exact phone search
	Name    *string     // part of the full name
}

// Cursor is the position after the last item of a page.
type Cursor struct {
	At time.Time
	ID uuid.UUID
}

// AdminDrivers returns drivers for the review queue, longest waiting first.
func (r *Repository) AdminDrivers(ctx context.Context, f DriverFilter, after *Cursor, limit int) ([]AdminDriver, error) {
	var at *time.Time
	var id *uuid.UUID
	if after != nil {
		at, id = &after.At, &after.ID
	}
	var name *string
	if f.Name != nil {
		n := "%" + likeEscape(*f.Name) + "%"
		name = &n
	}
	rows, err := db.Q(ctx, r.pool).Query(ctx, adminDriverSelect+`
		 WHERE ($1::text IS NULL OR status = $1)
		   AND ($2::uuid[] IS NULL OR user_id = ANY($2))
		   AND ($3::text IS NULL OR full_name ILIKE $3)
		   AND ($4::timestamptz IS NULL OR (coalesce(submitted_at, created_at), user_id) > ($4, $5::uuid))
		 ORDER BY coalesce(submitted_at, created_at), user_id
		 LIMIT $6`, f.Status, f.UserIDs, name, at, id, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (AdminDriver, error) { return scanAdminDriver(r) })
}

func likeEscape(s string) string {
	out := make([]rune, 0, len(s))
	for _, c := range s {
		if c == '\\' || c == '%' || c == '_' {
			out = append(out, '\\')
		}
		out = append(out, c)
	}
	return string(out)
}

// AdminDriverByID returns one driver, or ErrNotFound.
func (r *Repository) AdminDriverByID(ctx context.Context, userID uuid.UUID) (AdminDriver, error) {
	return scanAdminDriver(db.Q(ctx, r.pool).QueryRow(ctx, adminDriverSelect+` WHERE user_id = $1`, userID))
}

// LockDriver locks a driver profile until the transaction ends and returns its status.
func (r *Repository) LockDriver(ctx context.Context, userID uuid.UUID) (string, error) {
	var status string
	err := db.Q(ctx, r.pool).QueryRow(ctx, `SELECT status FROM profile.driver_profiles WHERE user_id = $1 FOR UPDATE`, userID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return status, err
}

// DecideDriver moves a driver from one of the statuses to another: APPROVED stamps who and when
// (a reinstatement keeps the first approval), SUSPENDED records the reason. The reason of a
// rejection goes to driver_status_history through the request's change reason. ErrStale when
// the driver is in none of from.
func (r *Repository) DecideDriver(ctx context.Context, userID uuid.UUID, from []string, to string, staff uuid.UUID, suspendReason *string) error {
	tag, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE profile.driver_profiles
		   SET status = $3,
		       approved_at = CASE WHEN $3 = 'APPROVED' THEN coalesce(approved_at, now()) ELSE approved_at END,
		       approved_by_user_id = CASE WHEN $3 = 'APPROVED' THEN coalesce(approved_by_user_id, $4) ELSE approved_by_user_id END,
		       suspended_at = CASE WHEN $3 = 'SUSPENDED' THEN now() WHEN $3 = 'APPROVED' THEN NULL ELSE suspended_at END,
		       suspended_reason = CASE WHEN $3 = 'SUSPENDED' THEN $5 WHEN $3 = 'APPROVED' THEN NULL ELSE suspended_reason END
		 WHERE user_id = $1 AND status = ANY($2::text[])`, userID, from, to, staff, suspendReason)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrStale
	}
	return nil
}

// ReviewedDocument is a driver document with its review and files, for staff.
type ReviewedDocument struct {
	DriverDocument
	DriverID   uuid.UUID
	ReviewedAt *time.Time
	Files      []FileRow
}

// FileRow is a stored document file.
type FileRow struct {
	ID          uuid.UUID
	ContentType string
	Size        int
}

// AdminDocuments returns every document of the driver, newest first, with its files.
func (r *Repository) AdminDocuments(ctx context.Context, driverID uuid.UUID) ([]ReviewedDocument, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT d.id, d.driver_user_id, d.document_type_code, d.status, coalesce(d.document_number_hint, ''), d.issued_on, d.expires_on,
		       d.rejection_reason, d.reviewed_at, d.created_at
		  FROM profile.driver_documents d
		 WHERE d.driver_user_id = $1
		 ORDER BY d.created_at DESC, d.id`, driverID)
	if err != nil {
		return nil, err
	}
	docs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ReviewedDocument, error) {
		var d ReviewedDocument
		return d, r.Scan(&d.ID, &d.DriverID, &d.Type, &d.Status, &d.NumberHint, &d.IssuedOn, &d.ExpiresOn,
			&d.RejectionReason, &d.ReviewedAt, &d.CreatedAt)
	})
	if err != nil || len(docs) == 0 {
		return docs, err
	}
	ids := make([]uuid.UUID, len(docs))
	index := map[uuid.UUID]int{}
	for i, d := range docs {
		ids[i], index[d.ID] = d.ID, i
		docs[i].Files = []FileRow{}
	}
	frows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT id, document_id, content_type, size_bytes FROM profile.driver_document_files
		 WHERE document_id = ANY($1::uuid[]) ORDER BY side, id`, ids)
	if err != nil {
		return nil, err
	}
	defer frows.Close()
	for frows.Next() {
		var f FileRow
		var doc uuid.UUID
		if err := frows.Scan(&f.ID, &doc, &f.ContentType, &f.Size); err != nil {
			return nil, err
		}
		docs[index[doc]].Files = append(docs[index[doc]].Files, f)
	}
	return docs, frows.Err()
}

// LockDocument returns a driver document's owner and status, locked until the transaction ends.
func (r *Repository) LockDocument(ctx context.Context, docID uuid.UUID) (driverID uuid.UUID, docType, status string, err error) {
	err = db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT driver_user_id, document_type_code, status FROM profile.driver_documents WHERE id = $1 FOR UPDATE`, docID).Scan(&driverID, &docType, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, "", "", ErrNotFound
	}
	return driverID, docType, status, err
}

// ReviewDocument approves or rejects a PENDING driver document. ErrStale when it isn't pending.
func (r *Repository) ReviewDocument(ctx context.Context, docID uuid.UUID, to string, reviewer uuid.UUID, reason *string) error {
	tag, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE profile.driver_documents SET status = $2, reviewed_at = now(), reviewed_by_user_id = $3, rejection_reason = $4
		 WHERE id = $1 AND status = 'PENDING'`, docID, to, reviewer, reason)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrStale
	}
	return nil
}

// FileKey returns the object key of a driver document file, or ErrNotFound.
func (r *Repository) FileKey(ctx context.Context, fileID uuid.UUID) (string, error) {
	var key string
	err := db.Q(ctx, r.pool).QueryRow(ctx, `SELECT object_key FROM profile.driver_document_files WHERE id = $1`, fileID).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return key, err
}
