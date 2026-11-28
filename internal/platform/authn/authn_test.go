package authn

import (
	"crypto/ed25519"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

func newTokens(t *testing.T) *Tokens {
	t.Helper()
	seed := make([]byte, ed25519.SeedSize)
	seed[0] = 7
	return NewTokens("icarri-test", ed25519.NewKeyFromSeed(seed), 15*time.Minute, 10*time.Minute)
}

func principal(aud reqctx.Audience, roles ...string) reqctx.Principal {
	return reqctx.Principal{UserID: uuid.New(), SessionID: uuid.New(), Audience: aud, Roles: roles}
}

func TestIssueVerifyRoundTrip(t *testing.T) {
	tk := newTokens(t)
	p := principal(reqctx.AudienceApp, reqctx.RoleCustomer, reqctx.RoleDriver)
	raw, ttl, err := tk.Issue(p)
	if err != nil || ttl != 15*time.Minute {
		t.Fatalf("Issue: %v %v", ttl, err)
	}
	got, err := tk.Verify(raw, reqctx.AudienceApp)
	if err != nil {
		t.Fatal(err)
	}
	if got.UserID != p.UserID || got.SessionID != p.SessionID || !got.Has(reqctx.RoleDriver) {
		t.Fatalf("principal mismatch: %+v", got)
	}
}

// ADM-02: a user token never works on admin routes, and a staff token never works on user routes.
func TestADM02_AudiencesAreSeparate(t *testing.T) {
	tk := newTokens(t)
	user, _, _ := tk.Issue(principal(reqctx.AudienceApp, reqctx.RoleCustomer))
	staff, _, _ := tk.Issue(principal(reqctx.AudienceAdmin, reqctx.RoleAdmin))
	if _, err := tk.Verify(user, reqctx.AudienceAdmin); err == nil {
		t.Fatal("user token accepted as staff")
	}
	if _, err := tk.Verify(staff, reqctx.AudienceApp); err == nil {
		t.Fatal("staff token accepted as user")
	}
}

func TestExpiredTokenIsRejected(t *testing.T) {
	tk := newTokens(t)
	raw, _, _ := tk.Issue(principal(reqctx.AudienceApp))
	tk.now = func() time.Time { return time.Now().Add(16 * time.Minute) }
	if _, err := tk.Verify(raw, reqctx.AudienceApp); err == nil {
		t.Fatal("expired token accepted")
	}
}

func TestForgedTokensAreRejected(t *testing.T) {
	tk := newTokens(t)
	raw, _, _ := tk.Issue(principal(reqctx.AudienceApp))

	otherSeed := make([]byte, ed25519.SeedSize)
	other := NewTokens("icarri-test", ed25519.NewKeyFromSeed(otherSeed), time.Minute, time.Minute)
	forged, _, _ := other.Issue(principal(reqctx.AudienceApp))

	parts := strings.Split(raw, ".")
	none, _ := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{"sub": uuid.NewString(), "aud": "app", "iss": "icarri-test", "exp": time.Now().Add(time.Hour).Unix()}).SignedString(jwt.UnsafeAllowNoneSignatureType)

	for name, bad := range map[string]string{
		"wrong key":        forged,
		"tampered payload": parts[0] + "." + parts[1] + "x." + parts[2],
		"alg none":         none,
		"garbage":          "not-a-token",
	} {
		if _, err := tk.Verify(bad, reqctx.AudienceApp); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func serve(t *testing.T, h echo.HandlerFunc, mw ...echo.MiddlewareFunc) func(token string) int {
	t.Helper()
	e := echo.New()
	e.HTTPErrorHandler = func(err error, c echo.Context) {
		if p, ok := problem.As(err); ok {
			_ = c.NoContent(p.Status)
			return
		}
		_ = c.NoContent(http.StatusInternalServerError)
	}
	e.GET("/x", h, mw...)
	return func(token string) int {
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec.Code
	}
}

func TestRequireAndRoleGuards(t *testing.T) {
	tk := newTokens(t)
	ok := func(c echo.Context) error {
		if _, found := reqctx.PrincipalFrom(c.Request().Context()); !found {
			t.Error("principal missing from context")
		}
		return c.NoContent(http.StatusNoContent)
	}
	call := serve(t, ok, tk.Require(reqctx.AudienceApp), RequireRole(reqctx.RoleDriver))
	customer, _, _ := tk.Issue(principal(reqctx.AudienceApp, reqctx.RoleCustomer))
	driver, _, _ := tk.Issue(principal(reqctx.AudienceApp, reqctx.RoleCustomer, reqctx.RoleDriver))

	if got := call(""); got != http.StatusUnauthorized {
		t.Errorf("no token: %d", got)
	}
	if got := call("garbage"); got != http.StatusUnauthorized {
		t.Errorf("bad token: %d", got)
	}
	if got := call(customer); got != http.StatusForbidden {
		t.Errorf("customer on driver route: %d", got)
	}
	if got := call(driver); got != http.StatusNoContent {
		t.Errorf("driver: %d", got)
	}
}
