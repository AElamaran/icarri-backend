// Package service holds the identity module's business rules: sign-in with a one-time code,
// sessions, refresh-token rotation with reuse detection, sign-out, and the account data other
// modules read. It talks to storage only through the Repository interface, so its tests run
// without a database.
package service

import (
	"context"
	"log/slog"
	"net/netip"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/identity/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/authn"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/pii"
	"github.com/icarri/icarri-backend/internal/platform/ratelimit"
)

// Config holds the sign-in settings.
type Config struct {
	OTPMode         string // "bypass" until the SMS provider is ready (ADR 0005)
	BypassCode      string
	AppSessionTTL   time.Duration // absolute lifetime of a user session
	AppRefreshTTL   time.Duration // lifetime of one refresh token
	StaffSessionTTL time.Duration
	StaffRefreshTTL time.Duration
	DeletionGrace   time.Duration // how long a deletion request waits; 0 means 30 days
}

// Repository is the storage the service needs. internal/repository implements it on PostgreSQL;
// tests use an in-memory version.
type Repository interface {
	UserByPhoneIndex(ctx context.Context, bidx []byte) (repository.User, error)
	UserByID(ctx context.Context, id uuid.UUID) (repository.User, error)
	PhoneEnc(ctx context.Context, id uuid.UUID) ([]byte, error)
	CreateUser(ctx context.Context, u repository.NewUser) error
	RecordSignIn(ctx context.Context, userID uuid.UUID) error
	UpdateContact(ctx context.Context, userID uuid.UUID, email *repository.Email, language *string) error
	ActiveRoles(ctx context.Context, userID uuid.UUID) ([]string, error)
	GrantRole(ctx context.Context, userID uuid.UUID, role string) error
	Permissions(ctx context.Context, userID uuid.UUID) ([]string, error)
	UpsertDevice(ctx context.Context, d repository.Device) (uuid.UUID, error)
	CreateSession(ctx context.Context, s repository.Session) error
	CreateRefreshToken(ctx context.Context, id, sessionID uuid.UUID, hash []byte, expiresAt time.Time) error
	RefreshTokenByHash(ctx context.Context, hash []byte) (repository.RefreshToken, error)
	MarkRotated(ctx context.Context, oldID, newID uuid.UUID) error
	TouchSession(ctx context.Context, sessionID uuid.UUID) error
	RevokeSession(ctx context.Context, sessionID uuid.UUID, reason string) error
	CurrentLegalVersions(ctx context.Context) ([]repository.LegalVersion, error)
	RecordConsent(ctx context.Context, userID uuid.UUID, consentType string, docID uuid.UUID, app string, ip *netip.Addr) error
	HasConsented(ctx context.Context, userID, docID uuid.UUID) (bool, error)

	// Staff screens.
	StaffUsers(ctx context.Context, ids []uuid.UUID) ([]repository.StaffUser, error)
	UserStatus(ctx context.Context, id uuid.UUID) (string, error)
	SessionState(ctx context.Context, userID, sessionID uuid.UUID) (string, bool, error)
	CreateDeletionRequest(ctx context.Context, userID uuid.UUID, dueAt time.Time) error
	CancelDeletionRequests(ctx context.Context, userID uuid.UUID) error
	DueDeletions(ctx context.Context, now time.Time, limit int) ([]repository.DueDeletion, error)
	AnonymiseUser(ctx context.Context, userID uuid.UUID) error
	CompleteDeletion(ctx context.Context, requestID uuid.UUID) error
	SetUserStatus(ctx context.Context, id uuid.UUID, from, to string, reason *string) error
	RevokeUserSessions(ctx context.Context, userID uuid.UUID, reason string) error
}

// Service is the identity module's business logic.
type Service struct {
	cfg    Config
	tx     db.Transactor
	repo   Repository
	pii    *pii.Cipher
	tokens *authn.Tokens
	limits ratelimit.Counter
	log    *slog.Logger
	now    func() time.Time
}

// New returns the service.
func New(cfg Config, tx db.Transactor, repo Repository, cipher *pii.Cipher, tokens *authn.Tokens, limits ratelimit.Counter, log *slog.Logger) *Service {
	return &Service{cfg: cfg, tx: tx, repo: repo, pii: cipher, tokens: tokens, limits: limits, log: log, now: time.Now}
}

// Column names bind encrypted values to their columns (pii.Seal).
const (
	columnPhone = "identity.users.phone"
	columnEmail = "identity.users.email"
)

// Apps as stored in sessions and devices. The user web app keeps the CUSTOMER_WEB label (ADR 0003).
const (
	appMobile = "MOBILE_APP"
	appWeb    = "CUSTOMER_WEB"
	appAdmin  = "ADMIN_WEB"
)
