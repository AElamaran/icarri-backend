// Package repository is the fleet module's database access: vehicle types, seat layouts,
// vehicles, who may drive them, and vehicle documents with their files. Only the fleet module can
// import it. Every query is parameterised (ADR 0007).
package repository

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

// Errors the service acts on.
var (
	ErrNotFound   = errors.New("fleet: not found")
	ErrPlateTaken = errors.New("fleet: plate already registered")
	ErrStale      = errors.New("fleet: status changed meanwhile")
)

// Repository implements the fleet service's storage on PostgreSQL.
type Repository struct{ pool *pgxpool.Pool }

// New returns a Repository.
func New(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool} }

// VehicleType is a row of ref.vehicle_types.
type VehicleType struct {
	Code            string
	Name            string
	NameSi, NameTa  string
	DefaultCapacity int
	MaxCapacity     int
	SeatSelection   bool
	Active          bool
	SortOrder       int
}

const vehicleTypeColumns = `code, name_en, name_si, name_ta, default_capacity, max_capacity, seat_selection, is_active, sort_order`

func scanVehicleType(row pgx.Row) (VehicleType, error) {
	var t VehicleType
	err := row.Scan(&t.Code, &t.Name, &t.NameSi, &t.NameTa, &t.DefaultCapacity, &t.MaxCapacity, &t.SeatSelection, &t.Active, &t.SortOrder)
	if errors.Is(err, pgx.ErrNoRows) {
		return VehicleType{}, ErrNotFound
	}
	return t, err
}

// VehicleType returns a vehicle type, or ErrNotFound.
func (r *Repository) VehicleType(ctx context.Context, code string) (VehicleType, error) {
	return scanVehicleType(db.Q(ctx, r.pool).QueryRow(ctx, `SELECT `+vehicleTypeColumns+` FROM ref.vehicle_types WHERE code = $1`, code))
}

// VehicleTypes returns the active vehicle types in display order.
func (r *Repository) VehicleTypes(ctx context.Context) ([]VehicleType, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `SELECT `+vehicleTypeColumns+` FROM ref.vehicle_types WHERE is_active ORDER BY sort_order, code`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (VehicleType, error) { return scanVehicleType(r) })
}

// PlateTaken reports whether an active (not retired) vehicle has the normalised plate.
func (r *Repository) PlateTaken(ctx context.Context, normalized string) (bool, error) {
	var taken bool
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM fleet.vehicles WHERE plate_no_normalized = $1 AND status <> 'RETIRED')`, normalized).Scan(&taken)
	return taken, err
}

// TemplateLayout returns a system seat layout for the type and seat count, or ErrNotFound.
func (r *Repository) TemplateLayout(ctx context.Context, typeCode string, seats int) (uuid.UUID, error) {
	var id uuid.UUID
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT id FROM fleet.seat_layouts
		 WHERE is_template AND vehicle_type_code = $1 AND total_seats = $2
		 ORDER BY created_at LIMIT 1`, typeCode, seats).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, ErrNotFound
	}
	return id, err
}

// NewLayout is a seat layout to create.
type NewLayout struct {
	TypeCode   string
	Name       string
	TotalSeats int // bookable seats
	Rows, Cols int
	Seats      []LayoutSeat
}

// LayoutSeat is one cell of a layout. Seat 0 is the driver.
type LayoutSeat struct {
	No       int
	Label    string
	Row, Col int
	Kind     string // STANDARD, FRONT, DRIVER, CREW
	Bookable bool
}

// CreateLayout stores a layout with its seats.
func (r *Repository) CreateLayout(ctx context.Context, l NewLayout) (uuid.UUID, error) {
	q := db.Q(ctx, r.pool)
	var id uuid.UUID
	if err := q.QueryRow(ctx, `
		INSERT INTO fleet.seat_layouts (vehicle_type_code, name, total_seats, grid_rows, grid_cols)
		VALUES ($1, $2, $3, $4, $5) RETURNING id`, l.TypeCode, l.Name, l.TotalSeats, l.Rows, l.Cols).Scan(&id); err != nil {
		return uuid.Nil, err
	}
	n := len(l.Seats)
	nos, rows, cols := make([]int16, n), make([]int16, n), make([]int16, n)
	labels, kinds, bookable := make([]string, n), make([]string, n), make([]bool, n)
	for i, s := range l.Seats {
		nos[i], labels[i], rows[i], cols[i], kinds[i], bookable[i] = int16(s.No), s.Label, int16(s.Row), int16(s.Col), s.Kind, s.Bookable
	}
	_, err := q.Exec(ctx, `
		INSERT INTO fleet.seat_layout_seats (layout_id, seat_no, label, grid_row, grid_col, seat_kind, is_bookable)
		SELECT $1::uuid, * FROM unnest($2::smallint[], $3::text[], $4::smallint[], $5::smallint[], $6::text[], $7::boolean[])`,
		id, nos, labels, rows, cols, kinds, bookable)
	return id, err
}

// NewVehicle is a vehicle to register.
type NewVehicle struct {
	OwnerID         uuid.UUID
	TypeCode        string
	SeatLayoutID    *uuid.UUID
	Make, Model     string
	ModelYear       *int
	Colour          *string
	PlateNo         string
	PlateNormalized string
	Capacity        int
}

// CreateVehicle stores a DRAFT vehicle and makes the owner its driver. ErrPlateTaken when another
// active vehicle has the plate.
func (r *Repository) CreateVehicle(ctx context.Context, v NewVehicle) (uuid.UUID, error) {
	q := db.Q(ctx, r.pool)
	var id uuid.UUID
	err := q.QueryRow(ctx, `
		INSERT INTO fleet.vehicles (owner_user_id, vehicle_type_code, seat_layout_id, make, model, model_year, colour,
		                            plate_no, plate_no_normalized, passenger_capacity)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id`,
		v.OwnerID, v.TypeCode, v.SeatLayoutID, v.Make, v.Model, v.ModelYear, v.Colour, v.PlateNo, v.PlateNormalized, v.Capacity).Scan(&id)
	if c, ok := db.ConstraintError(err, db.CodeUniqueViolation); ok && c == "vehicles_plate_key" {
		return uuid.Nil, ErrPlateTaken
	}
	if err != nil {
		return uuid.Nil, err
	}
	_, err = q.Exec(ctx, `
		INSERT INTO fleet.vehicle_drivers (vehicle_id, driver_user_id, relation) VALUES ($1, $2, 'OWNER_DRIVER')`, id, v.OwnerID)
	return id, err
}

// Vehicle is a vehicle as a driver sees it.
type Vehicle struct {
	ID              uuid.UUID
	OwnerID         uuid.UUID
	TypeCode        string
	Make, Model     string
	ModelYear       *int
	Colour          *string
	PlateNo         string
	Capacity        int
	Status          string
	RejectionReason *string
	IsOwner         bool
	Layout          *Layout
	CreatedAt       time.Time
}

// Layout is a seat layout's size.
type Layout struct{ Rows, Cols, Seats int }

const vehicleColumns = `
	v.id, v.owner_user_id, v.vehicle_type_code, v.make, v.model, v.model_year, v.colour, v.plate_no,
	v.passenger_capacity, v.status, v.rejection_reason, v.owner_user_id = vd.driver_user_id,
	l.grid_rows, l.grid_cols, l.total_seats, v.created_at`

func scanVehicle(row pgx.Row) (Vehicle, error) {
	var v Vehicle
	var rows, cols, seats *int
	err := row.Scan(&v.ID, &v.OwnerID, &v.TypeCode, &v.Make, &v.Model, &v.ModelYear, &v.Colour, &v.PlateNo,
		&v.Capacity, &v.Status, &v.RejectionReason, &v.IsOwner, &rows, &cols, &seats, &v.CreatedAt)
	if rows != nil {
		v.Layout = &Layout{Rows: *rows, Cols: *cols, Seats: *seats}
	}
	return v, err
}

// Vehicles returns the vehicles the driver owns or is assigned to, newest first.
func (r *Repository) Vehicles(ctx context.Context, driverID uuid.UUID) ([]Vehicle, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT `+vehicleColumns+`
		  FROM fleet.vehicle_drivers vd
		  JOIN fleet.vehicles v ON v.id = vd.vehicle_id
		  LEFT JOIN fleet.seat_layouts l ON l.id = v.seat_layout_id
		 WHERE vd.driver_user_id = $1 AND vd.unassigned_at IS NULL AND v.status <> 'RETIRED'
		 ORDER BY v.created_at DESC, v.id`, driverID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Vehicle, error) { return scanVehicle(r) })
}

// Vehicle returns one vehicle the driver owns or is assigned to, or ErrNotFound.
func (r *Repository) Vehicle(ctx context.Context, driverID, vehicleID uuid.UUID) (Vehicle, error) {
	v, err := scanVehicle(db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT `+vehicleColumns+`
		  FROM fleet.vehicle_drivers vd
		  JOIN fleet.vehicles v ON v.id = vd.vehicle_id
		  LEFT JOIN fleet.seat_layouts l ON l.id = v.seat_layout_id
		 WHERE vd.driver_user_id = $1 AND vd.vehicle_id = $2 AND vd.unassigned_at IS NULL`, driverID, vehicleID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Vehicle{}, ErrNotFound
	}
	return v, err
}

// LayoutSeats returns the seats of the vehicle's seat layout, or none when it has no layout.
func (r *Repository) LayoutSeats(ctx context.Context, vehicleID uuid.UUID) ([]LayoutSeat, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT s.seat_no, s.label, s.grid_row, s.grid_col, s.seat_kind, s.is_bookable
		  FROM fleet.vehicles v JOIN fleet.seat_layout_seats s ON s.layout_id = v.seat_layout_id
		 WHERE v.id = $1
		 ORDER BY s.seat_no`, vehicleID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (LayoutSeat, error) {
		var s LayoutSeat
		return s, r.Scan(&s.No, &s.Label, &s.Row, &s.Col, &s.Kind, &s.Bookable)
	})
}

// Document is a vehicle document.
type Document struct {
	ID              uuid.UUID
	VehicleID       uuid.UUID
	Type            string
	Status          string
	NumberHint      *string
	ExpiresOn       *time.Time
	RejectionReason *string
	CreatedAt       time.Time
}

// Documents returns the vehicles' documents except superseded ones, newest first.
func (r *Repository) Documents(ctx context.Context, vehicleIDs []uuid.UUID) ([]Document, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT id, vehicle_id, document_type_code, status, document_number_hint, expires_on, rejection_reason, created_at
		  FROM fleet.vehicle_documents
		 WHERE vehicle_id = ANY($1::uuid[]) AND status <> 'SUPERSEDED'
		 ORDER BY created_at DESC, id`, vehicleIDs)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Document, error) {
		var d Document
		return d, r.Scan(&d.ID, &d.VehicleID, &d.Type, &d.Status, &d.NumberHint, &d.ExpiresOn, &d.RejectionReason, &d.CreatedAt)
	})
}

// NewDocument is a vehicle document to register with its files.
type NewDocument struct {
	VehicleID  uuid.UUID
	Type       string
	NumberHint string
	ExpiresOn  *time.Time
	Files      []File
}

// File is a verified upload attached to a document.
type File struct {
	Kind        string // DOCUMENT_FRONT or DOCUMENT_BACK
	ObjectKey   string
	ContentType string
	Size        int
	SHA256      []byte
}

// AddDocument supersedes the vehicle's live document of the same type and stores the new one.
// Run it in a transaction.
func (r *Repository) AddDocument(ctx context.Context, d NewDocument) (Document, error) {
	q := db.Q(ctx, r.pool)
	if _, err := q.Exec(ctx, `
		UPDATE fleet.vehicle_documents SET status = 'SUPERSEDED'
		 WHERE vehicle_id = $1 AND document_type_code = $2 AND status IN ('PENDING', 'APPROVED')`, d.VehicleID, d.Type); err != nil {
		return Document{}, err
	}
	out := Document{VehicleID: d.VehicleID, Type: d.Type, Status: "PENDING", NumberHint: &d.NumberHint, ExpiresOn: d.ExpiresOn}
	if err := q.QueryRow(ctx, `
		INSERT INTO fleet.vehicle_documents (vehicle_id, document_type_code, document_number_hint, expires_on)
		VALUES ($1, $2, $3, $4) RETURNING id, created_at`, d.VehicleID, d.Type, d.NumberHint, d.ExpiresOn).Scan(&out.ID, &out.CreatedAt); err != nil {
		return Document{}, err
	}
	for _, f := range d.Files {
		if _, err := q.Exec(ctx, `
			INSERT INTO fleet.vehicle_files (vehicle_id, vehicle_document_id, kind, object_key, content_type, size_bytes, sha256)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, d.VehicleID, out.ID, f.Kind, f.ObjectKey, f.ContentType, f.Size, f.SHA256); err != nil {
			return Document{}, err
		}
	}
	return out, nil
}

// SetStatus moves a vehicle from one status to another, clearing the rejection reason. ErrStale
// when the vehicle is no longer in from.
func (r *Repository) SetStatus(ctx context.Context, vehicleID uuid.UUID, from, to string) error {
	tag, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE fleet.vehicles SET status = $3, rejection_reason = NULL WHERE id = $1 AND status = $2`, vehicleID, from, to)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrStale
	}
	return nil
}
