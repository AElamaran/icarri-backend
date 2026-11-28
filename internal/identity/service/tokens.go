package service

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/identity/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// Session revoke reasons (identity.sessions.revoke_reason).
const (
	revokeLogout     = "LOGOUT"
	revokeTokenReuse = "TOKEN_REUSE"
	revokeSuspended  = "USER_SUSPENDED"
)

// Refresh exchanges a refresh token for new tokens (AUTH-08). Refresh tokens are single use: a
// token presented a second time means it was stolen or replayed, so the whole session is revoked
// (AUTH-09). Suspended users are signed out (AUTH-11).
func (s *Service) Refresh(ctx context.Context, token string, aud reqctx.Audience) (Session, error) {
	var (
		out     Session
		refusal error // decided inside the transaction, returned after the revocation commits
	)
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		t, err := s.repo.RefreshTokenByHash(ctx, hashToken(token))
		if errors.Is(err, repository.ErrNotFound) {
			refusal = problem.Unauthenticated()
			return nil
		}
		if err != nil {
			return err
		}
		if (aud == reqctx.AudienceAdmin) != (t.SessionApp == appAdmin) {
			refusal = problem.Unauthenticated()
			return nil
		}
		now := s.now()
		switch {
		case t.Revoked || t.SessionRevoked:
			refusal = problem.SessionRevoked()
			return nil
		case t.Rotated:
			refusal = problem.SessionRevoked()
			return s.repo.RevokeSession(ctx, t.SessionID, revokeTokenReuse)
		case now.After(t.ExpiresAt) || now.After(t.SessionExpiresAt):
			refusal = problem.Unauthenticated()
			return nil
		case t.UserStatus == "SUSPENDED":
			refusal = problem.AccountSuspended()
			return s.repo.RevokeSession(ctx, t.SessionID, revokeSuspended)
		}

		roles, err := s.repo.ActiveRoles(ctx, t.UserID)
		if err != nil {
			return err
		}
		if aud == reqctx.AudienceAdmin && !hasStaffRole(roles) {
			refusal = problem.Forbidden()
			return s.repo.RevokeSession(ctx, t.SessionID, revokeLogout)
		}

		ttl := s.cfg.AppRefreshTTL
		if aud == reqctx.AudienceAdmin {
			ttl = s.cfg.StaffRefreshTTL
		}
		expires := minTime(now.Add(ttl), t.SessionExpiresAt)
		raw, err := s.rotate(ctx, t.ID, t.SessionID, expires)
		if err != nil {
			return err
		}
		access, accessTTL, err := s.tokens.Issue(reqctx.Principal{UserID: t.UserID, SessionID: t.SessionID, Audience: aud, Roles: roles})
		if err != nil {
			return err
		}
		out = Session{UserID: t.UserID, Roles: roles, AccessToken: access, AccessTTL: accessTTL,
			RefreshToken: raw, RefreshTTL: expires.Sub(now)}
		return nil
	})
	if err != nil {
		return Session{}, err
	}
	if refusal != nil {
		return Session{}, refusal
	}
	return out, nil
}

// rotate replaces the presented refresh token with a new one in the same session and remembers
// the old one as used, so presenting it again is detected as reuse.
func (s *Service) rotate(ctx context.Context, oldID, sessionID uuid.UUID, expires time.Time) (string, error) {
	raw, newID, err := s.newRefreshToken(ctx, sessionID, expires)
	if err != nil {
		return "", err
	}
	if err := s.repo.MarkRotated(ctx, oldID, newID); err != nil {
		return "", err
	}
	return raw, s.repo.TouchSession(ctx, sessionID)
}

// Logout ends the session of the access token (AUTH-10). Other devices stay signed in.
func (s *Service) Logout(ctx context.Context, sessionID uuid.UUID) error {
	return s.tx.InTx(ctx, func(ctx context.Context) error {
		return s.repo.RevokeSession(ctx, sessionID, revokeLogout)
	})
}
