package profile

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/internal/fleet"
	"github.com/icarri/icarri-backend/internal/identity"
	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/audit"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
	"github.com/icarri/icarri-backend/internal/profile/handler"
	"github.com/icarri/icarri-backend/internal/profile/internal/repository"
	"github.com/icarri/icarri-backend/internal/profile/service"
)

// Public types other modules and the wiring use.
type (
	// Accounts is what the module needs from the identity module.
	Accounts = service.Accounts
	// Vehicles is what driver onboarding needs from the fleet module.
	Vehicles = service.Vehicles
	// Cipher encrypts document numbers (platform/pii).
	Cipher = service.Cipher
	// Uploads issues and claims document uploads (platform/uploads).
	Uploads = service.Uploads
)

// Repository is the storage the module needs; tests pass an in-memory one.
type Repository interface {
	service.Repository
	service.OnboardingRepository
	service.AdminRepository
	service.ExtrasRepository
}

// StaffAccounts is what the staff screens need from the identity module.
type StaffAccounts interface {
	StaffAccounts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]identity.StaffAccount, error)
	UserByPhone(ctx context.Context, phone string) (uuid.UUID, bool, error)
	Suspend(ctx context.Context, userID uuid.UUID, reason string) error
	Reactivate(ctx context.Context, userID uuid.UUID) error
}

// FleetAdmin is what the driver review screen needs from the fleet module.
type FleetAdmin interface {
	OwnerVehicles(ctx context.Context, ownerID uuid.UUID) ([]api.AdminVehicle, error)
	FileKey(ctx context.Context, fileID uuid.UUID) (string, error)
}

// Deps are what the module needs besides its storage.
type Deps struct {
	Accounts  Accounts
	Vehicles  Vehicles
	Cipher    Cipher
	Uploads   Uploads
	Staff     StaffAccounts     // staff screens: accounts, phone search, suspension
	Fleet     FleetAdmin        // staff screens: the driver's vehicles and their files
	Downloads service.Downloads // staff screens: links to document files
	Audit     audit.Recorder
}

// Module is the profile module: wiring and its public API.
type Module struct {
	svc        *service.Service
	onboarding *service.Onboarding
	admin      *service.Admin
	extras     *service.Extras
}

// staffAccounts adapts identity's accounts and errors to the staff side's.
type staffAccounts struct{ StaffAccounts }

func (s staffAccounts) Accounts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]service.AccountView, error) {
	accounts, err := s.StaffAccounts.StaffAccounts(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]service.AccountView, len(accounts))
	for id, a := range accounts {
		out[id] = service.AccountView{Status: a.Status, PhoneHint: a.PhoneHint, EmailHint: a.EmailHint, Roles: a.Roles,
			CreatedAt: a.CreatedAt, LastLoginAt: a.LastLoginAt, SuspendedReason: a.SuspendedReason}
	}
	return out, nil
}

func (s staffAccounts) Suspend(ctx context.Context, userID uuid.UUID, reason string) error {
	return accountError(s.StaffAccounts.Suspend(ctx, userID, reason))
}

func (s staffAccounts) Reactivate(ctx context.Context, userID uuid.UUID) error {
	return accountError(s.StaffAccounts.Reactivate(ctx, userID))
}

func accountError(err error) error {
	switch {
	case errors.Is(err, identity.ErrNoAccount):
		return service.ErrNoAccount
	case errors.Is(err, identity.ErrWrongStatus):
		return service.ErrAccountStatus
	}
	return err
}

// fleetFiles adapts fleet's "no such file" to the service's.
type fleetFiles struct{ FleetAdmin }

func (f fleetFiles) FileKey(ctx context.Context, id uuid.UUID) (string, error) {
	key, err := f.FleetAdmin.FileKey(ctx, id)
	if errors.Is(err, fleet.ErrFileNotFound) {
		return "", service.ErrNoFile
	}
	return key, err
}

// New wires the module on PostgreSQL.
func New(pool *pgxpool.Pool, d Deps) *Module {
	return wire(db.Pool{Pool: pool}, repository.New(pool), d)
}

// NewWithRepository wires the module on the given repository without database transactions
// (end-to-end tests with an in-memory repository).
func NewWithRepository(repo Repository, d Deps) *Module {
	return wire(db.NoTx{}, repo, d)
}

func wire(tx db.Transactor, repo Repository, d Deps) *Module {
	return &Module{
		svc:        service.New(tx, repo, d.Accounts),
		onboarding: service.NewOnboarding(tx, repo, d.Cipher, d.Uploads, d.Vehicles),
		extras:     service.NewExtras(tx, repo, d.Cipher),
		admin: service.NewAdmin(tx, repo, service.AdminDeps{
			Accounts: staffAccounts{d.Staff}, Fleet: fleetFiles{d.Fleet}, Downloads: d.Downloads, Audit: d.Audit,
		}),
	}
}

// Register adds the module's routes.
func (m *Module) Register(g httpx.Groups) {
	handler.New(m.svc).Register(g)
	handler.NewOnboarding(m.onboarding).Register(g)
	handler.NewAdmin(m.admin).Register(g)
	handler.NewExtras(m.extras).Register(g)
}

// Shifts takes a suspended driver offline (the dispatch module).
type Shifts = service.Shifts

// UseShifts sets how suspended drivers are taken offline (dispatch depends on profile, so it is
// linked later).
func (m *Module) UseShifts(s Shifts) { m.admin.UseShifts(s) }

// FullName returns a person's full name (fleet shows owners' names to staff).
func (m *Module) FullName(ctx context.Context, userID uuid.UUID) (string, error) {
	return m.admin.FullName(ctx, userID)
}

// Card is how a person appears to the other party of a trip.
type Card = service.Card

// Card returns the user's card (trips).
func (m *Module) Card(ctx context.Context, userID uuid.UUID) (Card, error) {
	return m.svc.Card(ctx, userID)
}

// SetRating stores a person's new average rating as a DRIVER or CUSTOMER (reviews).
func (m *Module) SetRating(ctx context.Context, userID uuid.UUID, role string, avg *float64, count int) error {
	return m.svc.SetRating(ctx, userID, role, avg, count)
}

// RequireApprovedDriver refuses driver endpoints that need an approved driver profile, such as
// posting and running trips (403 driver_not_approved, TRIP-15). Onboarding doesn't use it.
func (m *Module) RequireApprovedDriver() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			p, ok := reqctx.PrincipalFrom(c.Request().Context())
			if !ok {
				return problem.Unauthenticated()
			}
			approved, err := m.svc.DriverApproved(c.Request().Context(), p.UserID)
			if err != nil {
				return err
			}
			if !approved {
				return problem.DriverNotApproved()
			}
			return next(c)
		}
	}
}

// Me builds the signed-in user's profile in the contract's shape (identity uses it after sign-in).
func (m *Module) Me(ctx context.Context, userID uuid.UUID) (api.Me, error) {
	me, err := m.svc.Me(ctx, userID)
	if err != nil {
		return api.Me{}, err
	}
	return handler.ToAPI(me), nil
}

// RequireComplete refuses customer and driver endpoints until the user has saved their name
// (403 profile_incomplete, PROF-11).
func (m *Module) RequireComplete() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			p, ok := reqctx.PrincipalFrom(c.Request().Context())
			if !ok {
				return problem.Unauthenticated()
			}
			done, err := m.svc.Complete(c.Request().Context(), p.UserID)
			if err != nil {
				return err
			}
			if !done {
				return problem.ProfileIncomplete()
			}
			return next(c)
		}
	}
}

// Anonymise removes the user's personal data from this module when their account is anonymised
// (identity's anonymise job, in its transaction).
func (m *Module) Anonymise(ctx context.Context, userID uuid.UUID) error {
	return m.extras.Anonymise(ctx, userID)
}
