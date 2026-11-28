// Package authn issues and verifies access tokens and guards routes.
//
// Access tokens are short-lived JWTs signed with Ed25519. The audience separates user tokens
// (`app`: mobile and user web) from staff tokens (`admin`): neither is accepted where the other
// belongs. Refresh tokens are opaque and live in the database (identity module), so sessions can
// be revoked.
package authn

import (
	"crypto/ed25519"
	"errors"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// Tokens issues and verifies access tokens.
type Tokens struct {
	issuer string
	key    ed25519.PrivateKey
	pub    ed25519.PublicKey
	ttl    map[reqctx.Audience]time.Duration
	now    func() time.Time
}

// NewTokens creates the token service.
func NewTokens(issuer string, key ed25519.PrivateKey, appTTL, adminTTL time.Duration) *Tokens {
	return &Tokens{
		issuer: issuer,
		key:    key,
		pub:    key.Public().(ed25519.PublicKey),
		ttl:    map[reqctx.Audience]time.Duration{reqctx.AudienceApp: appTTL, reqctx.AudienceAdmin: adminTTL},
		now:    time.Now,
	}
}

type claims struct {
	jwt.RegisteredClaims
	SessionID string   `json:"sid"`
	Roles     []string `json:"roles"`
}

// Issue signs an access token for the principal and returns it with its lifetime.
func (t *Tokens) Issue(p reqctx.Principal) (string, time.Duration, error) {
	ttl, ok := t.ttl[p.Audience]
	if !ok {
		return "", 0, errors.New("authn: unknown audience")
	}
	now := t.now()
	c := claims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    t.issuer,
			Subject:   p.UserID.String(),
			Audience:  jwt.ClaimStrings{string(p.Audience)},
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
			ID:        uuid.NewString(),
		},
		SessionID: p.SessionID.String(),
		Roles:     p.Roles,
	}
	s, err := jwt.NewWithClaims(jwt.SigningMethodEdDSA, c).SignedString(t.key)
	return s, ttl, err
}

// Verify checks the signature, issuer, audience and expiry of raw and returns its principal.
func (t *Tokens) Verify(raw string, aud reqctx.Audience) (reqctx.Principal, error) {
	var c claims
	_, err := jwt.ParseWithClaims(raw, &c,
		func(*jwt.Token) (any, error) { return t.pub, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodEdDSA.Alg()}),
		jwt.WithIssuer(t.issuer),
		jwt.WithAudience(string(aud)),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithLeeway(30*time.Second),
		jwt.WithTimeFunc(t.now),
	)
	if err != nil {
		return reqctx.Principal{}, err
	}
	uid, err1 := uuid.Parse(c.Subject)
	sid, err2 := uuid.Parse(c.SessionID)
	if err1 != nil || err2 != nil {
		return reqctx.Principal{}, errors.New("authn: malformed subject or session")
	}
	return reqctx.Principal{UserID: uid, SessionID: sid, Audience: aud, Roles: c.Roles}, nil
}

// Require authenticates every request with a bearer token for the audience and stores the
// principal in the request context. Missing or invalid tokens get 401 `unauthenticated`.
func (t *Tokens) Require(aud reqctx.Audience) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			h := c.Request().Header.Get(echo.HeaderAuthorization)
			raw, ok := strings.CutPrefix(h, "Bearer ")
			if !ok || raw == "" {
				return problem.Unauthenticated()
			}
			p, err := t.Verify(strings.TrimSpace(raw), aud)
			if err != nil {
				return problem.Unauthenticated().WithCause(err)
			}
			c.SetRequest(c.Request().WithContext(reqctx.WithPrincipal(c.Request().Context(), p)))
			return next(c)
		}
	}
}

// RequireRole allows only principals that hold role (403 `forbidden` otherwise). Use it after Require.
func RequireRole(role string) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			p, ok := reqctx.PrincipalFrom(c.Request().Context())
			if !ok {
				return problem.Unauthenticated()
			}
			if !p.Has(role) {
				return problem.Forbidden()
			}
			return next(c)
		}
	}
}

// ActAs records the actor kind for audit columns on every request of a route group, e.g. DRIVER
// on /v1/driver.
func ActAs(kind string) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.SetRequest(c.Request().WithContext(reqctx.WithActorKind(c.Request().Context(), kind)))
			return next(c)
		}
	}
}
