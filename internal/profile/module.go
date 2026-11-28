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

// Accounts is what the module needs from the identity module.
type Accounts = service.Accounts

// Repository is the storage the module needs; tests pass an in-memory one.
type Repository = service.Repository

// Module is the profile module: wiring and its public API.
type Module struct{ svc *service.Service }

// New wires the module on PostgreSQL.
func New(pool *pgxpool.Pool, accounts Accounts) *Module {
	return &Module{svc: service.New(db.Pool{Pool: pool}, repository.New(pool), accounts)}
}

// NewWithRepository wires the module on the given repository without database transactions
// (end-to-end tests with an in-memory repository).
func NewWithRepository(repo Repository, accounts Accounts) *Module {
	return &Module{svc: service.New(db.NoTx{}, repo, accounts)}
}

// Register adds the module's routes.
func (m *Module) Register(g httpx.Groups) { handler.New(m.svc).Register(g) }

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
