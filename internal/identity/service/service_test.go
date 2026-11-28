package service

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/identity/internal/repository"
	"github.com/icarri/icarri-backend/internal/identity/service/servicetest"
	"github.com/icarri/icarri-backend/internal/platform/authn"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/logx"
	"github.com/icarri/icarri-backend/internal/platform/pii"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/ratelimit"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// fixture

type fixture struct {
	svc    *Service
	repo   *servicetest.Repository
	tokens *authn.Tokens
	cipher *pii.Cipher
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	cipher, err := pii.New(map[string][]byte{"k1": bytes.Repeat([]byte{1}, 32)}, "k1", bytes.Repeat([]byte{2}, 32))
	if err != nil {
		t.Fatal(err)
	}
	tokens := authn.NewTokens("icarri-test", ed25519.NewKeyFromSeed(make([]byte, 32)), 15*time.Minute, 10*time.Minute)
	repo := servicetest.NewRepository()
	cfg := Config{OTPMode: "bypass", BypassCode: "1234", AppSessionTTL: 60 * 24 * time.Hour, AppRefreshTTL: 30 * 24 * time.Hour,
		StaffSessionTTL: 12 * time.Hour, StaffRefreshTTL: 12 * time.Hour}
	svc := New(cfg, db.NoTx{}, repo, cipher, tokens, ratelimit.NewMemory(), logx.New(slog.LevelError, "json", &bytes.Buffer{}))
	return &fixture{svc: svc, repo: repo, tokens: tokens, cipher: cipher}
}

const ishan = "+94771234567"

func accepted() []Acceptance {
	return []Acceptance{{DocType: "TERMS", Version: "2026-11"}, {DocType: "PRIVACY", Version: "2026-11"}}
}

func (f *fixture) signIn(t *testing.T, phone, role string) Session {
	t.Helper()
	s, err := f.svc.SignIn(context.Background(), SignIn{
		Phone: phone, Code: "1234", Role: role, Accepted: accepted(), Audience: reqctx.AudienceApp,
		Device: &Device{InstallID: uuid.New(), Client: "MOBILE_APP", Platform: "ANDROID", AppVersion: "1.0.0"},
	})
	if err != nil {
		t.Fatalf("sign in %s: %v", phone, err)
	}
	return s
}

func wantProblem(t *testing.T, err error, status int, code string) {
	t.Helper()
	p, ok := problem.As(err)
	if !ok || p.Status != status || p.Code != code {
		t.Fatalf("want %d %s, got %v", status, code, err)
	}
}

// tests

func TestAUTH01_RequestCodeInBypassMode(t *testing.T) {
	f := newFixture(t)
	r, err := f.svc.RequestCode(context.Background(), ishan, "10.0.0.1")
	if err != nil || r.Delivery != "BYPASS" || r.ExpiresIn != 5*time.Minute || r.ResendAfter != 30*time.Second {
		t.Fatalf("got %+v, %v", r, err)
	}
}

func TestAUTH07_TooManyCodeRequestsPerPhone(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 5; i++ {
		if _, err := f.svc.RequestCode(context.Background(), ishan, "10.0.0."+string(rune('1'+i))); err != nil {
			t.Fatalf("request %d: %v", i+1, err)
		}
	}
	_, err := f.svc.RequestCode(context.Background(), ishan, "10.0.0.9")
	wantProblem(t, err, 429, problem.CodeRateLimited)
}

func TestAUTH03_NewCustomerSignsIn(t *testing.T) {
	f := newFixture(t)
	s := f.signIn(t, ishan, "CUSTOMER")
	if !s.IsNewUser || !slices.Equal(s.Roles, []string{"CUSTOMER"}) || s.RefreshToken == "" || s.AccessTTL != 15*time.Minute {
		t.Fatalf("got %+v", s)
	}
	p, err := f.tokens.Verify(s.AccessToken, reqctx.AudienceApp)
	if err != nil || p.UserID != s.UserID || !p.Has("CUSTOMER") {
		t.Fatalf("access token: %+v %v", p, err)
	}
	if len(f.repo.Consents[s.UserID]) != 2 {
		t.Fatalf("consent to Terms and Privacy not recorded: %v", f.repo.Consents[s.UserID])
	}
}

func TestPhoneIsStoredEncryptedWithAHint(t *testing.T) {
	f := newFixture(t)
	s := f.signIn(t, ishan, "CUSTOMER")
	u := f.repo.Users[s.UserID]
	if bytes.Contains(u.PhoneEnc, []byte("1234567")) || u.PhoneHint != "+94 77 ••• 4567" {
		t.Fatalf("phone not protected: hint %q", u.PhoneHint)
	}
	if got, err := f.cipher.Open(u.PhoneEnc, "identity.users.phone"); err != nil || got != ishan {
		t.Fatalf("phone not recoverable: %q %v", got, err)
	}
}

func TestAUTH04_NewDriverGetsBothRoles(t *testing.T) {
	f := newFixture(t)
	s := f.signIn(t, "+94771230002", "DRIVER")
	if !slices.Equal(s.Roles, []string{"CUSTOMER", "DRIVER"}) {
		t.Fatalf("roles %v", s.Roles)
	}
}

func TestAUTH05_ExistingUserKeepsRoles(t *testing.T) {
	f := newFixture(t)
	first := f.signIn(t, ishan, "CUSTOMER")
	again := f.signIn(t, ishan, "DRIVER")
	if again.IsNewUser || again.UserID != first.UserID || !slices.Equal(again.Roles, []string{"CUSTOMER"}) {
		t.Fatalf("got %+v", again)
	}
}

func TestNewUserMustAcceptCurrentLegalVersions(t *testing.T) {
	f := newFixture(t)
	_, err := f.svc.SignIn(context.Background(), SignIn{Phone: ishan, Code: "1234", Audience: reqctx.AudienceApp,
		Accepted: []Acceptance{{DocType: "TERMS", Version: "2026-11"}}})
	wantProblem(t, err, 422, problem.CodeValidationFailed)
	if len(f.repo.Users) != 0 {
		t.Fatal("no account may be created without consent")
	}
}

func TestAUTH06_WrongCodesLockVerification(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 5; i++ {
		_, err := f.svc.SignIn(context.Background(), SignIn{Phone: ishan, Code: "9999", Audience: reqctx.AudienceApp})
		wantProblem(t, err, 422, problem.CodeOTPInvalid)
	}
	_, err := f.svc.SignIn(context.Background(), SignIn{Phone: ishan, Code: "1234", Accepted: accepted(), Audience: reqctx.AudienceApp})
	wantProblem(t, err, 429, problem.CodeOTPAttemptsExceeded)
}

func TestAUTH08_AUTH09_RefreshRotatesAndReuseRevokesTheSession(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	s := f.signIn(t, ishan, "CUSTOMER")

	next, err := f.svc.Refresh(ctx, s.RefreshToken, reqctx.AudienceApp)
	if err != nil || next.RefreshToken == s.RefreshToken || next.AccessToken == "" {
		t.Fatalf("refresh: %+v %v", next, err)
	}
	// The old token is presented again: someone copied it. The whole session ends.
	_, err = f.svc.Refresh(ctx, s.RefreshToken, reqctx.AudienceApp)
	wantProblem(t, err, 401, problem.CodeSessionRevoked)
	_, err = f.svc.Refresh(ctx, next.RefreshToken, reqctx.AudienceApp)
	wantProblem(t, err, 401, problem.CodeSessionRevoked)
}

func TestAUTH10_LogoutEndsOnlyThisSession(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	phone := f.signIn(t, ishan, "CUSTOMER")
	laptop := f.signIn(t, ishan, "CUSTOMER")
	p, _ := f.tokens.Verify(phone.AccessToken, reqctx.AudienceApp)
	if err := f.svc.Logout(ctx, p.SessionID); err != nil {
		t.Fatal(err)
	}
	_, err := f.svc.Refresh(ctx, phone.RefreshToken, reqctx.AudienceApp)
	wantProblem(t, err, 401, problem.CodeSessionRevoked)
	if _, err := f.svc.Refresh(ctx, laptop.RefreshToken, reqctx.AudienceApp); err != nil {
		t.Fatalf("other device signed out: %v", err)
	}
}

func TestAUTH11_SuspendedUsersAreRefused(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	s := f.signIn(t, ishan, "CUSTOMER")
	f.repo.Users[s.UserID].Status = "SUSPENDED"

	_, err := f.svc.Refresh(ctx, s.RefreshToken, reqctx.AudienceApp)
	wantProblem(t, err, 403, problem.CodeAccountSuspended)
	if f.repo.Sessions[mustSession(t, f, s)].Revoked != "USER_SUSPENDED" {
		t.Fatal("session must be revoked")
	}
	_, err = f.svc.SignIn(ctx, SignIn{Phone: ishan, Code: "1234", Accepted: accepted(), Audience: reqctx.AudienceApp})
	wantProblem(t, err, 403, problem.CodeAccountSuspended)
}

func mustSession(t *testing.T, f *fixture, s Session) uuid.UUID {
	t.Helper()
	p, err := f.tokens.Verify(s.AccessToken, reqctx.AudienceApp)
	if err != nil {
		t.Fatal(err)
	}
	return p.SessionID
}

func TestUnknownRefreshTokenIsUnauthenticated(t *testing.T) {
	f := newFixture(t)
	_, err := f.svc.Refresh(context.Background(), "rt_made-up", reqctx.AudienceApp)
	wantProblem(t, err, 401, problem.CodeUnauthenticated)
}

// ADM-01: only staff can sign in to the admin portal, and staff sign-in never creates accounts.
func TestADM01_StaffSignIn(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	staffIn := func(phone string) (Session, error) {
		return f.svc.SignIn(ctx, SignIn{Phone: phone, Code: "1234", Audience: reqctx.AudienceAdmin})
	}

	_, err := staffIn("+94771230099")
	wantProblem(t, err, 403, problem.CodeForbidden)
	if len(f.repo.Users) != 0 {
		t.Fatal("staff sign-in created an account")
	}

	customer := f.signIn(t, ishan, "CUSTOMER")
	_, err = staffIn(ishan)
	wantProblem(t, err, 403, problem.CodeForbidden)

	_ = f.repo.GrantRole(ctx, customer.UserID, "ADMIN")
	staff, err := staffIn(ishan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.tokens.Verify(staff.AccessToken, reqctx.AudienceAdmin); err != nil {
		t.Fatalf("staff token: %v", err)
	}
	// A staff refresh token can't be used to get user tokens, and the other way round.
	_, err = f.svc.Refresh(ctx, staff.RefreshToken, reqctx.AudienceApp)
	wantProblem(t, err, 401, problem.CodeUnauthenticated)
	_, err = f.svc.Refresh(ctx, customer.RefreshToken, reqctx.AudienceAdmin)
	wantProblem(t, err, 401, problem.CodeUnauthenticated)
}

func TestConcurrentFirstSignInRetries(t *testing.T) {
	f := newFixture(t)
	// Simulate another request creating the same user between lookup and insert.
	racer := &racingRepo{Repository: f.repo}
	f.svc.repo = racer
	s, err := f.svc.SignIn(context.Background(), SignIn{Phone: ishan, Code: "1234", Accepted: accepted(), Audience: reqctx.AudienceApp})
	if err != nil || s.IsNewUser {
		t.Fatalf("want the existing user after retry, got %+v %v", s, err)
	}
}

type racingRepo struct {
	*servicetest.Repository
	raced bool
}

func (r *racingRepo) CreateUser(ctx context.Context, u repository.NewUser) error {
	if !r.raced {
		r.raced = true
		_ = r.Repository.CreateUser(ctx, repository.NewUser{ID: uuid.New(), PhoneBidx: u.PhoneBidx, PhoneHint: u.PhoneHint, Language: "en"})
	}
	return r.Repository.CreateUser(ctx, u)
}

func TestContactUpdateStoresOnlyHints(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	s := f.signIn(t, ishan, "CUSTOMER")
	email, lang := "Ishan.F@Mail.com", "si"
	if err := f.svc.UpdateContact(ctx, s.UserID, Contact{SetEmail: true, Email: &email, Language: &lang}); err != nil {
		t.Fatal(err)
	}
	a, err := f.svc.Account(ctx, s.UserID)
	if err != nil || a.EmailHint == nil || *a.EmailHint != "ish•••@mail.com" || a.Language != "si" {
		t.Fatalf("account %+v %v", a, err)
	}
	if _, err := f.svc.Account(ctx, uuid.New()); !errors.Is(err, ErrNoAccount) {
		t.Fatalf("unknown account: %v", err)
	}
}
