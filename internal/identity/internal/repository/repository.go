// Package repository is the identity module's database access: users, roles, devices, sessions,
// refresh tokens and consent. Only the identity module can import it. Every query is
// parameterised (ADR 0007) and runs on the caller's transaction when there is one (db.Q).
package repository

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

// ErrNotFound is returned when a row doesn't exist.
var ErrNotFound = errors.New("identity: not found")

// Repository implements the identity service's storage on PostgreSQL.
type Repository struct{ pool *pgxpool.Pool }

// New returns a Repository.
func New(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool} }

// User is the part of identity.users the module works with.
type User struct {
	ID        uuid.UUID
	Status    string
	PhoneHint string
	EmailHint *string
	Language  string
}

const userColumns = `id, status, phone_hint, email_hint, preferred_locale`

func scanUser(row pgx.Row) (User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Status, &u.PhoneHint, &u.EmailHint, &u.Language)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

// UserByPhoneIndex finds a user by phone blind index and locks the row for the transaction.
func (r *Repository) UserByPhoneIndex(ctx context.Context, bidx []byte) (User, error) {
	return scanUser(db.Q(ctx, r.pool).QueryRow(ctx,
		`SELECT `+userColumns+` FROM identity.users WHERE phone_bidx = $1 FOR UPDATE`, bidx))
}

// UserByID returns a user.
func (r *Repository) UserByID(ctx context.Context, id uuid.UUID) (User, error) {
	return scanUser(db.Q(ctx, r.pool).QueryRow(ctx,
		`SELECT `+userColumns+` FROM identity.users WHERE id = $1`, id))
}

// NewUser is a user to create.
type NewUser struct {
	ID        uuid.UUID
	PhoneEnc  []byte
	PhoneBidx []byte
	PhoneHint string
	Language  string
}

// CreateUser inserts a verified-phone user. A concurrent sign-in of the same new phone loses on
// users_phone_bidx_key; the caller retries the lookup.
// PhoneEnc returns the user's encrypted phone number, or ErrNotFound.
func (r *Repository) PhoneEnc(ctx context.Context, id uuid.UUID) ([]byte, error) {
	var enc []byte
	err := db.Q(ctx, r.pool).QueryRow(ctx, `SELECT phone_enc FROM identity.users WHERE id = $1`, id).Scan(&enc)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return enc, err
}

func (r *Repository) CreateUser(ctx context.Context, u NewUser) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		INSERT INTO identity.users (id, phone_enc, phone_bidx, phone_hint, phone_verified_at, preferred_locale)
		VALUES ($1, $2, $3, $4, now(), $5)`,
		u.ID, u.PhoneEnc, u.PhoneBidx, u.PhoneHint, u.Language)
	return err
}

// RecordSignIn stamps the sign-in and cancels a pending deletion (signing in again cancels it).
func (r *Repository) RecordSignIn(ctx context.Context, userID uuid.UUID) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE identity.users
		   SET last_login_at = now(),
		       status = CASE WHEN status = 'PENDING_DELETION' THEN 'ACTIVE' ELSE status END
		 WHERE id = $1`, userID)
	return err
}

// UpdateContact changes the email and language. A nil argument leaves the value unchanged.
func (r *Repository) UpdateContact(ctx context.Context, userID uuid.UUID, email *Email, language *string) error {
	q := db.Q(ctx, r.pool)
	if email != nil {
		if _, err := q.Exec(ctx, `
			UPDATE identity.users
			   SET email_enc = $2, email_bidx = $3, email_hint = $4,
			       email_verified_at = CASE WHEN $3::bytea IS NULL THEN NULL ELSE email_verified_at END
			 WHERE id = $1`, userID, email.Enc, email.Bidx, email.Hint); err != nil {
			return err
		}
	}
	if language != nil {
		if _, err := q.Exec(ctx, `UPDATE identity.users SET preferred_locale = $2 WHERE id = $1`, userID, *language); err != nil {
			return err
		}
	}
	return nil
}

// Email is an encrypted email; all fields nil clears it.
type Email struct {
	Enc  []byte
	Bidx []byte
	Hint *string
}

// ActiveRoles lists the user's current roles.
func (r *Repository) ActiveRoles(ctx context.Context, userID uuid.UUID) ([]string, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT role_code FROM identity.user_roles
		 WHERE user_id = $1 AND revoked_at IS NULL ORDER BY role_code`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// GrantRole gives a role; granting an active role again does nothing.
func (r *Repository) GrantRole(ctx context.Context, userID uuid.UUID, role string) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		INSERT INTO identity.user_roles (user_id, role_code) VALUES ($1, $2)
		ON CONFLICT (user_id, role_code) WHERE revoked_at IS NULL DO NOTHING`, userID, role)
	return err
}

// Permissions lists the permission codes of the user's active roles (staff screens use them).
func (r *Repository) Permissions(ctx context.Context, userID uuid.UUID) ([]string, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT DISTINCT rp.permission_code
		  FROM identity.user_roles ur
		  JOIN identity.role_permissions rp ON rp.role_code = ur.role_code
		 WHERE ur.user_id = $1 AND ur.revoked_at IS NULL
		 ORDER BY 1`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Device describes the app installation signing in.
type Device struct {
	UserID      uuid.UUID
	App         string // MOBILE_APP, CUSTOMER_WEB, ADMIN_WEB
	Platform    string // ANDROID, IOS, WEB
	Fingerprint []byte // SHA-256 of the install id
	Model       *string
	OSVersion   *string
	AppVersion  *string
}

// UpsertDevice records the device and returns its id.
func (r *Repository) UpsertDevice(ctx context.Context, d Device) (uuid.UUID, error) {
	var id uuid.UUID
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		INSERT INTO identity.devices (user_id, app, platform, fingerprint_hash, model, os_version, app_version)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (user_id, app, fingerprint_hash) DO UPDATE
		   SET last_seen_at = now(), platform = EXCLUDED.platform, model = EXCLUDED.model,
		       os_version = EXCLUDED.os_version, app_version = EXCLUDED.app_version
		RETURNING id`,
		d.UserID, d.App, d.Platform, d.Fingerprint, d.Model, d.OSVersion, d.AppVersion).Scan(&id)
	return id, err
}

// Session is a new sign-in session.
type Session struct {
	ID        uuid.UUID
	UserID    uuid.UUID
	DeviceID  *uuid.UUID
	App       string
	IP        *netip.Addr
	UserAgent *string
	ExpiresAt time.Time
}

// CreateSession inserts a session.
func (r *Repository) CreateSession(ctx context.Context, s Session) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		INSERT INTO identity.sessions (id, user_id, device_id, app, created_ip, user_agent, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		s.ID, s.UserID, s.DeviceID, s.App, s.IP, s.UserAgent, s.ExpiresAt)
	return err
}

// CreateRefreshToken stores a refresh token's hash.
func (r *Repository) CreateRefreshToken(ctx context.Context, id, sessionID uuid.UUID, hash []byte, expiresAt time.Time) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		INSERT INTO identity.refresh_tokens (id, session_id, token_hash, expires_at) VALUES ($1, $2, $3, $4)`,
		id, sessionID, hash, expiresAt)
	return err
}

// RefreshToken is a stored refresh token with its session and user state.
type RefreshToken struct {
	ID               uuid.UUID
	SessionID        uuid.UUID
	UserID           uuid.UUID
	ExpiresAt        time.Time
	Rotated          bool
	Revoked          bool
	SessionApp       string
	SessionRevoked   bool
	SessionExpiresAt time.Time
	UserStatus       string
}

// RefreshTokenByHash finds a refresh token and locks it for the transaction.
func (r *Repository) RefreshTokenByHash(ctx context.Context, hash []byte) (RefreshToken, error) {
	var t RefreshToken
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT rt.id, rt.session_id, s.user_id, rt.expires_at, rt.rotated_at IS NOT NULL, rt.revoked_at IS NOT NULL,
		       s.app, s.revoked_at IS NOT NULL, s.expires_at, u.status
		  FROM identity.refresh_tokens rt
		  JOIN identity.sessions s ON s.id = rt.session_id
		  JOIN identity.users u ON u.id = s.user_id
		 WHERE rt.token_hash = $1
		   FOR UPDATE OF rt`, hash).Scan(
		&t.ID, &t.SessionID, &t.UserID, &t.ExpiresAt, &t.Rotated, &t.Revoked,
		&t.SessionApp, &t.SessionRevoked, &t.SessionExpiresAt, &t.UserStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return RefreshToken{}, ErrNotFound
	}
	return t, err
}

// MarkRotated records that a token was exchanged for its replacement.
func (r *Repository) MarkRotated(ctx context.Context, oldID, newID uuid.UUID) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE identity.refresh_tokens SET rotated_at = now(), replaced_by_id = $2 WHERE id = $1`, oldID, newID)
	return err
}

// TouchSession records activity on a session.
func (r *Repository) TouchSession(ctx context.Context, sessionID uuid.UUID) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `UPDATE identity.sessions SET last_seen_at = now() WHERE id = $1`, sessionID)
	return err
}

// RevokeSession ends a session and every refresh token in it.
func (r *Repository) RevokeSession(ctx context.Context, sessionID uuid.UUID, reason string) error {
	q := db.Q(ctx, r.pool)
	if _, err := q.Exec(ctx, `
		UPDATE identity.sessions SET revoked_at = now(), revoke_reason = $2
		 WHERE id = $1 AND revoked_at IS NULL`, sessionID, reason); err != nil {
		return err
	}
	_, err := q.Exec(ctx, `
		UPDATE identity.refresh_tokens SET revoked_at = now()
		 WHERE session_id = $1 AND revoked_at IS NULL`, sessionID)
	return err
}

// LegalVersion is a published Terms or Privacy version.
type LegalVersion struct {
	ID          uuid.UUID
	DocType     string
	Version     string
	URL         string
	EffectiveAt time.Time
}

// CurrentLegalVersions returns the version in force for each document type.
func (r *Repository) CurrentLegalVersions(ctx context.Context) ([]LegalVersion, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT DISTINCT ON (doc_type) id, doc_type, version, content_url, effective_at
		  FROM identity.legal_document_versions
		 WHERE effective_at <= now()
		 ORDER BY doc_type, effective_at DESC`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (LegalVersion, error) {
		var v LegalVersion
		err := row.Scan(&v.ID, &v.DocType, &v.Version, &v.URL, &v.EffectiveAt)
		return v, err
	})
}

// RecordConsent appends a consent record.
func (r *Repository) RecordConsent(ctx context.Context, userID uuid.UUID, consentType string, docID uuid.UUID, app string, ip *netip.Addr) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		INSERT INTO identity.consent_records (user_id, consent_type, document_version_id, granted, source_app, ip)
		VALUES ($1, $2, $3, true, $4, $5)`, userID, consentType, docID, app, ip)
	return err
}

// HasConsented reports whether the user accepted that document version.
func (r *Repository) HasConsented(ctx context.Context, userID, docID uuid.UUID) (bool, error) {
	var ok bool
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM identity.consent_records
		                WHERE user_id = $1 AND document_version_id = $2 AND granted)`, userID, docID).Scan(&ok)
	return ok, err
}
