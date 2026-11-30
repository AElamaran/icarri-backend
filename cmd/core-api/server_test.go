package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/contracts"
	"github.com/icarri/icarri-backend/internal/activity"
	activitytest "github.com/icarri/icarri-backend/internal/activity/service/servicetest"
	"github.com/icarri/icarri-backend/internal/chat"
	chattest "github.com/icarri/icarri-backend/internal/chat/service/servicetest"
	"github.com/icarri/icarri-backend/internal/dispatch"
	dispatchtest "github.com/icarri/icarri-backend/internal/dispatch/service/servicetest"
	"github.com/icarri/icarri-backend/internal/fleet"
	fleettest "github.com/icarri/icarri-backend/internal/fleet/service/servicetest"
	"github.com/icarri/icarri-backend/internal/identity"
	"github.com/icarri/icarri-backend/internal/identity/service/servicetest"
	"github.com/icarri/icarri-backend/internal/payments/paymentstest"
	"github.com/icarri/icarri-backend/internal/platform/audit"
	"github.com/icarri/icarri-backend/internal/platform/authn"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/jobs"
	"github.com/icarri/icarri-backend/internal/platform/logx"
	"github.com/icarri/icarri-backend/internal/platform/outbox"
	"github.com/icarri/icarri-backend/internal/platform/pii"
	"github.com/icarri/icarri-backend/internal/platform/ratelimit"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
	"github.com/icarri/icarri-backend/internal/platform/uploads"
	"github.com/icarri/icarri-backend/internal/platform/uploads/uploadstest"
	"github.com/icarri/icarri-backend/internal/profile"
	profiletest "github.com/icarri/icarri-backend/internal/profile/service/servicetest"
	"github.com/icarri/icarri-backend/internal/reviews"
	reviewstest "github.com/icarri/icarri-backend/internal/reviews/service/servicetest"
	"github.com/icarri/icarri-backend/internal/trips"
	tripstest "github.com/icarri/icarri-backend/internal/trips/service/servicetest"
	"github.com/icarri/icarri-backend/internal/wallet"
)

// app is the Core API with every module on in-memory repositories.
type app struct {
	e        *echo.Echo
	tokens   *authn.Tokens
	contract *httpx.Contract
	idRepo   *servicetest.Repository
	objects  *uploadstest.Objects // the bucket; tests PUT files to signed URLs here
	payments *paymentstest.Server // the Payments service, reached over HTTP

	// In-memory storage, for arranging what staff would do (approvals) or time passing.
	profiles *profiletest.Repository
	fleet    *fleettest.Repository
	trips    *tripstest.Repository
	dispatch *dispatchtest.Repository
	activity *activitytest.Repository
	chat     *chattest.Repository
	events   *outbox.Memory // outbox events from trips and dispatch
	jobs     *jobs.Runner
	audit    *audit.Memory // staff actions
}

func newApp(t *testing.T) *app {
	t.Helper()
	k, err := httpx.LoadContract(contracts.OpenAPI)
	if err != nil {
		t.Fatal(err)
	}
	log := logx.New(slog.LevelError, "json", &bytes.Buffer{})
	tokens := authn.NewTokens("icarri-test", ed25519.NewKeyFromSeed(make([]byte, 32)), 15*time.Minute, 10*time.Minute)
	cipher, err := pii.New(map[string][]byte{"k1": bytes.Repeat([]byte{1}, 32)}, "k1", bytes.Repeat([]byte{2}, 32))
	if err != nil {
		t.Fatal(err)
	}
	idRepo := servicetest.NewRepository()
	rec := &audit.Memory{}
	idMod := identity.NewWithRepository(identity.Deps{
		Config: identity.Config{OTPMode: "bypass", BypassCode: "1234", AppSessionTTL: 60 * 24 * time.Hour,
			AppRefreshTTL: 30 * 24 * time.Hour, StaffSessionTTL: 12 * time.Hour, StaffRefreshTTL: 12 * time.Hour},
		PII: cipher, Tokens: tokens, Limits: ratelimit.NewMemory(), Log: log, Audit: rec,
	}, idRepo)
	objects := uploadstest.NewObjects()
	files := uploads.New(objects, uploads.NewMemoryTickets(), ratelimit.NewMemory())
	fleetRepo := fleettest.NewRepository()
	fleetMod := fleet.NewWithRepository(fleetRepo, files, rec)

	// The real Payments service on an in-memory ledger, reached over HTTP with the generated
	// client, so every call crosses the proto contract and the service credential.
	pay := paymentstest.Start(t, cipher)
	profRepo := profiletest.NewRepository()
	profMod := profile.NewWithRepository(profRepo, profile.Deps{
		Accounts: idMod, Vehicles: fleetMod, Cipher: cipher, Uploads: files,
		Staff: idMod, Fleet: fleetMod, Downloads: objects, Audit: rec,
	})
	idMod.UseMe(profMod.Me)
	fleetMod.UseNames(profMod)
	walletMod := wallet.New(wallet.NewPaymentsClient(pay.Client(), pay.URL, paymentstest.Token), profMod)
	idMod.UseAudit(profMod, walletMod)
	tripsRepo := tripstest.NewRepository()
	tripsMod := trips.NewWithRepository(trips.DefaultConfig(), tripsRepo, trips.Deps{
		Vehicles: fleetMod, People: profMod, Phones: idMod, Payments: wallet.NewPaymentsClient(pay.Client(), pay.URL, paymentstest.Token),
		Audit: rec,
	})

	dispatchRepo := dispatchtest.NewRepository()
	dispatchMod := dispatch.NewWithRepository(dispatch.DefaultConfig(), dispatchRepo, dispatch.Deps{Vehicles: fleetMod, Trips: tripsMod, People: profMod})
	profMod.UseShifts(dispatchMod)
	idMod.UseDeletionBlockers(tripsMod, dispatchMod, walletMod)
	reviewsMod := reviews.NewWithRepository(reviewstest.NewRepository(), tripsMod, profMod)
	tripsMod.UseRatings(reviewsMod)
	chatRepo := chattest.NewRepository()
	chatMod := chat.NewWithRepository(chatRepo, tripsMod, log)
	tripsMod.UseChats(chatMod)
	activityRepo := activitytest.NewRepository()
	activityMod := activity.NewWithRepository(activityRepo, activity.Deps{Profiles: profMod, Trips: tripsMod, Dispatch: dispatchMod,
		Payments: wallet.NewPaymentsClient(pay.Client(), pay.URL, paymentstest.Token), Log: log})

	// The jobs run on demand (a.runJob) over one in-memory outbox the modules write to.
	events := &outbox.Memory{}
	tripsRepo.Events, dispatchRepo.Events = events, events
	relay := outbox.NewRelay(db.NoTx{}, events, log, activityMod.Projector())
	runner := jobs.New(log, &jobs.MemoryLocks{})
	idMod.UseAnonymisers(profMod, tripsMod, dispatchMod, chatMod, reviewsMod, activityMod)
	runner.Add(coreJobs(relay, idMod, dispatchMod, chatMod, func(context.Context) error { return nil })...)

	e := newServer(deps{log: log, tokens: tokens, contract: k, profileGuard: profMod.RequireComplete(),
		approvedDriver: profMod.RequireApprovedDriver(), can: idMod.RequirePermission, active: idMod.RequireActive()},
		idMod, profMod, fleetMod, walletMod, tripsMod, dispatchMod, reviewsMod, activityMod, chatMod)
	return &app{e: e, tokens: tokens, contract: k, idRepo: idRepo, objects: objects, payments: pay,
		profiles: profRepo, fleet: fleetRepo, trips: tripsRepo, dispatch: dispatchRepo, activity: activityRepo, chat: chatRepo, audit: rec, events: events, jobs: runner}
}

// call sends a request and checks the response against the contract.
func (a *app) call(t *testing.T, method, path, token string, body any) (int, map[string]any) {
	t.Helper()
	return a.callWith(t, method, path, token, body, nil)
}

// callWith is call with extra request headers, such as Idempotency-Key.
func (a *app) callWith(t *testing.T, method, path, token string, body any, headers map[string]string) (int, map[string]any) {
	t.Helper()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	a.e.ServeHTTP(rec, req)

	check := httptest.NewRequest(method, path, bytes.NewReader(raw))
	check.Header = req.Header.Clone()
	if err := a.contract.ValidateResponse(check, rec.Code, rec.Header(), rec.Body.Bytes()); err != nil {
		t.Fatalf("%s %s: response %d breaks the contract: %v\n%s", method, path, rec.Code, err, rec.Body)
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func verifyBody(phone, role string) map[string]any {
	return map[string]any{
		"phone": phone, "code": "1234", "role": role,
		"device":         map[string]any{"install_id": uuid.NewString(), "client": "MOBILE_APP", "platform": "ANDROID", "app_version": "1.0.0"},
		"accepted_legal": []map[string]string{{"document_type": "TERMS", "version": "2026-11"}, {"document_type": "PRIVACY", "version": "2026-11"}},
	}
}

// TestSignInToHomeFlow walks a new customer through the first sign-in, as the mobile app does,
// and checks every response against the contract (AUTH-01, AUTH-03, AUTH-08, AUTH-10, PROF-10, PROF-11).
func TestSignInToHomeFlow(t *testing.T) {
	a := newApp(t)

	if code, body := a.call(t, http.MethodPost, "/v1/auth/otp/request", "", map[string]string{"phone": "+94771234567"}); code != 202 || body["delivery"] != "BYPASS" {
		t.Fatalf("request code: %d %v", code, body)
	}
	code, session := a.call(t, http.MethodPost, "/v1/auth/otp/verify", "", verifyBody("+94771234567", "CUSTOMER"))
	if code != 200 || session["is_new_user"] != true {
		t.Fatalf("verify: %d %v", code, session)
	}
	me := session["me"].(map[string]any)
	if me["profile_complete"] != false || me["phone_hint"] != "+94 77 ••• 4567" {
		t.Fatalf("new user's profile: %v", me)
	}
	access, refresh := session["access_token"].(string), session["refresh_token"].(string)

	// PROF-11: customer endpoints wait for the name.
	if code, body := a.call(t, http.MethodGet, "/v1/customer/home", access, nil); code != 403 || body["code"] != "profile_incomplete" {
		t.Fatalf("home before name: %d %v", code, body)
	}

	// PROF-10: save the name.
	if code, body := a.call(t, http.MethodPatch, "/v1/me", access, map[string]string{"language": "si"}); code != 422 {
		t.Fatalf("patch without name: %d %v", code, body)
	}
	code, me = a.call(t, http.MethodPatch, "/v1/me", access, map[string]string{"full_name": "Ishan Fernando", "language": "si"})
	if code != 200 || me["profile_complete"] != true || me["initials"] != "IF" || me["language"] != "si" {
		t.Fatalf("patch: %d %v", code, me)
	}
	if code, me := a.call(t, http.MethodGet, "/v1/me", access, nil); code != 200 || me["display_name"] != "Ishan Fernando" {
		t.Fatalf("get me: %d %v", code, me)
	}

	// AUTH-08 and AUTH-10.
	code, tokens := a.call(t, http.MethodPost, "/v1/auth/token/refresh", "", map[string]string{"refresh_token": refresh})
	if code != 200 || tokens["refresh_token"] == refresh {
		t.Fatalf("refresh: %d %v", code, tokens)
	}
	if code, _ := a.call(t, http.MethodPost, "/v1/auth/logout", tokens["access_token"].(string), nil); code != 204 {
		t.Fatalf("logout: %d", code)
	}
	if code, body := a.call(t, http.MethodPost, "/v1/auth/token/refresh", "", map[string]string{"refresh_token": tokens["refresh_token"].(string)}); code != 401 || body["code"] != "session_revoked" {
		t.Fatalf("refresh after logout: %d %v", code, body)
	}
}

func TestUnknownFieldsAreRefused(t *testing.T) {
	a := newApp(t)
	code, body := a.call(t, http.MethodPost, "/v1/auth/otp/request", "", map[string]string{"phone": "+94771234567", "phon": "typo"})
	if code != 422 || !strings.Contains(body["errors"].([]any)[0].(map[string]any)["field"].(string), "phon") {
		t.Fatalf("got %d %v", code, body)
	}
}

// TestStaffSignIn checks ADM-01: staff sign in to the admin portal; customers can't.
func TestStaffSignIn(t *testing.T) {
	a := newApp(t)
	staffBody := map[string]string{"phone": "+94771230099", "code": "1234"}
	if code, body := a.call(t, http.MethodPost, "/v1/admin/auth/otp/verify", "", staffBody); code != 403 || body["code"] != "forbidden" {
		t.Fatalf("unknown staff: %d %v", code, body)
	}

	// Make a user, then give them the ADMIN role.
	_, session := a.call(t, http.MethodPost, "/v1/auth/otp/verify", "", verifyBody("+94771230099", "CUSTOMER"))
	uid := uuid.MustParse(session["me"].(map[string]any)["id"].(string))
	_ = a.idRepo.GrantRole(t.Context(), uid, "ADMIN")
	a.call(t, http.MethodPatch, "/v1/me", session["access_token"].(string), map[string]string{"full_name": "Dev Admin"})

	code, staff := a.call(t, http.MethodPost, "/v1/admin/auth/otp/verify", "", staffBody)
	if code != 200 {
		t.Fatalf("staff verify: %d %v", code, staff)
	}
	access := staff["access_token"].(string)
	if code, me := a.call(t, http.MethodGet, "/v1/admin/me", access, nil); code != 200 || me["display_name"] != "Dev Admin" {
		t.Fatalf("admin me: %d %v", code, me)
	}
	// ADM-02: the staff token can't be used on user endpoints.
	if code, _ := a.call(t, http.MethodGet, "/v1/me", access, nil); code != 401 {
		t.Fatalf("staff token on /v1/me: %d", code)
	}
}

var echoParam = regexp.MustCompile(`:([A-Za-z]+)`)

// TestRoutesMatchTheContract fails if the server exposes a /v1 route the contract doesn't define,
// and reports how many contract operations served locally (x-stage L) are still to be built.
func TestRoutesMatchTheContract(t *testing.T) {
	a := newApp(t)
	inContract := map[string]bool{}
	pending := map[string]bool{}
	for path, item := range a.contract.Doc().Paths.Map() {
		for method, op := range item.Operations() {
			key := method + " " + path
			inContract[key] = true
			if op.Extensions["x-stage"] == "L" {
				pending[key] = true
			}
		}
	}
	for _, r := range a.e.Routes() {
		if !strings.HasPrefix(r.Path, "/v1/") || strings.HasSuffix(r.Path, "*") || r.Method == echo.RouteNotFound {
			continue
		}
		key := r.Method + " " + echoParam.ReplaceAllString(r.Path, "{$1}")
		if !inContract[key] {
			t.Errorf("route %s is not in the contract; add it to contracts/openapi first", key)
		}
		delete(pending, key)
	}
	left := make([]string, 0, len(pending))
	for k := range pending {
		left = append(left, k)
	}
	sort.Strings(left)
	t.Logf("%d locally served operations (of %d in the contract) are not implemented yet", len(left), len(inContract))
}

func TestHealthAndGroupGuards(t *testing.T) {
	a := newApp(t)
	get := func(path, token string) int {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		a.e.ServeHTTP(rec, req)
		_, _ = io.Copy(io.Discard, rec.Body)
		return rec.Code
	}
	customer, _, _ := a.tokens.Issue(reqctx.Principal{UserID: uuid.New(), SessionID: uuid.New(), Audience: reqctx.AudienceApp, Roles: []string{reqctx.RoleCustomer}})
	staff, _, _ := a.tokens.Issue(reqctx.Principal{UserID: uuid.New(), SessionID: uuid.New(), Audience: reqctx.AudienceAdmin, Roles: []string{reqctx.RoleAdmin}})

	for _, c := range []struct {
		path, token string
		want        int
	}{
		{"/healthz", "", 200},
		{"/v1/me", "", 401},                  // user group needs a user token
		{"/v1/driver/home", customer, 403},   // HOME-03: a customer can't use driver endpoints
		{"/v1/admin/drivers", customer, 401}, // ADM-02: user tokens never work on admin routes
		{"/v1/customer/home", staff, 401},    // ADM-02: staff tokens never work on user routes
	} {
		if got := get(c.path, c.token); got != c.want {
			t.Errorf("GET %s: %d, want %d", c.path, got, c.want)
		}
	}
}

// runJob runs one background job now, as the runner would.
func (a *app) runJob(t *testing.T, name string) {
	t.Helper()
	if ran, err := a.jobs.RunOnce(context.Background(), name); err != nil || !ran {
		t.Fatalf("job %s: ran %v, %v", name, ran, err)
	}
}
