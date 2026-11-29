package profile

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/internal/platform/api"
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
}

// Deps are what the module needs besides its storage.
type Deps struct {
	Accounts Accounts
	Vehicles Vehicles
	Cipher   Cipher
	Uploads  Uploads
}

// Module is the profile module: wiring and its public API.
type Module struct {
	svc        *service.Service
	onboarding *service.Onboarding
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
	}
}

// Register adds the module's routes.
func (m *Module) Register(g httpx.Groups) {
	handler.New(m.svc).Register(g)
	handler.NewOnboarding(m.onboarding).Register(g)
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
