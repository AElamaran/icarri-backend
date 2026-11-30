package repository

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

// ErrStale means the row was not in the expected status.
var ErrStale = errors.New("identity: status changed")

// StaffUser is a user as staff screens show them: sign-in identifiers as hints only.
type StaffUser struct {
	User
	Roles           []string
	CreatedAt       time.Time
	LastLoginAt     *time.Time
	SuspendedReason *string
}

// StaffUsers returns the users with their active roles; ids that don't exist are left out.
func (r *Repository) StaffUsers(ctx context.Context, ids []uuid.UUID) ([]StaffUser, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT u.id, u.status, coalesce(u.phone_hint, ''), u.email_hint, u.preferred_locale,
		       coalesce((SELECT array_agg(ur.role_code ORDER BY ur.role_code) FROM identity.user_roles ur
		                  WHERE ur.user_id = u.id AND ur.revoked_at IS NULL), '{}'),
		       u.created_at, u.last_login_at, u.suspended_reason
		  FROM identity.users u
		 WHERE u.id = ANY($1::uuid[])`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (StaffUser, error) {
		var u StaffUser
		return u, r.Scan(&u.ID, &u.Status, &u.PhoneHint, &u.EmailHint, &u.Language, &u.Roles, &u.CreatedAt, &u.LastLoginAt, &u.SuspendedReason)
	})
}

// SessionState returns the user's status and whether the session is still open (not revoked,
// not expired, and the user's), or ErrNotFound when there is no such user.
func (r *Repository) SessionState(ctx context.Context, userID, sessionID uuid.UUID) (string, bool, error) {
	var status string
	var open bool
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		SELECT u.status, coalesce(s.revoked_at IS NULL AND s.expires_at > now(), false)
		  FROM identity.users u LEFT JOIN identity.sessions s ON s.id = $2 AND s.user_id = u.id
		 WHERE u.id = $1`, userID, sessionID).Scan(&status, &open)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, ErrNotFound
	}
	return status, open, err
}

// UserStatus returns a user's status, or ErrNotFound.
func (r *Repository) UserStatus(ctx context.Context, id uuid.UUID) (string, error) {
	u, err := r.UserByID(ctx, id)
	return u.Status, err
}

// SetUserStatus moves a user from one status to another; SUSPENDED records the reason and any
// other status clears it. ErrStale when the user isn't in from.
func (r *Repository) SetUserStatus(ctx context.Context, id uuid.UUID, from, to string, reason *string) error {
	tag, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE identity.users SET status = $3, suspended_reason = CASE WHEN $3 = 'SUSPENDED' THEN $4 END
		 WHERE id = $1 AND status = $2`, id, from, to, reason)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrStale
	}
	return nil
}

// RevokeUserSessions ends every open session of the user and their refresh tokens.
func (r *Repository) RevokeUserSessions(ctx context.Context, userID uuid.UUID, reason string) error {
	q := db.Q(ctx, r.pool)
	if _, err := q.Exec(ctx, `
		UPDATE identity.refresh_tokens SET revoked_at = now()
		 WHERE revoked_at IS NULL AND session_id IN (SELECT id FROM identity.sessions WHERE user_id = $1 AND revoked_at IS NULL)`, userID); err != nil {
		return err
	}
	_, err := q.Exec(ctx, `
		UPDATE identity.sessions SET revoked_at = now(), revoke_reason = $2
		 WHERE user_id = $1 AND revoked_at IS NULL`, userID, reason)
	return err
}

// CreateDeletionRequest records a PDPA request to delete the account, due at the time.
func (r *Repository) CreateDeletionRequest(ctx context.Context, userID uuid.UUID, dueAt time.Time) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		INSERT INTO identity.data_subject_requests (user_id, request_type, status, due_at) VALUES ($1, 'DELETE', 'RECEIVED', $2)`, userID, dueAt)
	return err
}

// CancelDeletionRequests closes the user's open deletion requests: they signed in again.
func (r *Repository) CancelDeletionRequests(ctx context.Context, userID uuid.UUID) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE identity.data_subject_requests
		   SET status = 'REJECTED', completed_at = now(), notes = 'Cancelled: the user signed in again.'
		 WHERE user_id = $1 AND request_type = 'DELETE' AND status IN ('RECEIVED', 'VERIFIED')`, userID)
	return err
}

// DueDeletion is a deletion request whose grace period has passed.
type DueDeletion struct {
	RequestID uuid.UUID
	UserID    uuid.UUID
}

// DueDeletions returns open deletion requests due by now for accounts still pending deletion.
func (r *Repository) DueDeletions(ctx context.Context, now time.Time, limit int) ([]DueDeletion, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `
		SELECT d.id, d.user_id FROM identity.data_subject_requests d JOIN identity.users u ON u.id = d.user_id
		 WHERE d.request_type = 'DELETE' AND d.status IN ('RECEIVED', 'VERIFIED') AND d.due_at <= $1 AND u.status = 'PENDING_DELETION'
		 ORDER BY d.due_at LIMIT $2`, now, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (DueDeletion, error) {
		var d DueDeletion
		return d, row.Scan(&d.RequestID, &d.UserID)
	})
}

// AnonymiseUser removes the account's sign-in identifiers and marks it ANONYMISED; the id stays
// valid everywhere. ErrStale when the account is no longer PENDING_DELETION.
func (r *Repository) AnonymiseUser(ctx context.Context, userID uuid.UUID) error {
	q := db.Q(ctx, r.pool)
	tag, err := q.Exec(ctx, `
		UPDATE identity.users
		   SET status = 'ANONYMISED', anonymised_at = now(),
		       phone_enc = NULL, phone_bidx = NULL, phone_hint = NULL, phone_verified_at = NULL,
		       email_enc = NULL, email_bidx = NULL, email_hint = NULL, email_verified_at = NULL,
		       last_login_at = NULL, suspended_reason = NULL
		 WHERE id = $1 AND status = 'PENDING_DELETION'`, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrStale
	}
	_, err = q.Exec(ctx, `UPDATE identity.devices SET model = NULL, os_version = NULL WHERE user_id = $1`, userID)
	return err
}

// CompleteDeletion closes a deletion request.
func (r *Repository) CompleteDeletion(ctx context.Context, requestID uuid.UUID) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE identity.data_subject_requests SET status = 'COMPLETED', completed_at = now(), notes = 'Anonymised.' WHERE id = $1`, requestID)
	return err
}
