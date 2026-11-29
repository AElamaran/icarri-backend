package service

import (
	"context"
	"encoding/base64"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/audit"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/lktime"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
	"github.com/icarri/icarri-backend/internal/profile/internal/repository"
)

// AdminRepository is the storage the staff side needs.
type AdminRepository interface {
	AdminDrivers(ctx context.Context, f repository.DriverFilter, after *repository.Cursor, limit int) ([]repository.AdminDriver, error)
	AdminDriverByID(ctx context.Context, userID uuid.UUID) (repository.AdminDriver, error)
	LockDriver(ctx context.Context, userID uuid.UUID) (string, error)
	DecideDriver(ctx context.Context, userID uuid.UUID, from []string, to string, staff uuid.UUID, suspendReason *string) error
	AdminDocuments(ctx context.Context, driverID uuid.UUID) ([]repository.ReviewedDocument, error)
	LockDocument(ctx context.Context, docID uuid.UUID) (uuid.UUID, string, string, error)
	ReviewDocument(ctx context.Context, docID uuid.UUID, to string, reviewer uuid.UUID, reason *string) error
	FileKey(ctx context.Context, fileID uuid.UUID) (string, error)
	Names(ctx context.Context, userID uuid.UUID) (repository.Names, error)
	UsersByName(ctx context.Context, part string, after *repository.Cursor, limit int) ([]repository.NamedUser, error)
	UserFacts(ctx context.Context, userID uuid.UUID) (repository.UserFacts, error)
}

// StaffAccounts is what the staff side needs from the identity module.
type StaffAccounts interface {
	// Accounts returns the users' accounts; unknown ids are left out.
	Accounts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]AccountView, error)
	UserByPhone(ctx context.Context, phone string) (uuid.UUID, bool, error)
	// Suspend and Reactivate join the caller's transaction; they return ErrNoAccount or
	// ErrAccountStatus when they can't.
	Suspend(ctx context.Context, userID uuid.UUID, reason string) error
	Reactivate(ctx context.Context, userID uuid.UUID) error
}

// AccountView is the part of an account staff screens show: identifiers as hints only.
type AccountView struct {
	Status          string // ACTIVE, SUSPENDED, PENDING_DELETION, ANONYMISED
	PhoneHint       string
	EmailHint       *string
	Roles           []string
	CreatedAt       time.Time
	LastLoginAt     *time.Time
	SuspendedReason *string
}

// Errors StaffAccounts returns.
var (
	ErrNoAccount     = errors.New("profile: no such account")
	ErrAccountStatus = errors.New("profile: account not in that status")
)

// FleetAdmin is what the staff side needs from the fleet module.
type FleetAdmin interface {
	OwnerVehicles(ctx context.Context, ownerID uuid.UUID) ([]api.AdminVehicle, error)
	FileKey(ctx context.Context, fileID uuid.UUID) (string, error)
}

// ErrNoFile is what FleetAdmin.FileKey returns for an id it doesn't know.
var ErrNoFile = errors.New("profile: no such file")

// Shifts takes a suspended driver offline (the dispatch module; set later, as dispatch depends
// on profile).
type Shifts interface {
	TakeOffline(ctx context.Context, driverID uuid.UUID, reason string) error
}

// Downloads signs short-lived links to private files (objectstore).
type Downloads interface {
	PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error)
}

// AdminDeps are what the staff side uses.
type AdminDeps struct {
	Accounts  StaffAccounts
	Fleet     FleetAdmin
	Downloads Downloads
	Audit     audit.Recorder
}

// Admin is the staff side of profile: the driver review queue and decisions (spec ADM).
type Admin struct {
	tx     db.Transactor
	repo   AdminRepository
	deps   AdminDeps
	shifts Shifts
	now    func() time.Time
}

// NewAdmin returns the staff side.
func NewAdmin(tx db.Transactor, repo AdminRepository, d AdminDeps) *Admin {
	return &Admin{tx: tx, repo: repo, deps: d, now: time.Now}
}

// UseShifts sets how suspended drivers are taken offline.
func (a *Admin) UseShifts(s Shifts) { a.shifts = s }

// ReviewedDocument is a driver document with its review and files.
type ReviewedDocument = repository.ReviewedDocument

// DriverSummary is a driver in the staff list.
type DriverSummary struct {
	repository.AdminDriver
	PhoneHint string
}

// DriverDetail is a driver with their documents and vehicles.
type DriverDetail struct {
	DriverSummary
	Documents []repository.ReviewedDocument
	Vehicles  []api.AdminVehicle
}

var e164 = regexp.MustCompile(`^\+94[0-9]{9}$`)

var badCursor = problem.Validation(problem.FieldError{Field: "cursor", Code: "format", Message: "Start again from the first page."})

func decodeCursor(s string) (*repository.Cursor, error) {
	if s == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	at, id, ok := strings.Cut(string(raw), "|")
	nanos, nerr := strconv.ParseInt(at, 10, 64)
	u, uerr := uuid.Parse(id)
	if err != nil || !ok || nerr != nil || uerr != nil {
		return nil, badCursor
	}
	return &repository.Cursor{At: time.Unix(0, nanos), ID: u}, nil
}

// summaries adds the phone hints, from one identity call per page.
func (a *Admin) summaries(ctx context.Context, ds []repository.AdminDriver) ([]DriverSummary, error) {
	ids := make([]uuid.UUID, len(ds))
	for i, d := range ds {
		ids[i] = d.UserID
	}
	accounts, err := a.deps.Accounts.Accounts(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]DriverSummary, len(ds))
	for i, d := range ds {
		out[i] = DriverSummary{AdminDriver: d, PhoneHint: accounts[d.UserID].PhoneHint}
	}
	return out, nil
}

// Drivers lists drivers, longest waiting first: by status (PENDING_REVIEW by default), or found
// by an exact phone number through the blind index, or by part of the name (ADM-11).
func (a *Admin) Drivers(ctx context.Context, status, query string, limit int, cursor string) ([]DriverSummary, string, error) {
	after, err := decodeCursor(cursor)
	if err != nil {
		return nil, "", err
	}
	var f repository.DriverFilter
	query = strings.TrimSpace(query)
	switch {
	case e164.MatchString(query):
		id, found, err := a.deps.Accounts.UserByPhone(ctx, query)
		if err != nil {
			return nil, "", err
		}
		f.UserIDs = []uuid.UUID{}
		if found {
			f.UserIDs = []uuid.UUID{id}
		}
	case query != "":
		f.Name = &query
	}
	if status != "" {
		f.Status = &status
	} else if query == "" {
		def := "PENDING_REVIEW"
		f.Status = &def
	}
	if limit <= 0 {
		limit = 20
	}
	limit = min(limit, 100)
	rows, err := a.repo.AdminDrivers(ctx, f, after, limit+1)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[limit-1]
		next = base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(last.SortAt.UnixNano(), 10) + "|" + last.UserID.String()))
	}
	out, err := a.summaries(ctx, rows)
	return out, next, err
}

// Driver returns a driver with every document and vehicle.
func (a *Admin) Driver(ctx context.Context, userID uuid.UUID) (DriverDetail, error) {
	d, err := a.repo.AdminDriverByID(ctx, userID)
	if errors.Is(err, repository.ErrNotFound) {
		return DriverDetail{}, problem.NotFound()
	}
	if err != nil {
		return DriverDetail{}, err
	}
	s, err := a.summaries(ctx, []repository.AdminDriver{d})
	if err != nil {
		return DriverDetail{}, err
	}
	out := DriverDetail{DriverSummary: s[0]}
	if out.Documents, err = a.repo.AdminDocuments(ctx, userID); err != nil {
		return DriverDetail{}, err
	}
	if out.Vehicles, err = a.deps.Fleet.OwnerVehicles(ctx, userID); err != nil {
		return DriverDetail{}, err
	}
	return out, nil
}

func staffID(ctx context.Context) (uuid.UUID, error) {
	p, ok := reqctx.PrincipalFrom(ctx)
	if !ok {
		return uuid.Nil, problem.Unauthenticated()
	}
	return p.UserID, nil
}

// checkReason trims a staff reason; decisions that need one take 3 to 500 characters (ADM-06).
func checkReason(reason string) (string, error) {
	r := strings.TrimSpace(reason)
	if n := utf8.RuneCountInString(r); n < 3 || n > 500 {
		return "", problem.Validation(problem.FieldError{Field: "reason", Code: "length", Message: "Give a reason (3 to 500 characters)."})
	}
	return r, nil
}

// decide moves a driver between statuses, with the audit entry, in one transaction. The reason
// reaches driver_status_history through the request's change reason.
func (a *Admin) decide(ctx context.Context, userID uuid.UUID, from []string, to, action string, reason *string, after func(ctx context.Context) error) (DriverDetail, error) {
	me, err := staffID(ctx)
	if err != nil {
		return DriverDetail{}, err
	}
	if reason != nil {
		ctx = reqctx.WithReason(ctx, *reason)
	}
	var suspend *string
	if to == "SUSPENDED" {
		suspend = reason
	}
	err = a.tx.InTx(ctx, func(ctx context.Context) error {
		before, err := a.repo.LockDriver(ctx, userID)
		if errors.Is(err, repository.ErrNotFound) {
			return problem.NotFound()
		}
		if err != nil {
			return err
		}
		if err := a.repo.DecideDriver(ctx, userID, from, to, me, suspend); err != nil {
			return err
		}
		if after != nil {
			if err := after(ctx); err != nil {
				return err
			}
		}
		return a.deps.Audit.Record(ctx, audit.Entry{Action: action, TargetType: "DRIVER", TargetID: userID.String(), Reason: reason,
			Before: map[string]string{"status": before}, After: map[string]string{"status": to}})
	})
	if errors.Is(err, repository.ErrStale) {
		return DriverDetail{}, problem.InvalidState("This driver can't move to " + to + " from their current status.")
	}
	if err != nil {
		return DriverDetail{}, err
	}
	return a.Driver(ctx, userID)
}

// requiredDocuments are the driver documents approval needs.
var requiredDocuments = []string{"NIC", "DRIVING_LICENCE"}

// ApproveDriver approves a driver whose NIC and licence are approved and in date (409
// documents_not_approved otherwise, ADM-04). The approval is in the audit log with the staff id
// and request id (ADM-05).
func (a *Admin) ApproveDriver(ctx context.Context, userID uuid.UUID) (DriverDetail, error) {
	docs, err := a.repo.AdminDocuments(ctx, userID)
	if err != nil {
		return DriverDetail{}, err
	}
	today := lktime.Today(a.now())
	var missing []string
	for _, t := range requiredDocuments {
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
	if len(missing) > 0 {
		p := problem.Conflict(problem.CodeDocumentsNotApproved, "Approve the driver's documents first.")
		for _, t := range missing {
			p.Errors = append(p.Errors, problem.FieldError{Field: t, Code: "not_approved", Message: "Not approved."})
		}
		return DriverDetail{}, p
	}
	return a.decide(ctx, userID, []string{"ONBOARDING", "PENDING_REVIEW", "REJECTED"}, "APPROVED", "driver.approve", nil, nil)
}

// RejectDriver rejects a driver with a reason they see (ADM-06); they can fix it and resubmit.
func (a *Admin) RejectDriver(ctx context.Context, userID uuid.UUID, reason string) (DriverDetail, error) {
	r, err := checkReason(reason)
	if err != nil {
		return DriverDetail{}, err
	}
	return a.decide(ctx, userID, []string{"ONBOARDING", "PENDING_REVIEW"}, "REJECTED", "driver.reject", &r, nil)
}

// SuspendDriver suspends an approved driver and takes them offline; they can still ride as a
// customer.
func (a *Admin) SuspendDriver(ctx context.Context, userID uuid.UUID, reason string) (DriverDetail, error) {
	r, err := checkReason(reason)
	if err != nil {
		return DriverDetail{}, err
	}
	return a.decide(ctx, userID, []string{"APPROVED"}, "SUSPENDED", "driver.suspend", &r, func(ctx context.Context) error {
		if a.shifts == nil {
			return nil
		}
		return a.shifts.TakeOffline(ctx, userID, "SUSPENDED")
	})
}

// ReinstateDriver makes a suspended driver approved again.
func (a *Admin) ReinstateDriver(ctx context.Context, userID uuid.UUID, reason string) (DriverDetail, error) {
	r, err := checkReason(reason)
	if err != nil {
		return DriverDetail{}, err
	}
	return a.decide(ctx, userID, []string{"SUSPENDED"}, "APPROVED", "driver.reinstate", &r, nil)
}

// ReviewDocument approves (approve true) or rejects (with a reason) a pending NIC or licence.
func (a *Admin) ReviewDocument(ctx context.Context, docID uuid.UUID, approve bool, reason string) (repository.ReviewedDocument, error) {
	to, action := "APPROVED", "kyc.document.approve"
	var why *string
	if !approve {
		r, err := checkReason(reason)
		if err != nil {
			return repository.ReviewedDocument{}, err
		}
		to, action, why = "REJECTED", "kyc.document.reject", &r
	}
	me, err := staffID(ctx)
	if err != nil {
		return repository.ReviewedDocument{}, err
	}
	var driverID uuid.UUID
	err = a.tx.InTx(ctx, func(ctx context.Context) error {
		owner, docType, _, err := a.repo.LockDocument(ctx, docID)
		if errors.Is(err, repository.ErrNotFound) {
			return problem.NotFound()
		}
		if err != nil {
			return err
		}
		driverID = owner
		if err := a.repo.ReviewDocument(ctx, docID, to, me, why); err != nil {
			return err
		}
		return a.deps.Audit.Record(ctx, audit.Entry{Action: action, TargetType: "DRIVER_DOCUMENT", TargetID: docID.String(), Reason: why,
			After: map[string]string{"status": to, "document_type": docType, "driver_id": owner.String()}})
	})
	if errors.Is(err, repository.ErrStale) {
		return repository.ReviewedDocument{}, problem.InvalidState("This document has already been reviewed.")
	}
	if err != nil {
		return repository.ReviewedDocument{}, err
	}
	docs, err := a.repo.AdminDocuments(ctx, driverID)
	if err != nil {
		return repository.ReviewedDocument{}, err
	}
	for _, d := range docs {
		if d.ID == docID {
			return d, nil
		}
	}
	return repository.ReviewedDocument{}, problem.NotFound()
}

// DownloadTTL is how long a staff document link works.
const DownloadTTL = 5 * time.Minute

// Download returns a short-lived link to a driver or vehicle document file. Every download is in
// the audit log: these are identity documents.
func (a *Admin) Download(ctx context.Context, fileID uuid.UUID) (string, time.Time, error) {
	key, err := a.repo.FileKey(ctx, fileID)
	if errors.Is(err, repository.ErrNotFound) {
		key, err = a.deps.Fleet.FileKey(ctx, fileID)
		if errors.Is(err, ErrNoFile) {
			return "", time.Time{}, problem.NotFound()
		}
	}
	if err != nil {
		return "", time.Time{}, err
	}
	url, err := a.deps.Downloads.PresignGet(ctx, key, DownloadTTL)
	if err != nil {
		return "", time.Time{}, problem.ServiceUnavailable("Files are briefly unavailable. Please try again.").WithCause(err)
	}
	err = a.tx.InTx(ctx, func(ctx context.Context) error {
		return a.deps.Audit.Record(ctx, audit.Entry{Action: "kyc.file.download", TargetType: "FILE", TargetID: fileID.String()})
	})
	return url, a.now().Add(DownloadTTL), err
}

// FullName returns a person's full name (fleet shows owners' names to staff).
func (a *Admin) FullName(ctx context.Context, userID uuid.UUID) (string, error) {
	n, err := a.repo.Names(ctx, userID)
	if errors.Is(err, repository.ErrNotFound) {
		return "", nil
	}
	return n.FullName, err
}
