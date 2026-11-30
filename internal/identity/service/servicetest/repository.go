// Package servicetest provides an in-memory identity repository for tests of the identity
// service and handlers.
package servicetest

import (
	"context"
	"encoding/hex"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/icarri/icarri-backend/internal/identity/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/db"
)

// Repository is an in-memory identity repository for tests.
type Repository struct {
	mu        sync.Mutex
	Users     map[uuid.UUID]*User
	ByPhone   map[string]uuid.UUID
	Roles     map[uuid.UUID][]string
	Sessions  map[uuid.UUID]*Session
	Tokens    map[string]*repository.RefreshToken // by hash hex
	Legal     []repository.LegalVersion
	Consents  map[uuid.UUID][]uuid.UUID
	Deletions []DeletionRequest
}

// User is a stored user.
type User struct {
	repository.User
	PhoneEnc        []byte
	Created         time.Time
	LastLogin       *time.Time
	SuspendedReason *string
}

// PhoneEnc returns a user's encrypted phone number.
func (m *Repository) PhoneEnc(_ context.Context, id uuid.UUID) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.Users[id]
	if !ok {
		return nil, repository.ErrNotFound
	}
	return u.PhoneEnc, nil
}

// Session is a stored session; Revoked holds the revoke reason.
type Session struct {
	repository.Session
	Revoked string
}

// NewRepository returns an empty repository with current Terms and Privacy versions.
func NewRepository() *Repository {
	return &Repository{
		Users: map[uuid.UUID]*User{}, ByPhone: map[string]uuid.UUID{}, Roles: map[uuid.UUID][]string{},
		Sessions: map[uuid.UUID]*Session{}, Tokens: map[string]*repository.RefreshToken{}, Consents: map[uuid.UUID][]uuid.UUID{},
		Legal: []repository.LegalVersion{
			{ID: uuid.New(), DocType: "TERMS", Version: "2026-11", URL: "https://icarri.lk/legal/terms/2026-11",
				EffectiveAt: time.Date(2026, 10, 31, 18, 30, 0, 0, time.UTC)}, // 1 November in Sri Lanka
			{ID: uuid.New(), DocType: "PRIVACY", Version: "2026-11", URL: "https://icarri.lk/legal/privacy/2026-11",
				EffectiveAt: time.Date(2026, 10, 31, 18, 30, 0, 0, time.UTC)},
		},
	}
}

func (m *Repository) UserByPhoneIndex(_ context.Context, bidx []byte) (repository.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.ByPhone[hex.EncodeToString(bidx)]
	if !ok {
		return repository.User{}, repository.ErrNotFound
	}
	return m.Users[id].User, nil
}

func (m *Repository) UserByID(_ context.Context, id uuid.UUID) (repository.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.Users[id]
	if !ok {
		return repository.User{}, repository.ErrNotFound
	}
	return u.User, nil
}

func (m *Repository) CreateUser(_ context.Context, u repository.NewUser) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := hex.EncodeToString(u.PhoneBidx)
	if _, dup := m.ByPhone[k]; dup {
		return &pgconn.PgError{Code: db.CodeUniqueViolation, ConstraintName: "users_phone_bidx_key"}
	}
	m.ByPhone[k] = u.ID
	m.Users[u.ID] = &User{User: repository.User{ID: u.ID, Status: "ACTIVE", PhoneHint: u.PhoneHint, Language: u.Language}, PhoneEnc: u.PhoneEnc, Created: time.Now()}
	return nil
}

func (m *Repository) RecordSignIn(_ context.Context, id uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Users[id].Status == "PENDING_DELETION" {
		m.Users[id].Status = "ACTIVE"
	}
	m.Users[id].LastLogin = now()
	return nil
}

func (m *Repository) UpdateContact(_ context.Context, id uuid.UUID, e *repository.Email, lang *string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e != nil {
		m.Users[id].EmailHint = e.Hint
	}
	if lang != nil {
		m.Users[id].Language = *lang
	}
	return nil
}

func (m *Repository) ActiveRoles(_ context.Context, id uuid.UUID) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := slices.Clone(m.Roles[id])
	slices.Sort(r)
	return r, nil
}

func (m *Repository) GrantRole(_ context.Context, id uuid.UUID, role string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !slices.Contains(m.Roles[id], role) {
		m.Roles[id] = append(m.Roles[id], role)
	}
	return nil
}

// rolePermissions mirrors the staff rows seeded in identity.role_permissions.
var rolePermissions = map[string][]string{
	"SUPPORT":     {"sos.handle"},
	"FINANCE":     {"payout.approve", "audit.view"},
	"ADMIN":       {"kyc.review", "user.suspend", "sos.handle", "audit.view"},
	"SUPER_ADMIN": {"kyc.review", "user.suspend", "role.grant", "audit.view"},
}

func (m *Repository) Permissions(_ context.Context, id uuid.UUID) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, role := range m.Roles[id] {
		for _, p := range rolePermissions[role] {
			if !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

func (m *Repository) UpsertDevice(context.Context, repository.Device) (uuid.UUID, error) {
	return uuid.New(), nil
}

func (m *Repository) CreateSession(_ context.Context, s repository.Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Sessions[s.ID] = &Session{Session: s}
	return nil
}

func (m *Repository) CreateRefreshToken(_ context.Context, id, sessionID uuid.UUID, hash []byte, exp time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.Sessions[sessionID]
	m.Tokens[hex.EncodeToString(hash)] = &repository.RefreshToken{
		ID: id, SessionID: sessionID, UserID: s.UserID, ExpiresAt: exp, SessionApp: s.App, SessionExpiresAt: s.ExpiresAt,
	}
	return nil
}

func (m *Repository) RefreshTokenByHash(_ context.Context, hash []byte) (repository.RefreshToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.Tokens[hex.EncodeToString(hash)]
	if !ok {
		return repository.RefreshToken{}, repository.ErrNotFound
	}
	out := *t
	out.SessionRevoked = m.Sessions[t.SessionID].Revoked != ""
	out.UserStatus = m.Users[t.UserID].Status
	return out, nil
}

func (m *Repository) MarkRotated(_ context.Context, oldID, _ uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.Tokens {
		if t.ID == oldID {
			t.Rotated = true
		}
	}
	return nil
}

func (m *Repository) TouchSession(context.Context, uuid.UUID) error { return nil }

func (m *Repository) RevokeSession(_ context.Context, id uuid.UUID, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Sessions[id].Revoked == "" {
		m.Sessions[id].Revoked = reason
	}
	for _, t := range m.Tokens {
		if t.SessionID == id {
			t.Revoked = true
		}
	}
	return nil
}

func (m *Repository) CurrentLegalVersions(context.Context) ([]repository.LegalVersion, error) {
	return m.Legal, nil
}

func (m *Repository) RecordConsent(_ context.Context, userID uuid.UUID, _ string, docID uuid.UUID, _ string, _ *netip.Addr) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Consents[userID] = append(m.Consents[userID], docID)
	return nil
}

func (m *Repository) HasConsented(_ context.Context, userID, docID uuid.UUID) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Contains(m.Consents[userID], docID), nil
}
