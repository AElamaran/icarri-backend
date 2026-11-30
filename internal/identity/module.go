package identity

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/internal/identity/handler"
	"github.com/icarri/icarri-backend/internal/identity/internal/repository"
	"github.com/icarri/icarri-backend/internal/identity/service"
	"github.com/icarri/icarri-backend/internal/platform/audit"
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
	// StaffAccount is an account as staff screens show it.
	StaffAccount = service.StaffAccount
	Contact      = service.Contact
	Config       = service.Config
	MeFunc       = handler.MeFunc
	// Repository is the storage the module needs; tests pass an in-memory one.
	Repository = service.Repository
)

// Errors other modules may check.
var (
	ErrNoAccount   = service.ErrNoAccount   // the user doesn't exist
	ErrWrongStatus = service.ErrWrongStatus // suspend an account that isn't active, or reactivate one that isn't suspended
)

// Deps are what the module needs.
type Deps struct {
	Config Config
	Pool   *pgxpool.Pool
	PII    *pii.Cipher
	Tokens *authn.Tokens
	Limits ratelimit.Counter
	Log    *slog.Logger
	Audit  audit.Store // the Core API's audit log: account deletions, and the admin audit view
}

// Module is the identity module: wiring and its public API.
type Module struct {
	svc      *service.Service
	me       MeFunc
	audit    *service.AuditLog
	deletion *service.Deletion
}

// New wires the module on PostgreSQL.
func New(d Deps) *Module {
	return wire(db.Pool{Pool: d.Pool}, repository.New(d.Pool), d)
}

func wire(tx db.Transactor, repo Repository, d Deps) *Module {
	return &Module{
		svc:      service.New(d.Config, tx, repo, d.PII, d.Tokens, d.Limits, d.Log),
		audit:    service.NewAuditLog(d.Audit),
		deletion: service.NewDeletion(tx, repo, d.Audit, d.Config.DeletionGrace),
	}
}

// NewWithRepository wires the module on the given repository without database transactions
// (end-to-end tests with an in-memory repository).
func NewWithRepository(d Deps, repo Repository) *Module {
	return wire(db.NoTx{}, repo, d)
}

// DeletionBlocker is a module that can hold up an account deletion (trips, dispatch, wallet).
type DeletionBlocker = service.DeletionBlocker

// UseDeletionBlockers sets the modules that can hold up an account deletion; they depend on
// identity, so they are linked later.
func (m *Module) UseDeletionBlockers(b ...DeletionBlocker) { m.deletion.UseBlockers(b...) }

// Anonymiser is a module that holds personal data and removes it when an account is anonymised.
type Anonymiser = service.Anonymiser

// UseAnonymisers sets the modules that hold personal data; they depend on identity.
func (m *Module) UseAnonymisers(a ...Anonymiser) { m.deletion.UseAnonymisers(a...) }

// AnonymiseDue is the identity.anonymise job: accounts past their deletion grace are anonymised.
func (m *Module) AnonymiseDue(ctx context.Context) error { return m.deletion.AnonymiseDue(ctx) }

// Names gives people's full names (the profile module).
type Names = service.Names

// AuditSource is another database's audit log (the Payments service's, through wallet).
type AuditSource = service.AuditSource

// UseAudit sets the audit view's actor names and the Payments service's log; those modules depend
// on identity, so they are linked later.
func (m *Module) UseAudit(names Names, payments AuditSource) { m.audit.Use(names, payments) }

// UseMe sets how the signed-in user's profile is built (the profile module provides it).
func (m *Module) UseMe(f MeFunc) { m.me = f }

// Register adds the module's routes.
func (m *Module) Register(g httpx.Groups) {
	handler.New(m.svc, func() handler.MeFunc { return m.me }).Register(g)
	handler.NewAudit(m.audit).Register(g)
	handler.NewAccount(m.deletion).Register(g)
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

// RequireActive refuses an access token whose session has ended (401 session_revoked) or whose
// account is suspended (403 account_suspended), so logout and suspension take effect at once
// rather than when the token expires (ADM-07). It runs after the token check on signed-in groups.
func (m *Module) RequireActive() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			p, ok := reqctx.PrincipalFrom(c.Request().Context())
			if !ok {
				return problem.Unauthenticated()
			}
			switch err := m.svc.Allowed(c.Request().Context(), p.UserID, p.SessionID); {
			case errors.Is(err, service.ErrNoAccount):
				return problem.Unauthenticated()
			case errors.Is(err, service.ErrSessionEnded):
				return problem.SessionRevoked()
			case errors.Is(err, service.ErrSuspended):
				return problem.AccountSuspended()
			case err != nil:
				return err
			}
			return next(c)
		}
	}
}

// StaffAccounts returns the accounts of the users for staff screens; unknown ids are left out.
func (m *Module) StaffAccounts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]StaffAccount, error) {
	return m.svc.StaffAccounts(ctx, ids)
}

// Suspend suspends an active account and revokes its sessions (ADM-07); it joins the caller's
// transaction. ErrNoAccount or ErrWrongStatus when it can't.
func (m *Module) Suspend(ctx context.Context, userID uuid.UUID, reason string) error {
	return m.svc.Suspend(ctx, userID, reason)
}

// Reactivate makes a suspended account active again; it joins the caller's transaction.
func (m *Module) Reactivate(ctx context.Context, userID uuid.UUID) error {
	return m.svc.Reactivate(ctx, userID)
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
