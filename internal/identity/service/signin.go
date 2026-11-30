package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/identity/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/pii"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// Sign-in limits (AUTH spec). Counted by phone blind index and IP, never by raw number.
const (
	codesPerPhone      = 5
	codesPerIP         = 20
	codeRequestWindow  = time.Hour
	wrongCodesAllowed  = 5
	wrongCodeWindow    = 15 * time.Minute
	codeLifetime       = 5 * time.Minute
	resendAfter        = 30 * time.Second
	deliveryBypass     = "BYPASS"
	refreshTokenPrefix = "rt_"
)

// CodeRequest is the result of asking for a sign-in code.
type CodeRequest struct {
	Delivery    string
	ExpiresIn   time.Duration
	ResendAfter time.Duration
}

// RequestCode starts sign-in for a phone (AUTH-01, AUTH-07). In bypass mode no SMS is sent.
func (s *Service) RequestCode(ctx context.Context, phone, ip string) (CodeRequest, error) {
	if err := s.limit(ctx, "otp:req:phone:"+s.phoneKey(phone), codesPerPhone, codeRequestWindow); err != nil {
		return CodeRequest{}, err
	}
	if ip != "" {
		if err := s.limit(ctx, "otp:req:ip:"+ip, codesPerIP, codeRequestWindow); err != nil {
			return CodeRequest{}, err
		}
	}
	return CodeRequest{Delivery: deliveryBypass, ExpiresIn: codeLifetime, ResendAfter: resendAfter}, nil
}

func (s *Service) limit(ctx context.Context, key string, max int, window time.Duration) error {
	n, retry, err := s.limits.Hit(ctx, key, window)
	if err != nil {
		return problem.ServiceUnavailable("Please try again in a moment.").WithCause(err)
	}
	if n > max {
		return problem.RateLimited(retry)
	}
	return nil
}

func (s *Service) phoneKey(phone string) string {
	return hex.EncodeToString(s.pii.BlindIndex(pii.DomainPhone, phone)[:16])
}

// Device is the app installation signing in.
type Device struct {
	InstallID  uuid.UUID
	Client     string // MOBILE_APP or USER_WEB
	Platform   string // ANDROID, IOS or WEB
	AppVersion string
	OSVersion  *string
	Model      *string
}

// Acceptance is a legal document version the user accepted on the sign-in screen.
type Acceptance struct {
	DocType string // TERMS or PRIVACY
	Version string
}

// SignIn is a verify-code request.
type SignIn struct {
	Phone     string
	Code      string
	Role      string // CUSTOMER or DRIVER, for new users
	Device    *Device
	Accepted  []Acceptance
	IP        string
	UserAgent string
	Audience  reqctx.Audience
}

// Session is a successful sign-in or refresh.
type Session struct {
	UserID       uuid.UUID
	Roles        []string
	AccessToken  string
	AccessTTL    time.Duration
	RefreshToken string
	RefreshTTL   time.Duration
	IsNewUser    bool
}

// SignIn checks the code and signs the user in, creating the account on first sign-in
// (AUTH-03 to AUTH-06, AUTH-11). Staff sign-in (audience admin) never creates accounts and
// requires a staff role (ADM-01).
func (s *Service) SignIn(ctx context.Context, in SignIn) (Session, error) {
	key := "otp:fail:" + s.phoneKey(in.Phone)
	if n, retry, err := s.limits.Count(ctx, key); err != nil {
		return Session{}, problem.ServiceUnavailable("Please try again in a moment.").WithCause(err)
	} else if n >= wrongCodesAllowed {
		p := problem.RateLimited(retry)
		p.Code, p.Title = problem.CodeOTPAttemptsExceeded, "Too many wrong codes. Please wait and try again."
		return Session{}, p
	}
	if !s.codeMatches(in.Code) {
		if _, _, err := s.limits.Hit(ctx, key, wrongCodeWindow); err != nil {
			s.log.ErrorContext(ctx, "identity: count wrong code", "error", err)
		}
		return Session{}, problem.Unprocessable(problem.CodeOTPInvalid, "That code is not right. Please check and try again.")
	}

	var out Session
	err := s.signInTx(ctx, in, &out)
	if errors.Is(err, errRetry) { // another request created the same new user a moment ago
		err = s.signInTx(ctx, in, &out)
	}
	if err != nil {
		return Session{}, err
	}
	return out, nil
}

func (s *Service) codeMatches(code string) bool {
	// Only bypass mode exists until the SMS provider is ready; config refuses anything else.
	return subtle.ConstantTimeCompare([]byte(code), []byte(s.cfg.BypassCode)) == 1
}

var errRetry = errors.New("identity: retry sign-in")

func (s *Service) signInTx(ctx context.Context, in SignIn, out *Session) error {
	staff := in.Audience == reqctx.AudienceAdmin
	bidx := s.pii.BlindIndex(pii.DomainPhone, in.Phone)
	ip := parseIP(in.IP)

	return s.tx.InTx(ctx, func(ctx context.Context) error {
		var legal []repository.LegalVersion
		if !staff {
			var err error
			if legal, err = s.repo.CurrentLegalVersions(ctx); err != nil {
				return err
			}
		}

		user, err := s.repo.UserByPhoneIndex(ctx, bidx)
		isNew := errors.Is(err, repository.ErrNotFound)
		switch {
		case isNew && staff:
			return problem.Forbidden()
		case isNew:
			if err := requireCurrentLegal(legal, in.Accepted); err != nil {
				return err
			}
			if user, err = s.createUser(ctx, in.Phone, bidx, in.Role); err != nil {
				return err
			}
		case err != nil:
			return err
		}
		if user.Status == "SUSPENDED" {
			return problem.AccountSuspended()
		}
		if err := s.repo.RecordSignIn(ctx, user.ID); err != nil {
			return err
		}
		if user.Status == "PENDING_DELETION" { // signing in again cancels the deletion (PROF-09)
			if err := s.repo.CancelDeletionRequests(ctx, user.ID); err != nil {
				return err
			}
		}

		roles, err := s.repo.ActiveRoles(ctx, user.ID)
		if err != nil {
			return err
		}
		if staff && !hasStaffRole(roles) {
			return problem.Forbidden()
		}

		app, ttl, refreshTTL := appMobile, s.cfg.AppSessionTTL, s.cfg.AppRefreshTTL
		var deviceID *uuid.UUID
		if staff {
			app, ttl, refreshTTL = appAdmin, s.cfg.StaffSessionTTL, s.cfg.StaffRefreshTTL
		} else if in.Device != nil {
			if in.Device.Client == "USER_WEB" {
				app = appWeb
			}
			fp := sha256.Sum256(in.Device.InstallID[:])
			v := in.Device.AppVersion
			id, err := s.repo.UpsertDevice(ctx, repository.Device{
				UserID: user.ID, App: app, Platform: in.Device.Platform, Fingerprint: fp[:],
				Model: in.Device.Model, OSVersion: in.Device.OSVersion, AppVersion: &v,
			})
			if err != nil {
				return err
			}
			deviceID = &id
		}

		now := s.now()
		sessionID := uuid.New()
		ua := truncate(in.UserAgent, 512)
		if err := s.repo.CreateSession(ctx, repository.Session{
			ID: sessionID, UserID: user.ID, DeviceID: deviceID, App: app, IP: ip, UserAgent: ua, ExpiresAt: now.Add(ttl),
		}); err != nil {
			return err
		}
		refresh, _, err := s.newRefreshToken(ctx, sessionID, minTime(now.Add(refreshTTL), now.Add(ttl)))
		if err != nil {
			return err
		}
		if !staff {
			if err := s.recordConsent(ctx, user.ID, legal, in.Accepted, app, ip); err != nil {
				return err
			}
		}

		aud := reqctx.AudienceApp
		if staff {
			aud = reqctx.AudienceAdmin
		}
		access, accessTTL, err := s.tokens.Issue(reqctx.Principal{UserID: user.ID, SessionID: sessionID, Audience: aud, Roles: roles})
		if err != nil {
			return err
		}
		*out = Session{
			UserID: user.ID, Roles: roles, AccessToken: access, AccessTTL: accessTTL,
			RefreshToken: refresh, RefreshTTL: minTime(now.Add(refreshTTL), now.Add(ttl)).Sub(now), IsNewUser: isNew,
		}
		return nil
	})
}

func (s *Service) createUser(ctx context.Context, phone string, bidx []byte, role string) (repository.User, error) {
	enc, err := s.pii.Seal(phone, columnPhone)
	if err != nil {
		return repository.User{}, err
	}
	u := repository.NewUser{ID: uuid.New(), PhoneEnc: enc, PhoneBidx: bidx, PhoneHint: pii.PhoneHint(phone), Language: "en"}
	if err := s.repo.CreateUser(ctx, u); err != nil {
		if _, dup := db.ConstraintError(err, db.CodeUniqueViolation); dup {
			return repository.User{}, errRetry
		}
		return repository.User{}, err
	}
	roles := []string{reqctx.RoleCustomer}
	if role == reqctx.RoleDriver {
		roles = append(roles, reqctx.RoleDriver)
	}
	for _, r := range roles {
		if err := s.repo.GrantRole(ctx, u.ID, r); err != nil {
			return repository.User{}, err
		}
	}
	return repository.User{ID: u.ID, Status: "ACTIVE", PhoneHint: u.PhoneHint, Language: u.Language}, nil
}

// requireCurrentLegal makes new users accept the Terms and Privacy versions in force.
func requireCurrentLegal(current []repository.LegalVersion, accepted []Acceptance) error {
	for _, v := range current {
		if v.DocType != "TERMS" && v.DocType != "PRIVACY" {
			continue
		}
		if !slices.Contains(accepted, Acceptance{DocType: v.DocType, Version: v.Version}) {
			return problem.Validation(problem.FieldError{
				Field: "accepted_legal", Code: "required",
				Message: "Please accept the current Terms of Service and Privacy Policy.",
			})
		}
	}
	return nil
}

// recordConsent stores acceptance of current versions the user hasn't accepted before.
func (s *Service) recordConsent(ctx context.Context, userID uuid.UUID, current []repository.LegalVersion, accepted []Acceptance, app string, ip *netip.Addr) error {
	for _, v := range current {
		if !slices.Contains(accepted, Acceptance{DocType: v.DocType, Version: v.Version}) {
			continue
		}
		done, err := s.repo.HasConsented(ctx, userID, v.ID)
		if err != nil {
			return err
		}
		if !done {
			if err := s.repo.RecordConsent(ctx, userID, v.DocType, v.ID, app, ip); err != nil {
				return err
			}
		}
	}
	return nil
}

// newRefreshToken creates an opaque token and returns it with its id; only its SHA-256 is stored.
func (s *Service) newRefreshToken(ctx context.Context, sessionID uuid.UUID, expiresAt time.Time) (string, uuid.UUID, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", uuid.Nil, err
	}
	token := refreshTokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
	id := uuid.New()
	if err := s.repo.CreateRefreshToken(ctx, id, sessionID, hashToken(token), expiresAt); err != nil {
		return "", uuid.Nil, err
	}
	return token, id, nil
}

func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

func hasStaffRole(roles []string) bool {
	for _, r := range roles {
		switch r {
		case reqctx.RoleSupport, reqctx.RoleFinance, reqctx.RoleAdmin, reqctx.RoleSuperAdmin:
			return true
		}
	}
	return false
}

func parseIP(s string) *netip.Addr {
	a, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil {
		return nil
	}
	return &a
}

func truncate(s string, n int) *string {
	if s == "" {
		return nil
	}
	if len(s) > n {
		s = s[:n]
	}
	return &s
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
