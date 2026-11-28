package service

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/fleet"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/lktime"
	"github.com/icarri/icarri-backend/internal/platform/pii"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/uploads"
	"github.com/icarri/icarri-backend/internal/profile/internal/repository"
)

// OnboardingRepository is the storage driver onboarding needs.
type OnboardingRepository interface {
	Driver(ctx context.Context, userID uuid.UUID) (repository.Driver, error)
	DriverRejection(ctx context.Context, driverID uuid.UUID) (*string, error)
	DriverDocuments(ctx context.Context, driverID uuid.UUID) ([]repository.DriverDocument, error)
	DocumentNumberTaken(ctx context.Context, driverID uuid.UUID, docType string, bidx []byte) (bool, error)
	AddDriverDocument(ctx context.Context, d repository.NewDriverDocument) (repository.DriverDocument, error)
	SetDriverStatus(ctx context.Context, driverID uuid.UUID, from, to string) error
}

// Cipher encrypts document numbers (platform/pii).
type Cipher interface {
	Seal(value, column string) ([]byte, error)
	BlindIndex(domain, value string) []byte
}

// Uploads issues upload URLs and takes ownership of finished uploads (platform/uploads).
type Uploads interface {
	Issue(ctx context.Context, userID uuid.UUID, purpose, contentType string, size int64) (uploads.Upload, error)
	Claim(ctx context.Context, userID, uploadID uuid.UUID, purpose string) (uploads.File, error)
}

// Vehicles is what onboarding needs from the fleet module.
type Vehicles interface {
	OnboardingItem(ctx context.Context, driverID uuid.UUID) (fleet.OnboardingItem, error)
}

// DriverDocument is an NIC or driving licence.
type DriverDocument = repository.DriverDocument

// documentNumberColumn binds encrypted numbers to their column (cmd/devdb uses the same binding).
const documentNumberColumn = "profile.driver_documents.document_number"

// Onboarding is a new driver's path to review: documents, a vehicle, and submitting (spec ONB).
type Onboarding struct {
	tx       db.Transactor
	repo     OnboardingRepository
	cipher   Cipher
	uploads  Uploads
	vehicles Vehicles
	now      func() time.Time
}

// NewOnboarding returns the onboarding service.
func NewOnboarding(tx db.Transactor, repo OnboardingRepository, cipher Cipher, up Uploads, vehicles Vehicles) *Onboarding {
	return &Onboarding{tx: tx, repo: repo, cipher: cipher, uploads: up, vehicles: vehicles, now: time.Now}
}

// Checklist keys and states.
const (
	ItemNIC     = "NIC"
	ItemLicence = "DRIVING_LICENCE"
	ItemVehicle = "VEHICLE"

	StateMissing  = "MISSING"
	StatePending  = "PENDING"
	StateApproved = "APPROVED"
	StateRejected = "REJECTED"
	StateExpired  = "EXPIRED"
)

// Checklist is the driver's onboarding status and what is still needed.
type Checklist struct {
	DriverStatus    string
	RejectionReason *string
	Items           []ChecklistItem
	CanSubmit       bool
}

// ChecklistItem is one requirement. ReferenceID is the document or vehicle it is based on; a
// MISSING vehicle with a ReferenceID is a draft that hasn't been submitted yet.
type ChecklistItem struct {
	Key         string
	State       string
	Reason      *string
	ReferenceID *uuid.UUID
}

func (i ChecklistItem) done() bool { return i.State == StatePending || i.State == StateApproved }

// Status returns the onboarding checklist (ONB-01).
func (o *Onboarding) Status(ctx context.Context, userID uuid.UUID) (Checklist, error) {
	d, err := o.repo.Driver(ctx, userID)
	if errors.Is(err, repository.ErrNotFound) {
		return Checklist{}, problem.NotFound()
	}
	if err != nil {
		return Checklist{}, err
	}
	docs, err := o.repo.DriverDocuments(ctx, userID)
	if err != nil {
		return Checklist{}, err
	}
	vehicle, err := o.vehicles.OnboardingItem(ctx, userID)
	if err != nil {
		return Checklist{}, err
	}
	today := lktime.Today(o.now())
	c := Checklist{DriverStatus: d.Status, Items: []ChecklistItem{
		documentItem(ItemNIC, docs, today), documentItem(ItemLicence, docs, today), vehicleItem(vehicle),
	}}
	if d.Status == "REJECTED" {
		if c.RejectionReason, err = o.repo.DriverRejection(ctx, userID); err != nil {
			return Checklist{}, err
		}
	}
	c.CanSubmit = d.Status == "ONBOARDING" || d.Status == "REJECTED"
	for _, i := range c.Items {
		c.CanSubmit = c.CanSubmit && i.done()
	}
	return c, nil
}

// documentItem reports the newest document of the type (docs are newest first).
func documentItem(key string, docs []repository.DriverDocument, today time.Time) ChecklistItem {
	for _, d := range docs {
		if d.Type != key {
			continue
		}
		id := d.ID
		item := ChecklistItem{Key: key, State: d.Status, ReferenceID: &id}
		switch {
		case d.Status == "REJECTED":
			item.Reason = d.RejectionReason
		case d.Status == "APPROVED" && d.ExpiresOn != nil && !d.ExpiresOn.After(today):
			item.State = StateExpired
		}
		return item
	}
	return ChecklistItem{Key: key, State: StateMissing}
}

func vehicleItem(v fleet.OnboardingItem) ChecklistItem {
	item := ChecklistItem{Key: ItemVehicle, State: StateMissing, ReferenceID: v.VehicleID}
	switch v.Status {
	case "PENDING_REVIEW":
		item.State = StatePending
	case "APPROVED":
		item.State = StateApproved
	case "REJECTED":
		item.State, item.Reason = StateRejected, v.Reason
	}
	return item
}

// CreateUpload returns a short-lived URL for one document file (ONB-02).
func (o *Onboarding) CreateUpload(ctx context.Context, userID uuid.UUID, purpose, contentType string, size int64) (uploads.Upload, error) {
	if purpose != uploads.PurposeDriverDocument && purpose != uploads.PurposeVehicleDocument {
		return uploads.Upload{}, problem.Validation(problem.FieldError{Field: "purpose", Code: "enum", Message: "Choose what the file is for."})
	}
	return o.uploads.Issue(ctx, userID, purpose, contentType, size)
}

// NewDocument is an uploaded NIC or driving licence to register.
type NewDocument struct {
	Type      string
	UploadIDs []uuid.UUID
	Number    string
	IssuedOn  *time.Time
	ExpiresOn *time.Time
}

var (
	nicNumber     = regexp.MustCompile(`^([0-9]{9}[VX]|[0-9]{12})$`) // old (901234567V) or new (199012345678) NIC
	licenceNumber = regexp.MustCompile(`^[A-Z0-9]{5,20}$`)
)

// NormalizeDocumentNumber removes spaces and dashes and capitalises: "b 123-4567" → "B1234567".
// The blind index is computed on this form, so the same number always matches.
func NormalizeDocumentNumber(s string) string {
	return strings.ToUpper(strings.NewReplacer(" ", "", "-", "", "\t", "").Replace(s))
}

// AddDocument registers an NIC or driving licence from finished uploads. The number is stored
// encrypted and shown only as a hint (ONB-03); it can't belong to two accounts (ONB-04); uploads
// must be the caller's (ONB-09). A new document supersedes the old one of the same type.
func (o *Onboarding) AddDocument(ctx context.Context, userID uuid.UUID, in NewDocument) (repository.DriverDocument, error) {
	number := NormalizeDocumentNumber(in.Number)
	today := lktime.Today(o.now())
	var errs []problem.FieldError
	switch in.Type {
	case ItemNIC:
		if !nicNumber.MatchString(number) {
			errs = append(errs, problem.FieldError{Field: "document_number", Code: "format", Message: "Enter the NIC number, such as 199012345678 or 901234567V."})
		}
	case ItemLicence:
		if !licenceNumber.MatchString(number) {
			errs = append(errs, problem.FieldError{Field: "document_number", Code: "format", Message: "Enter the licence number as printed."})
		}
		if in.ExpiresOn == nil {
			errs = append(errs, problem.FieldError{Field: "expires_on", Code: "required", Message: "Enter the licence expiry date."})
		}
	default:
		errs = append(errs, problem.FieldError{Field: "document_type", Code: "enum", Message: "Choose NIC or driving licence."})
	}
	if in.IssuedOn != nil && lktime.Date(*in.IssuedOn).After(today) {
		errs = append(errs, problem.FieldError{Field: "issued_on", Code: "future", Message: "The issue date can't be in the future."})
	}
	if in.ExpiresOn != nil && !lktime.Date(*in.ExpiresOn).After(today) {
		errs = append(errs, problem.FieldError{Field: "expires_on", Code: "expired", Message: "This document has expired. Upload a valid one."})
	}
	if len(in.UploadIDs) < 1 || len(in.UploadIDs) > 2 || (len(in.UploadIDs) == 2 && in.UploadIDs[0] == in.UploadIDs[1]) {
		errs = append(errs, problem.FieldError{Field: "upload_ids", Code: "count", Message: "Add one or two different files."})
	}
	if len(errs) > 0 {
		return repository.DriverDocument{}, problem.Validation(errs...)
	}

	d, err := o.repo.Driver(ctx, userID)
	if errors.Is(err, repository.ErrNotFound) {
		return repository.DriverDocument{}, problem.NotFound()
	}
	if err != nil {
		return repository.DriverDocument{}, err
	}
	if d.Status == "DEACTIVATED" {
		return repository.DriverDocument{}, problem.InvalidState("This driver profile is closed.")
	}
	numberTaken := problem.Conflict(problem.CodeConflict, "This document number is registered to another account. Please contact support.")
	bidx := o.cipher.BlindIndex(pii.DomainDocument, number)
	// Checked before the uploads are claimed, so a refused number doesn't use up the uploads.
	if taken, err := o.repo.DocumentNumberTaken(ctx, userID, in.Type, bidx); err != nil {
		return repository.DriverDocument{}, err
	} else if taken {
		return repository.DriverDocument{}, numberTaken
	}

	files := make([]repository.DocumentFile, len(in.UploadIDs))
	for i, id := range in.UploadIDs {
		f, err := o.uploads.Claim(ctx, userID, id, uploads.PurposeDriverDocument)
		if errors.Is(err, uploads.ErrUnknown) {
			return repository.DriverDocument{}, problem.NotFound().WithDetail("Upload %d was not found. Please upload the file again.", i+1)
		}
		if err != nil {
			return repository.DriverDocument{}, err
		}
		side := "SINGLE"
		if len(in.UploadIDs) == 2 {
			side = []string{"FRONT", "BACK"}[i]
		}
		files[i] = repository.DocumentFile{Side: side, ObjectKey: f.Key, ContentType: f.ContentType, Size: f.Size, SHA256: f.SHA256}
	}
	enc, err := o.cipher.Seal(number, documentNumberColumn)
	if err != nil {
		return repository.DriverDocument{}, err
	}

	var doc repository.DriverDocument
	err = o.tx.InTx(ctx, func(ctx context.Context) error {
		var err error
		doc, err = o.repo.AddDriverDocument(ctx, repository.NewDriverDocument{
			DriverID: userID, Type: in.Type, NumberEnc: enc, NumberBidx: bidx, NumberHint: pii.NumberHint(number),
			IssuedOn: in.IssuedOn, ExpiresOn: in.ExpiresOn, Files: files,
		})
		return err
	})
	if errors.Is(err, repository.ErrNumberTaken) {
		return repository.DriverDocument{}, numberTaken
	}
	return doc, err
}

// Submit sends the driver for staff review once every checklist item is in (ONB-07). A rejected
// driver can fix what was wrong and submit again (ONB-08). Submitting while already waiting for
// review changes nothing.
func (o *Onboarding) Submit(ctx context.Context, userID uuid.UUID) (Checklist, error) {
	c, err := o.Status(ctx, userID)
	if err != nil {
		return Checklist{}, err
	}
	switch c.DriverStatus {
	case "PENDING_REVIEW":
		return c, nil
	case "ONBOARDING", "REJECTED":
	default:
		return Checklist{}, problem.InvalidState("Your driver profile has already been reviewed.")
	}
	if !c.CanSubmit {
		p := problem.Conflict(problem.CodeOnboardingIncomplete, "Some items are still needed before review.")
		for _, i := range c.Items {
			if !i.done() {
				p.Errors = append(p.Errors, problem.FieldError{Field: i.Key, Code: strings.ToLower(i.State), Message: itemMessage(i)})
			}
		}
		return Checklist{}, p
	}
	err = o.tx.InTx(ctx, func(ctx context.Context) error {
		return o.repo.SetDriverStatus(ctx, userID, c.DriverStatus, "PENDING_REVIEW")
	})
	if errors.Is(err, repository.ErrStale) {
		return Checklist{}, problem.InvalidState("Your driver profile changed meanwhile. Please refresh.")
	}
	if err != nil {
		return Checklist{}, err
	}
	return o.Status(ctx, userID)
}

func itemMessage(i ChecklistItem) string {
	name := map[string]string{ItemNIC: "your NIC", ItemLicence: "your driving licence", ItemVehicle: "a vehicle"}[i.Key]
	switch {
	case i.Key == ItemVehicle && i.State == StateMissing && i.ReferenceID != nil:
		return "Submit your vehicle for review."
	case i.State == StateRejected:
		return "Upload " + name + " again; the last one was rejected."
	case i.State == StateExpired:
		return "Upload a valid copy of " + name + "; it has expired."
	case i.Key == ItemVehicle:
		return "Add a vehicle and submit it for review."
	default:
		return "Upload " + name + "."
	}
}
