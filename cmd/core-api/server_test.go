package main

import (
	"bytes"
	"crypto/ed25519"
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
	"github.com/icarri/icarri-backend/internal/platform/authn"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/logx"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

func testServer(t *testing.T) (*echo.Echo, *authn.Tokens, *httpx.Contract) {
	t.Helper()
	k, err := httpx.LoadContract(contracts.OpenAPI)
	if err != nil {
		t.Fatal(err)
	}
	seed := make([]byte, ed25519.SeedSize)
	tokens := authn.NewTokens("icarri-test", ed25519.NewKeyFromSeed(seed), 15*time.Minute, 10*time.Minute)
	d := deps{log: logx.New(slog.LevelError, "json", &bytes.Buffer{}), tokens: tokens, contract: k}
	return newServer(d), tokens, k
}

var echoParam = regexp.MustCompile(`:([A-Za-z]+)`)

// TestRoutesMatchTheContract fails if the server exposes a /v1 route the contract doesn't define,
// and reports how many contract operations served locally (x-stage L) are still to be built.
func TestRoutesMatchTheContract(t *testing.T) {
	e, _, k := testServer(t)

	inContract := map[string]bool{}
	pending := map[string]bool{}
	for path, item := range k.Doc().Paths.Map() {
		for method, op := range item.Operations() {
			key := method + " " + path
			inContract[key] = true
			if op.Extensions["x-stage"] == "L" {
				pending[key] = true
			}
		}
	}

	for _, r := range e.Routes() {
		if !strings.HasPrefix(r.Path, "/v1/") || strings.HasSuffix(r.Path, "*") || r.Method == echo.RouteNotFound {
			continue
		}
		key := r.Method + " " + echoParam.ReplaceAllString(r.Path, "{$1}")
		if !inContract[key] {
			t.Errorf("route %s is not in the contract; add it to contracts/openapi first", key)
		}
		delete(pending, key)
	}

	var left []string
	for k := range pending {
		left = append(left, k)
	}
	sort.Strings(left)
	t.Logf("%d locally served operations (of %d in the contract) are not implemented yet", len(left), len(inContract))
}

func TestHealthAndGroupGuards(t *testing.T) {
	e, tokens, _ := testServer(t)
	get := func(path, token string) int {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec.Code
	}
	customer, _, _ := tokens.Issue(reqctx.Principal{UserID: uuid.New(), SessionID: uuid.New(), Audience: reqctx.AudienceApp, Roles: []string{reqctx.RoleCustomer}})
	staff, _, _ := tokens.Issue(reqctx.Principal{UserID: uuid.New(), SessionID: uuid.New(), Audience: reqctx.AudienceAdmin, Roles: []string{reqctx.RoleAdmin}})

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
