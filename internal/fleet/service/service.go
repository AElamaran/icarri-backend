// Package service holds the fleet module's business rules: registering vehicles with a seat
// layout, their documents, and submitting them for review (spec ONB).
package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/fleet/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/lktime"
	"github.com/icarri/icarri-backend/internal/platform/pii"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/uploads"
)

// Repository is the storage the service needs.
type Repository interface {
	VehicleType(ctx context.Context, code string) (repository.VehicleType, error)
	VehicleTypes(ctx context.Context) ([]repository.VehicleType, error)
	PlateTaken(ctx context.Context, normalized string) (bool, error)
	TemplateLayout(ctx context.Context, typeCode string, seats int) (uuid.UUID, error)
	CreateLayout(ctx context.Context, l repository.NewLayout) (uuid.UUID, error)
	CreateVehicle(ctx context.Context, v repository.NewVehicle) (uuid.UUID, error)
	Vehicles(ctx context.Context, driverID uuid.UUID) ([]repository.Vehicle, error)
	Vehicle(ctx context.Context, driverID, vehicleID uuid.UUID) (repository.Vehicle, error)
	Documents(ctx context.Context, vehicleIDs []uuid.UUID) ([]repository.Document, error)
	AddDocument(ctx context.Context, d repository.NewDocument) (repository.Document, error)
	SetStatus(ctx context.Context, vehicleID uuid.UUID, from, to string) error
	LayoutSeats(ctx context.Context, vehicleID uuid.UUID) ([]repository.LayoutSeat, error)
}

// Uploads takes ownership of finished uploads (platform/uploads).
type Uploads interface {
	Claim(ctx context.Context, userID, uploadID uuid.UUID, purpose string) (uploads.File, error)
}

// Service is the fleet module's business logic.
type Service struct {
	tx      db.Transactor
	repo    Repository
	uploads Uploads
	now     func() time.Time
}

// New returns the service.
func New(tx db.Transactor, repo Repository, up Uploads) *Service {
	return &Service{tx: tx, repo: repo, uploads: up, now: time.Now}
}

// Document is a vehicle document.
type Document = repository.Document

// VehicleType is a kind of vehicle and its seat limits.
type VehicleType = repository.VehicleType

// VehicleTypes lists the vehicle types for filters and the add-vehicle form.
func (s *Service) VehicleTypes(ctx context.Context) ([]VehicleType, error) {
	return s.repo.VehicleTypes(ctx)
}

// Vehicle is a vehicle with its current documents.
type Vehicle struct {
	repository.Vehicle
	Documents []Document
}

// Vehicles lists the driver's vehicles.
func (s *Service) Vehicles(ctx context.Context, driverID uuid.UUID) ([]Vehicle, error) {
	vs, err := s.repo.Vehicles(ctx, driverID)
	if err != nil {
		return nil, err
	}
	return s.withDocuments(ctx, vs)
}

// Vehicle returns one of the driver's vehicles (404 for anyone else's).
func (s *Service) Vehicle(ctx context.Context, driverID, vehicleID uuid.UUID) (Vehicle, error) {
	v, err := s.repo.Vehicle(ctx, driverID, vehicleID)
	if errors.Is(err, repository.ErrNotFound) {
		return Vehicle{}, problem.NotFound()
	}
	if err != nil {
		return Vehicle{}, err
	}
	out, err := s.withDocuments(ctx, []repository.Vehicle{v})
	if err != nil {
		return Vehicle{}, err
	}
	return out[0], nil
}

func (s *Service) withDocuments(ctx context.Context, vs []repository.Vehicle) ([]Vehicle, error) {
	out := make([]Vehicle, len(vs))
	if len(vs) == 0 {
		return out, nil
	}
	ids := make([]uuid.UUID, len(vs))
	index := map[uuid.UUID]int{}
	for i, v := range vs {
		ids[i], index[v.ID] = v.ID, i
		out[i] = Vehicle{Vehicle: v, Documents: []repository.Document{}}
	}
	docs, err := s.repo.Documents(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, d := range docs {
		i := index[d.VehicleID]
		out[i].Documents = append(out[i].Documents, d)
	}
	return out, nil
}

// NewVehicle is what a driver enters to add a vehicle.
type NewVehicle struct {
	TypeCode    string
	Make, Model string
	ModelYear   *int
	Colour      *string
	PlateNo     string
	Capacity    int
}

// NormalizePlate keeps the letters and digits of a plate: "wp cab-1234" → "WPCAB1234".
func NormalizePlate(plate string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(plate) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// CreateVehicle registers a DRAFT vehicle owned and driven by the driver. Vans and buses get a
// seat layout for their capacity (ONB-05); a plate can be on one active vehicle only (ONB-06).
func (s *Service) CreateVehicle(ctx context.Context, driverID uuid.UUID, in NewVehicle) (Vehicle, error) {
	in.Make, in.Model, in.PlateNo = strings.TrimSpace(in.Make), strings.TrimSpace(in.Model), strings.TrimSpace(in.PlateNo)
	if in.Colour != nil {
		if c := strings.TrimSpace(*in.Colour); c == "" {
			in.Colour = nil
		} else {
			in.Colour = &c
		}
	}
	var errs []problem.FieldError
	if n := utf8.RuneCountInString(in.Make); n < 1 || n > 40 {
		errs = append(errs, problem.FieldError{Field: "make", Code: "length", Message: "Enter the make (up to 40 characters)."})
	}
	if n := utf8.RuneCountInString(in.Model); n < 1 || n > 40 {
		errs = append(errs, problem.FieldError{Field: "model", Code: "length", Message: "Enter the model (up to 40 characters)."})
	}
	if in.Colour != nil && utf8.RuneCountInString(*in.Colour) > 30 {
		errs = append(errs, problem.FieldError{Field: "colour", Code: "length", Message: "Use up to 30 characters for the colour."})
	}
	if y := in.ModelYear; y != nil && (*y < 1950 || *y > lktime.Today(s.now()).Year()+1) {
		errs = append(errs, problem.FieldError{Field: "model_year", Code: "range", Message: "Enter a year from 1950 to next year."})
	}
	plate := NormalizePlate(in.PlateNo)
	if n := len(plate); n < 4 || n > 12 {
		errs = append(errs, problem.FieldError{Field: "plate_no", Code: "format", Message: "Enter the number plate as printed, such as WP CAB-1234."})
	}
	vt, err := s.repo.VehicleType(ctx, in.TypeCode)
	switch {
	case errors.Is(err, repository.ErrNotFound) || (err == nil && !vt.Active):
		errs = append(errs, problem.FieldError{Field: "vehicle_type", Code: "enum", Message: "Choose a vehicle type."})
	case err != nil:
		return Vehicle{}, err
	case in.Capacity < 1 || in.Capacity > vt.MaxCapacity:
		errs = append(errs, problem.FieldError{Field: "passenger_capacity", Code: "maximum",
			Message: fmt.Sprintf("A %s can carry 1 to %d passengers.", strings.ToLower(vt.Name), vt.MaxCapacity)})
	}
	if len(errs) > 0 {
		return Vehicle{}, problem.Validation(errs...)
	}

	var id uuid.UUID
	err = s.tx.InTx(ctx, func(ctx context.Context) error {
		taken, err := s.repo.PlateTaken(ctx, plate)
		if err != nil {
			return err
		}
		if taken {
			return repository.ErrPlateTaken
		}
		var layout *uuid.UUID
		if vt.SeatSelection {
			l, err := s.layoutFor(ctx, vt.Code, in.Make+" "+in.Model, in.Capacity)
			if err != nil {
				return err
			}
			layout = &l
		}
		id, err = s.repo.CreateVehicle(ctx, repository.NewVehicle{
			OwnerID: driverID, TypeCode: vt.Code, SeatLayoutID: layout, Make: in.Make, Model: in.Model,
			ModelYear: in.ModelYear, Colour: in.Colour, PlateNo: in.PlateNo, PlateNormalized: plate, Capacity: in.Capacity,
		})
		return err
	})
	if errors.Is(err, repository.ErrPlateTaken) {
		return Vehicle{}, problem.Conflict(problem.CodeConflict, "This number plate is already registered.")
	}
	if err != nil {
		return Vehicle{}, err
	}
	return s.Vehicle(ctx, driverID, id)
}

// layoutFor reuses a system template with the same seat count, or creates the default layout.
func (s *Service) layoutFor(ctx context.Context, typeCode, name string, seats int) (uuid.UUID, error) {
	id, err := s.repo.TemplateLayout(ctx, typeCode, seats)
	if err == nil || !errors.Is(err, repository.ErrNotFound) {
		return id, err
	}
	return s.repo.CreateLayout(ctx, DefaultLayout(typeCode, name, seats))
}

// DefaultLayout lays seats out like the system templates. The driver sits front right (Sri Lanka
// drives on the left) in seat 0, which isn't bookable. A van has two passenger seats beside the
// driver, then rows of three; a bus has rows of four behind the driver's row.
func DefaultLayout(typeCode, name string, seats int) repository.NewLayout {
	cols, front := 4, 0
	if typeCode == "VAN" {
		cols, front = 3, min(2, seats)
	}
	l := repository.NewLayout{TypeCode: typeCode, Name: fmt.Sprintf("%s %d-seat", name, seats), TotalSeats: seats, Cols: cols}
	l.Seats = append(l.Seats, repository.LayoutSeat{No: 0, Label: "Driver", Row: 1, Col: cols, Kind: "DRIVER"})
	for n := 1; n <= front; n++ {
		l.Seats = append(l.Seats, repository.LayoutSeat{No: n, Label: fmt.Sprint(n), Row: 1, Col: n, Kind: "FRONT", Bookable: true})
	}
	for n := front + 1; n <= seats; n++ {
		i := n - front - 1
		l.Seats = append(l.Seats, repository.LayoutSeat{No: n, Label: fmt.Sprint(n), Row: 2 + i/cols, Col: 1 + i%cols, Kind: "STANDARD", Bookable: true})
	}
	l.Rows = l.Seats[len(l.Seats)-1].Row
	return l
}

// Vehicle document types and whether they need an expiry date (ref.document_types).
var documentExpiry = map[string]bool{"VEHICLE_REGISTRATION": false, "REVENUE_LICENCE": true, "INSURANCE": true}

// RequiredDocuments must be live for a vehicle to be submitted, in the order apps show them.
var RequiredDocuments = []string{"VEHICLE_REGISTRATION", "REVENUE_LICENCE", "INSURANCE"}

// NewDocument is an uploaded vehicle document to register.
type NewDocument struct {
	Type      string
	UploadIDs []uuid.UUID
	Number    string
	ExpiresOn *time.Time
}

// AddDocument registers a vehicle document from finished uploads; it supersedes the live document
// of the same type. Only the owner can add documents.
func (s *Service) AddDocument(ctx context.Context, driverID, vehicleID uuid.UUID, in NewDocument) (repository.Document, error) {
	needsExpiry, known := documentExpiry[in.Type]
	number := strings.ToUpper(strings.Join(strings.Fields(in.Number), ""))
	var errs []problem.FieldError
	if !known {
		errs = append(errs, problem.FieldError{Field: "document_type", Code: "enum", Message: "Choose the document type."})
	}
	if n := utf8.RuneCountInString(number); n < 3 || n > 30 {
		errs = append(errs, problem.FieldError{Field: "document_number", Code: "length", Message: "Enter the document number."})
	}
	today := lktime.Today(s.now())
	switch {
	case needsExpiry && in.ExpiresOn == nil:
		errs = append(errs, problem.FieldError{Field: "expires_on", Code: "required", Message: "Enter the expiry date."})
	case in.ExpiresOn != nil && !lktime.Date(*in.ExpiresOn).After(today):
		errs = append(errs, problem.FieldError{Field: "expires_on", Code: "expired", Message: "This document has expired. Upload a valid one."})
	}
	errs = append(errs, checkUploadIDs(in.UploadIDs)...)
	if len(errs) > 0 {
		return repository.Document{}, problem.Validation(errs...)
	}

	v, err := s.Vehicle(ctx, driverID, vehicleID)
	if err != nil {
		return repository.Document{}, err
	}
	if !v.IsOwner {
		return repository.Document{}, problem.Forbidden()
	}
	if v.Status == "RETIRED" {
		return repository.Document{}, problem.InvalidState("This vehicle is retired.")
	}

	files := make([]repository.File, len(in.UploadIDs))
	for i, id := range in.UploadIDs {
		f, err := s.uploads.Claim(ctx, driverID, id, uploads.PurposeVehicleDocument)
		if errors.Is(err, uploads.ErrUnknown) {
			return repository.Document{}, problem.NotFound().WithDetail("Upload %d was not found. Please upload the file again.", i+1)
		}
		if err != nil {
			return repository.Document{}, err
		}
		kind := "DOCUMENT_FRONT"
		if i == 1 {
			kind = "DOCUMENT_BACK"
		}
		files[i] = repository.File{Kind: kind, ObjectKey: f.Key, ContentType: f.ContentType, Size: f.Size, SHA256: f.SHA256}
	}

	var doc repository.Document
	err = s.tx.InTx(ctx, func(ctx context.Context) error {
		var err error
		doc, err = s.repo.AddDocument(ctx, repository.NewDocument{
			VehicleID: vehicleID, Type: in.Type, NumberHint: pii.NumberHint(number), ExpiresOn: in.ExpiresOn, Files: files,
		})
		return err
	})
	return doc, err
}

// checkUploadIDs allows one or two distinct uploads (front and back, or one PDF).
func checkUploadIDs(ids []uuid.UUID) []problem.FieldError {
	if len(ids) < 1 || len(ids) > 2 || (len(ids) == 2 && ids[0] == ids[1]) {
		return []problem.FieldError{{Field: "upload_ids", Code: "count", Message: "Add one or two different files."}}
	}
	return nil
}

// Submit sends a DRAFT or REJECTED vehicle for review once its documents are in. Submitting a
// vehicle that is already waiting for review changes nothing.
func (s *Service) Submit(ctx context.Context, driverID, vehicleID uuid.UUID) (Vehicle, error) {
	v, err := s.Vehicle(ctx, driverID, vehicleID)
	if err != nil {
		return Vehicle{}, err
	}
	if !v.IsOwner {
		return Vehicle{}, problem.Forbidden()
	}
	switch v.Status {
	case "PENDING_REVIEW":
		return v, nil
	case "DRAFT", "REJECTED":
	default:
		return Vehicle{}, problem.InvalidState("This vehicle has already been reviewed.")
	}
	if missing := MissingDocuments(v.Documents, lktime.Today(s.now())); len(missing) > 0 {
		p := problem.Conflict(problem.CodeOnboardingIncomplete, "Add the missing vehicle documents.")
		for _, t := range missing {
			p.Errors = append(p.Errors, problem.FieldError{Field: t, Code: "missing", Message: "Upload this document."})
		}
		return Vehicle{}, p
	}
	err = s.tx.InTx(ctx, func(ctx context.Context) error {
		return s.repo.SetStatus(ctx, vehicleID, v.Status, "PENDING_REVIEW")
	})
	if errors.Is(err, repository.ErrStale) {
		return Vehicle{}, problem.InvalidState("This vehicle changed meanwhile. Please refresh.")
	}
	if err != nil {
		return Vehicle{}, err
	}
	return s.Vehicle(ctx, driverID, vehicleID)
}

// MissingDocuments lists the required document types without a live, unexpired document.
func MissingDocuments(docs []repository.Document, today time.Time) []string {
	var missing []string
	for _, t := range RequiredDocuments {
		ok := false
		for _, d := range docs {
			if d.Type == t && (d.Status == "PENDING" || d.Status == "APPROVED") && (d.ExpiresOn == nil || d.ExpiresOn.After(today)) {
				ok = true
				break
			}
		}
		if !ok {
			missing = append(missing, t)
		}
	}
	return missing
}

// TripVehicle is an approved vehicle a driver may post a trip with, and its seats.
type TripVehicle struct {
	ID            uuid.UUID
	TypeCode      string
	DisplayName   string // Toyota HiAce
	PlateNo       string
	Capacity      int
	SeatSelection bool       // customers pick seats on a seat map (vans, buses)
	Seats         []TripSeat // the layout's seats, or 1..capacity in one row
}

// TripSeat is one seat a trip can offer. Seat 0 is the driver's (not bookable).
type TripSeat struct {
	No       int
	Label    string
	Row, Col int
	Bookable bool
}

// TripVehicle returns the driver's vehicle for a trip: it must be theirs (or assigned to them),
// 404 otherwise, and approved, 409 invalid_state otherwise (TRIP-02).
func (s *Service) TripVehicle(ctx context.Context, driverID, vehicleID uuid.UUID) (TripVehicle, error) {
	v, err := s.repo.Vehicle(ctx, driverID, vehicleID)
	if errors.Is(err, repository.ErrNotFound) {
		return TripVehicle{}, problem.NotFound()
	}
	if err != nil {
		return TripVehicle{}, err
	}
	if v.Status != "APPROVED" {
		return TripVehicle{}, problem.InvalidState("This vehicle isn't approved yet.")
	}
	vt, err := s.repo.VehicleType(ctx, v.TypeCode)
	if err != nil {
		return TripVehicle{}, err
	}
	out := TripVehicle{ID: v.ID, TypeCode: v.TypeCode, DisplayName: v.Make + " " + v.Model, PlateNo: v.PlateNo,
		Capacity: v.Capacity, SeatSelection: vt.SeatSelection}
	layout, err := s.repo.LayoutSeats(ctx, v.ID)
	if err != nil {
		return TripVehicle{}, err
	}
	for _, l := range layout {
		out.Seats = append(out.Seats, TripSeat{No: l.No, Label: l.Label, Row: l.Row, Col: l.Col, Bookable: l.Bookable})
	}
	if len(out.Seats) == 0 {
		for n := 1; n <= v.Capacity; n++ {
			out.Seats = append(out.Seats, TripSeat{No: n, Label: fmt.Sprint(n), Row: 1, Col: n, Bookable: true})
		}
	}
	return out, nil
}

// OnboardingItem is the vehicle line of a driver's onboarding checklist.
type OnboardingItem struct {
	VehicleID *uuid.UUID
	Status    string // the vehicle's status, or "" when the driver has none
	Reason    *string
}

// OnboardingItem picks the driver's vehicle that best answers "do they have a vehicle?": an
// approved one, else one waiting for review, else a rejected one, else a draft.
func (s *Service) OnboardingItem(ctx context.Context, driverID uuid.UUID) (OnboardingItem, error) {
	vs, err := s.repo.Vehicles(ctx, driverID)
	if err != nil {
		return OnboardingItem{}, err
	}
	rank := map[string]int{"APPROVED": 4, "PENDING_REVIEW": 3, "REJECTED": 2, "DRAFT": 1}
	var best OnboardingItem
	for _, v := range vs {
		if rank[v.Status] > rank[best.Status] {
			id := v.ID
			best = OnboardingItem{VehicleID: &id, Status: v.Status, Reason: v.RejectionReason}
		}
	}
	return best, nil
}
