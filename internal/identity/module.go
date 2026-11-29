package identity

import (
	"context"
	"log/slog"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/internal/identity/handler"
	"github.com/icarri/icarri-backend/internal/identity/internal/repository"
	"github.com/icarri/icarri-backend/internal/identity/service"
	"github.com/icarri/icarri-backend/internal/platform/authn"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/pii"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/ratelimit"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// Public types other modules use.
type (
	Account = service.Account
	Contact = service.Contact
	Config  = service.Config
	MeFunc  = handler.MeFunc
	// Repository is the storage the module needs; tests pass an in-memory one.
	Repository = service.Repository
)

// ErrNoAccount means the user doesn't exist.
var ErrNoAccount = service.ErrNoAccount

// Deps are what the module needs.
type Deps struct {
	Config Config
	Pool   *pgxpool.Pool
	PII    *pii.Cipher
	Tokens *authn.Tokens
	Limits ratelimit.Counter
	Log    *slog.Logger
}

// Module is the identity module: wiring and its public API.
type Module struct {
	svc *service.Service
	me  MeFunc
}

// New wires the module on PostgreSQL.
func New(d Deps) *Module {
	repo := repository.New(d.Pool)
	return &Module{svc: service.New(d.Config, db.Pool{Pool: d.Pool}, repo, d.PII, d.Tokens, d.Limits, d.Log)}
}

// NewWithRepository wires the module on the given repository without database transactions
// (end-to-end tests with an in-memory repository).
func NewWithRepository(d Deps, repo Repository) *Module {
	return &Module{svc: service.New(d.Config, db.NoTx{}, repo, d.PII, d.Tokens, d.Limits, d.Log)}
}

// UseMe sets how the signed-in user's profile is built (the profile module provides it).
func (m *Module) UseMe(f MeFunc) { m.me = f }

// Register adds the module's routes.
func (m *Module) Register(g httpx.Groups) {
	handler.New(m.svc, func() handler.MeFunc { return m.me }).Register(g)
}

// RequirePermission refuses admin routes to staff without the permission (403 forbidden,
// ADM-03). Permissions come from the staff member's roles.
func (m *Module) RequirePermission(permission string) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			p, ok := reqctx.PrincipalFrom(c.Request().Context())
			if !ok || p.Audience != reqctx.AudienceAdmin {
				return problem.Unauthenticated()
			}
			perms, err := m.svc.Permissions(c.Request().Context(), p.UserID)
			if err != nil {
				return err
			}
			if !slices.Contains(perms, permission) {
				return problem.Forbidden()
			}
			return next(c)
		}
	}
}

// UserByPhone finds a user by exact phone number through the blind index (ADM-11); false when
// there is none.
func (m *Module) UserByPhone(ctx context.Context, phone string) (uuid.UUID, bool, error) {
	return m.svc.UserByPhone(ctx, phone)
}

// Phone returns a user's phone number (trips shows it to the other party while a booking is active).
func (m *Module) Phone(ctx context.Context, userID uuid.UUID) (string, error) {
	return m.svc.Phone(ctx, userID)
}

// Account returns a user's identity data (other modules).
func (m *Module) Account(ctx context.Context, userID uuid.UUID) (Account, error) {
	return m.svc.Account(ctx, userID)
}

// UpdateContact changes email and language; it joins the caller's transaction.
func (m *Module) UpdateContact(ctx context.Context, userID uuid.UUID, c Contact) error {
	return m.svc.UpdateContact(ctx, userID, c)
}

// GrantRole gives a user a role; it joins the caller's transaction.
func (m *Module) GrantRole(ctx context.Context, userID uuid.UUID, role string) error {
	return m.svc.GrantRole(ctx, userID, role)
}
