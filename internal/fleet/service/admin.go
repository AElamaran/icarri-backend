package service

import (
	"context"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/fleet/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/audit"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/lktime"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// AdminRepository is the storage the staff side needs.
type AdminRepository interface {
	VehicleType(ctx context.Context, code string) (repository.VehicleType, error)
	AllVehicleTypes(ctx context.Context) ([]repository.VehicleType, error)
	UpdateVehicleType(ctx context.Context, code string, c repository.VehicleTypeChange) (repository.VehicleType, error)
	AdminVehicles(ctx context.Context, status, plate *string, after *repository.Cursor, limit int) ([]repository.Vehicle, error)
	AdminVehicle(ctx context.Context, id uuid.UUID) (repository.Vehicle, error)
	OwnerVehicles(ctx context.Context, ownerID uuid.UUID) ([]repository.Vehicle, error)
	Documents(ctx context.Context, vehicleIDs []uuid.UUID) ([]repository.Document, error)
	DocumentFiles(ctx context.Context, documentIDs []uuid.UUID) ([]repository.FileRow, error)
	FileKey(ctx context.Context, fileID uuid.UUID) (string, error)
	LockDocument(ctx context.Context, id uuid.UUID) (repository.Document, error)
	ReviewDocument(ctx context.Context, id uuid.UUID, to string, reviewer uuid.UUID, reason *string) error
	DecideVehicle(ctx context.Context, id uuid.UUID, from []string, to string, staff uuid.UUID, reason *string) error
}

// Names gives the owner's name for staff screens (the profile module; set later, as profile
// depends on fleet).
type Names interface {
	FullName(ctx context.Context, userID uuid.UUID) (string, error)
}

// Admin is the staff side of fleet: the vehicle review queue and decisions (spec ADM).
type Admin struct {
	tx    db.Transactor
	repo  AdminRepository
	audit audit.Recorder
	names Names
	now   func() time.Time
}

// NewAdmin returns the staff side of fleet.
func NewAdmin(tx db.Transactor, repo AdminRepository, rec audit.Recorder) *Admin {
	return &Admin{tx: tx, repo: repo, audit: rec, now: time.Now}
}

// UseNames sets where owner names come from.
func (a *Admin) UseNames(n Names) { a.names = n }

// AdminDocument is a vehicle document with its files, for review.
type AdminDocument struct {
	Document
	Files []repository.FileRow
}

// AdminVehicle is a vehicle as staff see it.
type AdminVehicle struct {
	repository.Vehicle
	OwnerName string
	Documents []AdminDocument
}

func (a *Admin) view(ctx context.Context, vs []repository.Vehicle) ([]AdminVehicle, error) {
	out := make([]AdminVehicle, len(vs))
	if len(vs) == 0 {
		return out, nil
	}
	ids := make([]uuid.UUID, len(vs))
	index := map[uuid.UUID]int{}
	for i, v := range vs {
		ids[i], index[v.ID] = v.ID, i
		out[i] = AdminVehicle{Vehicle: v, Documents: []AdminDocument{}}
		if a.names != nil {
			name, err := a.names.FullName(ctx, v.OwnerID)
			if err != nil {
				return nil, err
			}
			out[i].OwnerName = name
		}
	}
	docs, err := a.repo.Documents(ctx, ids)
	if err != nil {
		return nil, err
	}
	docIDs := make([]uuid.UUID, len(docs))
	for i, d := range docs {
		docIDs[i] = d.ID
	}
	files, err := a.repo.DocumentFiles(ctx, docIDs)
	if err != nil {
		return nil, err
	}
	byDoc := map[uuid.UUID][]repository.FileRow{}
	for _, f := range files {
		byDoc[f.DocumentID] = append(byDoc[f.DocumentID], f)
	}
	for _, d := range docs {
		i := index[d.VehicleID]
		fs := byDoc[d.ID]
		if fs == nil {
			fs = []repository.FileRow{}
		}
		out[i].Documents = append(out[i].Documents, AdminDocument{Document: d, Files: fs})
	}
	return out, nil
}

var badCursor = problem.Validation(problem.FieldError{Field: "cursor", Code: "format", Message: "Start again from the first page."})

// Vehicles lists vehicles for review, oldest first (status PENDING_REVIEW unless a plate is given).
func (a *Admin) Vehicles(ctx context.Context, status, plate string, limit int, cursor string) ([]AdminVehicle, string, error) {
	var st, pl *string
	if status != "" {
		st = &status
	}
	if plate != "" {
		p := NormalizePlate(plate)
		pl = &p
	} else if st == nil {
		def := "PENDING_REVIEW"
		st = &def
	}
	var after *repository.Cursor
	if cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		at, id, ok := strings.Cut(string(raw), "|")
		nanos, nerr := strconv.ParseInt(at, 10, 64)
		u, uerr := uuid.Parse(id)
		if err != nil || !ok || nerr != nil || uerr != nil {
			return nil, "", badCursor
		}
		after = &repository.Cursor{At: time.Unix(0, nanos), ID: u}
	}
	if limit <= 0 {
		limit = 20
	}
	limit = min(limit, 100)
	vs, err := a.repo.AdminVehicles(ctx, st, pl, after, limit+1)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(vs) > limit {
		vs = vs[:limit]
		last := vs[limit-1]
		next = base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(last.CreatedAt.UnixNano(), 10) + "|" + last.ID.String()))
	}
	out, err := a.view(ctx, vs)
	return out, next, err
}

// Vehicle returns one vehicle with its documents and files.
func (a *Admin) Vehicle(ctx context.Context, id uuid.UUID) (AdminVehicle, error) {
	v, err := a.repo.AdminVehicle(ctx, id)
	if errors.Is(err, repository.ErrNotFound) {
		return AdminVehicle{}, problem.NotFound()
	}
	if err != nil {
		return AdminVehicle{}, err
	}
	out, err := a.view(ctx, []repository.Vehicle{v})
	if err != nil {
		return AdminVehicle{}, err
	}
	return out[0], nil
}

// OwnerVehicles returns an owner's vehicles for the driver review screen.
func (a *Admin) OwnerVehicles(ctx context.Context, ownerID uuid.UUID) ([]AdminVehicle, error) {
	vs, err := a.repo.OwnerVehicles(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	return a.view(ctx, vs)
}

func staff(ctx context.Context) (uuid.UUID, error) {
	p, ok := reqctx.PrincipalFrom(ctx)
	if !ok {
		return uuid.Nil, problem.Unauthenticated()
	}
	return p.UserID, nil
}

// CheckReason trims a staff reason; rejections and similar decisions need 3 to 500 characters
// (ADM-06).
func CheckReason(reason string) (string, error) {
	r := strings.TrimSpace(reason)
	if n := utf8.RuneCountInString(r); n < 3 || n > 500 {
		return "", problem.Validation(problem.FieldError{Field: "reason", Code: "length", Message: "Give a reason (3 to 500 characters)."})
	}
	return r, nil
}

// requiredApproved lists the required document types without an approved, unexpired document.
func requiredApproved(docs []AdminDocument, today time.Time) []string {
	var missing []string
	for _, t := range RequiredDocuments {
		ok := false
		for _, d := range docs {
			if d.Type == t && d.Status == "APPROVED" && (d.ExpiresOn == nil || d.ExpiresOn.After(today)) {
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

// ApproveVehicle approves a vehicle whose documents are all approved (409
// documents_not_approved otherwise); the driver can then use it.
func (a *Admin) ApproveVehicle(ctx context.Context, id uuid.UUID) (AdminVehicle, error) {
	me, err := staff(ctx)
	if err != nil {
		return AdminVehicle{}, err
	}
	v, err := a.Vehicle(ctx, id)
	if err != nil {
		return AdminVehicle{}, err
	}
	if missing := requiredApproved(v.Documents, lktime.Today(a.now())); len(missing) > 0 {
		p := problem.Conflict(problem.CodeDocumentsNotApproved, "Approve the vehicle's documents first.")
		for _, t := range missing {
			p.Errors = append(p.Errors, problem.FieldError{Field: t, Code: "not_approved", Message: "Not approved."})
		}
		return AdminVehicle{}, p
	}
	err = a.tx.InTx(ctx, func(ctx context.Context) error {
		if err := a.repo.DecideVehicle(ctx, id, []string{"DRAFT", "PENDING_REVIEW", "REJECTED"}, "APPROVED", me, nil); err != nil {
			return err
		}
		return a.audit.Record(ctx, audit.Entry{Action: "vehicle.approve", TargetType: "VEHICLE", TargetID: id.String(),
			Before: map[string]string{"status": v.Status}, After: map[string]string{"status": "APPROVED"}})
	})
	if errors.Is(err, repository.ErrStale) {
		return AdminVehicle{}, problem.InvalidState("This vehicle can't be approved in its current status.")
	}
	if err != nil {
		return AdminVehicle{}, err
	}
	return a.Vehicle(ctx, id)
}

// RejectVehicle rejects a vehicle with a reason the owner sees; they can fix it and resubmit.
func (a *Admin) RejectVehicle(ctx context.Context, id uuid.UUID, reason string) (AdminVehicle, error) {
	r, err := CheckReason(reason)
	if err != nil {
		return AdminVehicle{}, err
	}
	me, err := staff(ctx)
	if err != nil {
		return AdminVehicle{}, err
	}
	v, err := a.Vehicle(ctx, id)
	if err != nil {
		return AdminVehicle{}, err
	}
	err = a.tx.InTx(ctx, func(ctx context.Context) error {
		if err := a.repo.DecideVehicle(ctx, id, []string{"PENDING_REVIEW", "APPROVED"}, "REJECTED", me, &r); err != nil {
			return err
		}
		return a.audit.Record(ctx, audit.Entry{Action: "vehicle.reject", TargetType: "VEHICLE", TargetID: id.String(), Reason: &r,
			Before: map[string]string{"status": v.Status}, After: map[string]string{"status": "REJECTED"}})
	})
	if errors.Is(err, repository.ErrStale) {
		return AdminVehicle{}, problem.InvalidState("This vehicle can't be rejected in its current status.")
	}
	if err != nil {
		return AdminVehicle{}, err
	}
	return a.Vehicle(ctx, id)
}

// ReviewDocument approves (reason nil) or rejects (with a reason) a pending vehicle document.
func (a *Admin) ReviewDocument(ctx context.Context, docID uuid.UUID, approve bool, reason string) (AdminDocument, error) {
	to, action := "APPROVED", "vehicle.document.approve"
	var why *string
	if !approve {
		r, err := CheckReason(reason)
		if err != nil {
			return AdminDocument{}, err
		}
		to, action, why = "REJECTED", "vehicle.document.reject", &r
	}
	me, err := staff(ctx)
	if err != nil {
		return AdminDocument{}, err
	}
	var vehicleID uuid.UUID
	err = a.tx.InTx(ctx, func(ctx context.Context) error {
		d, err := a.repo.LockDocument(ctx, docID)
		if errors.Is(err, repository.ErrNotFound) {
			return problem.NotFound()
		}
		if err != nil {
			return err
		}
		vehicleID = d.VehicleID
		if err := a.repo.ReviewDocument(ctx, docID, to, me, why); err != nil {
			return err
		}
		return a.audit.Record(ctx, audit.Entry{Action: action, TargetType: "VEHICLE_DOCUMENT", TargetID: docID.String(), Reason: why,
			After: map[string]string{"status": to, "document_type": d.Type}})
	})
	if errors.Is(err, repository.ErrStale) {
		return AdminDocument{}, problem.InvalidState("This document has already been reviewed.")
	}
	if err != nil {
		return AdminDocument{}, err
	}
	v, err := a.Vehicle(ctx, vehicleID)
	if err != nil {
		return AdminDocument{}, err
	}
	for _, d := range v.Documents {
		if d.ID == docID {
			return d, nil
		}
	}
	return AdminDocument{}, problem.NotFound()
}

// FileKey returns the object key of a vehicle file, or ErrFileNotFound.
func (a *Admin) FileKey(ctx context.Context, fileID uuid.UUID) (string, error) {
	key, err := a.repo.FileKey(ctx, fileID)
	if errors.Is(err, repository.ErrNotFound) {
		return "", ErrFileNotFound
	}
	return key, err
}

// ErrFileNotFound means no vehicle file has the id.
var ErrFileNotFound = errors.New("fleet: no such file")

// VehicleTypes returns every vehicle type, inactive ones too, for staff.
func (a *Admin) VehicleTypes(ctx context.Context) ([]VehicleType, error) {
	return a.repo.AllVehicleTypes(ctx)
}

// VehicleTypeChange is a staff edit of a vehicle type; nil fields stay as they are.
type VehicleTypeChange = repository.VehicleTypeChange

// UpdateVehicleType edits a vehicle type's names, capacities, order and active flag; the code and
// seat selection never change. Capacities stay within 1 to 80, default within max. A type taken
// out of service keeps its vehicles running but can't be chosen for new ones.
func (a *Admin) UpdateVehicleType(ctx context.Context, code string, c VehicleTypeChange) (VehicleType, error) {
	var out VehicleType
	err := a.tx.InTx(ctx, func(ctx context.Context) error {
		before, err := a.repo.VehicleType(ctx, code)
		if errors.Is(err, repository.ErrNotFound) {
			return problem.NotFound()
		}
		if err != nil {
			return err
		}
		def, maxCap := before.DefaultCapacity, before.MaxCapacity
		if c.DefaultCapacity != nil {
			def = *c.DefaultCapacity
		}
		if c.MaxCap != nil {
			maxCap = *c.MaxCap
		}
		if def < 1 || maxCap > 80 || def > maxCap {
			return problem.Validation(problem.FieldError{Field: "default_capacity", Code: "range", Message: "The default capacity is 1 to the maximum, and the maximum at most 80."})
		}
		if out, err = a.repo.UpdateVehicleType(ctx, code, c); err != nil {
			return err
		}
		return a.audit.Record(ctx, audit.Entry{Action: "vehicle_type.update", TargetType: "VEHICLE_TYPE", TargetID: code, Before: before, After: out})
	})
	return out, err
}
