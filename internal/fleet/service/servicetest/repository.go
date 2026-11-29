// Package servicetest provides an in-memory fleet repository for tests. It enforces the same
// uniqueness rules as the database: one active vehicle per plate, one live document per type.
package servicetest

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/fleet/internal/repository"
)

// Repository is an in-memory fleet repository.
type Repository struct {
	mu        sync.Mutex
	Types     map[string]repository.VehicleType
	Templates map[uuid.UUID]bool // layout ids that are system templates
	Layouts   map[uuid.UUID]repository.NewLayout
	vehicles  map[uuid.UUID]*row
	documents []repository.Document
	Files     []repository.File
	fileRows  []fileRow
	now       func() time.Time
}

type fileRow struct {
	repository.FileRow
	key string
}

type row struct {
	repository.Vehicle
	layout  *uuid.UUID
	plate   string
	seq     int // insertion order, newest last
	drivers map[uuid.UUID]bool
}

// NewRepository returns a repository with the vehicle types of the reference data.
func NewRepository() *Repository {
	return &Repository{
		Types: map[string]repository.VehicleType{
			"BIKE":          {Code: "BIKE", Name: "Bike", DefaultCapacity: 1, MaxCapacity: 1, Active: true},
			"THREE_WHEELER": {Code: "THREE_WHEELER", Name: "3-Wheeler", DefaultCapacity: 3, MaxCapacity: 3, Active: true},
			"CAR":           {Code: "CAR", Name: "Car", DefaultCapacity: 4, MaxCapacity: 6, Active: true},
			"VAN":           {Code: "VAN", Name: "Van", DefaultCapacity: 14, MaxCapacity: 18, SeatSelection: true, Active: true},
			"BUS":           {Code: "BUS", Name: "Bus", DefaultCapacity: 45, MaxCapacity: 60, SeatSelection: true, Active: true},
		},
		Templates: map[uuid.UUID]bool{}, Layouts: map[uuid.UUID]repository.NewLayout{},
		vehicles: map[uuid.UUID]*row{}, now: time.Now,
	}
}

// AddTemplate stores a system seat layout, as the seeds do (tests).
func (r *Repository) AddTemplate(l repository.NewLayout) uuid.UUID {
	r.mu.Lock()
	defer r.mu.Unlock()
	id := uuid.New()
	r.Layouts[id], r.Templates[id] = l, true
	return id
}

// AddVehicle stores a vehicle directly, as seeds or staff actions would (tests).
func (r *Repository) AddVehicle(v repository.Vehicle, plate string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.vehicles[v.ID] = &row{Vehicle: v, plate: plate, seq: len(r.vehicles), drivers: map[uuid.UUID]bool{v.OwnerID: true}}
}

func (r *Repository) VehicleType(_ context.Context, code string) (repository.VehicleType, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.Types[code]
	if !ok {
		return repository.VehicleType{}, repository.ErrNotFound
	}
	return t, nil
}

func (r *Repository) VehicleTypes(context.Context) ([]repository.VehicleType, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []repository.VehicleType
	for _, code := range []string{"BIKE", "THREE_WHEELER", "CAR", "VAN", "BUS"} {
		if r.Types[code].Active {
			out = append(out, r.Types[code])
		}
	}
	return out, nil
}

func (r *Repository) AllVehicleTypes(context.Context) ([]repository.VehicleType, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []repository.VehicleType
	for _, code := range []string{"BIKE", "THREE_WHEELER", "CAR", "VAN", "BUS"} {
		out = append(out, r.Types[code])
	}
	return out, nil
}

func (r *Repository) UpdateVehicleType(_ context.Context, code string, c repository.VehicleTypeChange) (repository.VehicleType, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.Types[code]
	if !ok {
		return repository.VehicleType{}, repository.ErrNotFound
	}
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = *v
		}
	}
	set(&t.Name, c.Name)
	set(&t.NameSi, c.NameSi)
	set(&t.NameTa, c.NameTa)
	for _, f := range []struct {
		dst *int
		v   *int
	}{{&t.DefaultCapacity, c.DefaultCapacity}, {&t.MaxCapacity, c.MaxCap}, {&t.SortOrder, c.SortOrder}} {
		if f.v != nil {
			*f.dst = *f.v
		}
	}
	if c.Active != nil {
		t.Active = *c.Active
	}
	r.Types[code] = t
	return t, nil
}

func (r *Repository) PlateTaken(_ context.Context, plate string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.plateTaken(plate), nil
}

func (r *Repository) plateTaken(plate string) bool {
	for _, v := range r.vehicles {
		if v.plate == plate && v.Status != "RETIRED" {
			return true
		}
	}
	return false
}

func (r *Repository) TemplateLayout(_ context.Context, typeCode string, seats int) (uuid.UUID, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id := range r.Templates {
		if l := r.Layouts[id]; l.TypeCode == typeCode && l.TotalSeats == seats {
			return id, nil
		}
	}
	return uuid.Nil, repository.ErrNotFound
}

func (r *Repository) CreateLayout(_ context.Context, l repository.NewLayout) (uuid.UUID, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id := uuid.New()
	r.Layouts[id] = l
	return id, nil
}

func (r *Repository) CreateVehicle(_ context.Context, v repository.NewVehicle) (uuid.UUID, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.plateTaken(v.PlateNormalized) {
		return uuid.Nil, repository.ErrPlateTaken
	}
	id := uuid.New()
	out := repository.Vehicle{
		ID: id, OwnerID: v.OwnerID, TypeCode: v.TypeCode, Make: v.Make, Model: v.Model, ModelYear: v.ModelYear,
		Colour: v.Colour, PlateNo: v.PlateNo, Capacity: v.Capacity, Status: "DRAFT", CreatedAt: r.now(),
	}
	if v.SeatLayoutID != nil {
		l := r.Layouts[*v.SeatLayoutID]
		out.Layout = &repository.Layout{Rows: l.Rows, Cols: l.Cols, Seats: l.TotalSeats}
	}
	r.vehicles[id] = &row{Vehicle: out, layout: v.SeatLayoutID, plate: v.PlateNormalized, seq: len(r.vehicles), drivers: map[uuid.UUID]bool{v.OwnerID: true}}
	return id, nil
}

func (r *Repository) view(v *row, driverID uuid.UUID) repository.Vehicle {
	out := v.Vehicle
	out.IsOwner = v.OwnerID == driverID
	return out
}

func (r *Repository) Vehicles(_ context.Context, driverID uuid.UUID) ([]repository.Vehicle, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var rows []*row
	for _, v := range r.vehicles {
		if v.drivers[driverID] && v.Status != "RETIRED" {
			rows = append(rows, v)
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].seq > rows[j].seq })
	out := make([]repository.Vehicle, len(rows))
	for i, v := range rows {
		out[i] = r.view(v, driverID)
	}
	return out, nil
}

func (r *Repository) Vehicle(_ context.Context, driverID, vehicleID uuid.UUID) (repository.Vehicle, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.vehicles[vehicleID]
	if !ok || !v.drivers[driverID] {
		return repository.Vehicle{}, repository.ErrNotFound
	}
	return r.view(v, driverID), nil
}

func (r *Repository) Documents(_ context.Context, ids []uuid.UUID) ([]repository.Document, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	want := map[uuid.UUID]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var out []repository.Document
	for i := len(r.documents) - 1; i >= 0; i-- {
		if d := r.documents[i]; want[d.VehicleID] && d.Status != "SUPERSEDED" {
			out = append(out, d)
		}
	}
	return out, nil
}

func (r *Repository) AddDocument(_ context.Context, d repository.NewDocument) (repository.Document, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, old := range r.documents {
		if old.VehicleID == d.VehicleID && old.Type == d.Type && (old.Status == "PENDING" || old.Status == "APPROVED") {
			r.documents[i].Status = "SUPERSEDED"
		}
	}
	hint := d.NumberHint
	doc := repository.Document{ID: uuid.New(), VehicleID: d.VehicleID, Type: d.Type, Status: "PENDING", NumberHint: &hint, ExpiresOn: d.ExpiresOn, CreatedAt: r.now()}
	r.documents = append(r.documents, doc)
	r.Files = append(r.Files, d.Files...)
	for _, f := range d.Files {
		r.fileRows = append(r.fileRows, fileRow{FileRow: repository.FileRow{ID: uuid.New(), DocumentID: doc.ID, ContentType: f.ContentType, Size: f.Size}, key: f.ObjectKey})
	}
	return doc, nil
}

func (r *Repository) LayoutSeats(_ context.Context, vehicleID uuid.UUID) ([]repository.LayoutSeat, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.vehicles[vehicleID]
	if !ok || v.layout == nil {
		return nil, nil
	}
	return r.Layouts[*v.layout].Seats, nil
}

// Approve approves a vehicle, as staff review would (tests).
func (r *Repository) Approve(vehicleID uuid.UUID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if v, ok := r.vehicles[vehicleID]; ok {
		v.Status = "APPROVED"
	}
}

func (r *Repository) sortedVehicles(match func(*row) bool) []repository.Vehicle {
	var rows []*row
	for _, v := range r.vehicles {
		if match(v) {
			rows = append(rows, v)
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].seq < rows[j].seq })
	out := make([]repository.Vehicle, len(rows))
	for i, v := range rows {
		out[i] = v.Vehicle
		out[i].IsOwner = true
	}
	return out
}

func (r *Repository) AdminVehicles(_ context.Context, status, plate *string, after *repository.Cursor, limit int) ([]repository.Vehicle, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	all := r.sortedVehicles(func(v *row) bool {
		return (status == nil || v.Status == *status) && (plate == nil || v.plate == *plate)
	})
	var out []repository.Vehicle
	passed := after == nil
	for _, v := range all {
		if !passed {
			passed = v.ID == after.ID
			continue
		}
		if len(out) < limit {
			out = append(out, v)
		}
	}
	return out, nil
}

func (r *Repository) AdminVehicle(_ context.Context, id uuid.UUID) (repository.Vehicle, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.vehicles[id]
	if !ok {
		return repository.Vehicle{}, repository.ErrNotFound
	}
	out := v.Vehicle
	out.IsOwner = true
	return out, nil
}

func (r *Repository) OwnerVehicles(_ context.Context, owner uuid.UUID) ([]repository.Vehicle, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sortedVehicles(func(v *row) bool { return v.OwnerID == owner }), nil
}

func (r *Repository) DocumentFiles(_ context.Context, ids []uuid.UUID) ([]repository.FileRow, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	want := map[uuid.UUID]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var out []repository.FileRow
	for _, f := range r.fileRows {
		if want[f.DocumentID] {
			out = append(out, f.FileRow)
		}
	}
	return out, nil
}

func (r *Repository) FileKey(_ context.Context, id uuid.UUID) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, f := range r.fileRows {
		if f.ID == id {
			return f.key, nil
		}
	}
	return "", repository.ErrNotFound
}

func (r *Repository) LockDocument(_ context.Context, id uuid.UUID) (repository.Document, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range r.documents {
		if d.ID == id {
			return d, nil
		}
	}
	return repository.Document{}, repository.ErrNotFound
}

func (r *Repository) ReviewDocument(_ context.Context, id uuid.UUID, to string, _ uuid.UUID, reason *string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.documents {
		if r.documents[i].ID == id {
			if r.documents[i].Status != "PENDING" {
				return repository.ErrStale
			}
			r.documents[i].Status, r.documents[i].RejectionReason = to, reason
			return nil
		}
	}
	return repository.ErrStale
}

func (r *Repository) DecideVehicle(_ context.Context, id uuid.UUID, from []string, to string, _ uuid.UUID, reason *string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.vehicles[id]
	if !ok {
		return repository.ErrStale
	}
	for _, f := range from {
		if v.Status == f {
			v.Status, v.RejectionReason = to, nil
			if to == "REJECTED" {
				v.RejectionReason = reason
			}
			return nil
		}
	}
	return repository.ErrStale
}

// SetDocumentStatus changes a document's status, as staff review would (tests).
func (r *Repository) SetDocumentStatus(id uuid.UUID, status string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.documents {
		if r.documents[i].ID == id {
			r.documents[i].Status = status
		}
	}
}

func (r *Repository) SetStatus(_ context.Context, vehicleID uuid.UUID, from, to string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.vehicles[vehicleID]
	if !ok || v.Status != from {
		return repository.ErrStale
	}
	v.Status, v.RejectionReason = to, nil
	return nil
}

// Reject sets a vehicle to REJECTED with a reason, as staff review would (tests).
func (r *Repository) Reject(vehicleID uuid.UUID, reason string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if v, ok := r.vehicles[vehicleID]; ok {
		v.Status, v.RejectionReason = "REJECTED", &reason
	}
}
