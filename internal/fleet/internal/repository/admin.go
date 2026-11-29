package repository

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

// adminVehicleColumns is vehicleColumns for staff, who see every vehicle (no driver link).
const adminVehicleColumns = `
	v.id, v.owner_user_id, v.vehicle_type_code, v.make, v.model, v.model_year, v.colour, v.plate_no,
	v.passenger_capacity, v.status, v.rejection_reason, true,
	l.grid_rows, l.grid_cols, l.total_seats, v.created_at`

const adminVehicleFrom = ` FROM fleet.vehicles v LEFT JOIN fleet.seat_layouts l ON l.id = v.seat_layout_id`

// Cursor is the position after the last item of a page.
type Cursor struct {
	At time.Time
	ID uuid.UUID
}

func collectVehicles(rows pgx.Rows, err error) ([]Vehicle, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Vehicle, error) { return scanVehicle(r) })
}

// AdminVehicles returns vehicles for the review queue, oldest first, by status and/or normalised
// plate.
func (r *Repository) AdminVehicles(ctx context.Context, status, plate *string, after *Cursor, limit int) ([]Vehicle, error) {
	var at *time.Time
	var id *uuid.UUID
	if after != nil {
		at, id = &after.At, &after.ID
	}
	return collectVehicles(db.Q(ctx, r.pool).Query(ctx, `SELECT `+adminVehicleColumns+adminVehicleFrom+`
		 WHERE ($1::text IS NULL OR v.status = $1) AND ($2::text IS NULL OR v.plate_no_normalized = $2)
		   AND ($3::timestamptz IS NULL OR (v.created_at, v.id) > ($3, $4::uuid))
		 ORDER BY v.created_at, v.id LIMIT $5`, status, plate, at, id, limit))
}

// AdminVehicle returns any vehicle, or ErrNotFound.
func (r *Repository) AdminVehicle(ctx context.Context, id uuid.UUID) (Vehicle, error) {
	v, err := scanVehicle(db.Q(ctx, r.pool).QueryRow(ctx, `SELECT `+adminVehicleColumns+adminVehicleFrom+` WHERE v.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Vehicle{}, ErrNotFound
	}
	return v, err
}

// OwnerVehicles returns an owner's vehicles, newest first.
func (r *Repository) OwnerVehicles(ctx context.Context, ownerID uuid.UUID) ([]Vehicle, error) {
	return collectVehicles(db.Q(ctx, r.pool).Query(ctx, `SELECT `+adminVehicleColumns+adminVehicleFrom+`
		 WHERE v.owner_user_id = $1 ORDER BY v.created_at DESC, v.id`, ownerID))
}

// FileRow is a stored document file.
type FileRow struct {
	ID          uuid.UUID
	DocumentID  uuid.UUID
	ContentType string
	Size        int
}

// DocumentFiles returns the files of the documents.
func (r *Repository) DocumentFiles(ctx context.Context, documentIDs []uuid.UUID) ([]FileRow, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT id, vehicle_document_id, content_type, size_bytes FROM fleet.vehicle_files
		 WHERE vehicle_document_id = ANY($1::uuid[]) ORDER BY kind, id`, documentIDs)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (FileRow, error) {
		var f FileRow
		return f, r.Scan(&f.ID, &f.DocumentID, &f.ContentType, &f.Size)
	})
}

// FileKey returns the object key of a vehicle file, or ErrNotFound.
func (r *Repository) FileKey(ctx context.Context, fileID uuid.UUID) (string, error) {
	var key string
	err := db.Q(ctx, r.pool).QueryRow(ctx, `SELECT object_key FROM fleet.vehicle_files WHERE id = $1`, fileID).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return key, err
}

// LockDocument returns a vehicle document and locks it until the transaction ends.
func (r *Repository) LockDocument(ctx context.Context, id uuid.UUID) (Document, error) {
	var d Document
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT id, vehicle_id, document_type_code, status, document_number_hint, expires_on, rejection_reason, created_at
		  FROM fleet.vehicle_documents WHERE id = $1 FOR UPDATE`, id).Scan(
		&d.ID, &d.VehicleID, &d.Type, &d.Status, &d.NumberHint, &d.ExpiresOn, &d.RejectionReason, &d.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Document{}, ErrNotFound
	}
	return d, err
}

// ReviewDocument approves or rejects a PENDING vehicle document. ErrStale when it isn't pending.
func (r *Repository) ReviewDocument(ctx context.Context, id uuid.UUID, to string, reviewer uuid.UUID, reason *string) error {
	tag, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE fleet.vehicle_documents SET status = $2, reviewed_at = now(), reviewed_by_user_id = $3, rejection_reason = $4
		 WHERE id = $1 AND status = 'PENDING'`, id, to, reviewer, reason)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrStale
	}
	return nil
}

// DecideVehicle moves a vehicle to APPROVED (stamping who and when) or REJECTED (with the
// reason). ErrStale when it is in none of from.
func (r *Repository) DecideVehicle(ctx context.Context, id uuid.UUID, from []string, to string, staff uuid.UUID, reason *string) error {
	tag, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE fleet.vehicles
		   SET status = $3,
		       approved_at = CASE WHEN $3 = 'APPROVED' THEN now() ELSE approved_at END,
		       approved_by_user_id = CASE WHEN $3 = 'APPROVED' THEN $4 ELSE approved_by_user_id END,
		       rejection_reason = CASE WHEN $3 = 'REJECTED' THEN $5 ELSE NULL END
		 WHERE id = $1 AND status = ANY($2::text[])`, id, from, to, staff, reason)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrStale
	}
	return nil
}

// AllVehicleTypes returns every vehicle type, inactive ones too, in display order.
func (r *Repository) AllVehicleTypes(ctx context.Context) ([]VehicleType, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `SELECT `+vehicleTypeColumns+` FROM ref.vehicle_types ORDER BY sort_order, code`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (VehicleType, error) { return scanVehicleType(r) })
}

// VehicleTypeChange is an edit of a vehicle type; nil fields stay as they are.
type VehicleTypeChange struct {
	Name, NameSi, NameTa    *string
	DefaultCapacity, MaxCap *int
	SortOrder               *int
	Active                  *bool
}

// UpdateVehicleType applies the change and returns the type, or ErrNotFound.
func (r *Repository) UpdateVehicleType(ctx context.Context, code string, c VehicleTypeChange) (VehicleType, error) {
	return scanVehicleType(db.Q(ctx, r.pool).QueryRow(ctx, `
		UPDATE ref.vehicle_types
		   SET name_en = coalesce($2, name_en), name_si = coalesce($3, name_si), name_ta = coalesce($4, name_ta),
		       default_capacity = coalesce($5, default_capacity), max_capacity = coalesce($6, max_capacity),
		       sort_order = coalesce($7, sort_order), is_active = coalesce($8, is_active)
		 WHERE code = $1
		RETURNING `+vehicleTypeColumns, code, c.Name, c.NameSi, c.NameTa, c.DefaultCapacity, c.MaxCap, c.SortOrder, c.Active))
}
