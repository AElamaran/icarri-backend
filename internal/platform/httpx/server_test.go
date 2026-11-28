package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/contracts"
	"github.com/icarri/icarri-backend/internal/platform/logx"
	"github.com/icarri/icarri-backend/internal/platform/problem"
)

func newTestServer(t *testing.T, logs *bytes.Buffer, ready ...Check) *echo.Echo {
	t.Helper()
	return New(Options{Logger: logx.New(slog.LevelDebug, "json", logs), Ready: ready})
}

func do(e *echo.Echo, method, path, body string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) problem.Body {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("content type %q, body %s", ct, rec.Body)
	}
	var b problem.Body
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestUnknownRouteIsProblemWithRequestID(t *testing.T) {
	e := newTestServer(t, &bytes.Buffer{})
	rec := do(e, http.MethodGet, "/v1/nope", "")
	b := decode(t, rec)
	if rec.Code != 404 || b.Code != problem.CodeNotFound || b.RequestID == "" || b.RequestID != rec.Header().Get("X-Request-Id") {
		t.Fatalf("got %d %+v", rec.Code, b)
	}
}

func TestRequestIDFromTrustedProxyIsKept(t *testing.T) {
	e := newTestServer(t, &bytes.Buffer{})
	if got := do(e, http.MethodGet, "/healthz", "", "X-Request-Id", "lb-1234abcd").Header().Get("X-Request-Id"); got != "lb-1234abcd" {
		t.Errorf("valid id replaced: %q", got)
	}
	if got := do(e, http.MethodGet, "/healthz", "", "X-Request-Id", "<script>").Header().Get("X-Request-Id"); got == "<script>" || len(got) != 32 {
		t.Errorf("unsafe id kept: %q", got)
	}
}

func TestPanicBecomes500WithoutLeakingAndIsLogged(t *testing.T) {
	var logs bytes.Buffer
	e := newTestServer(t, &logs)
	e.GET("/boom", func(echo.Context) error { panic("db password is hunter2") })
	rec := do(e, http.MethodGet, "/boom", "")
	b := decode(t, rec)
	if rec.Code != 500 || b.Code != problem.CodeInternal || strings.Contains(rec.Body.String(), "hunter2") {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(logs.String(), "panic") || !strings.Contains(logs.String(), `"status":500`) {
		t.Fatalf("panic not logged with its status: %s", logs.String())
	}
}

func TestSecurityHeaders(t *testing.T) {
	rec := do(newTestServer(t, &bytes.Buffer{}), http.MethodGet, "/healthz", "")
	for h, want := range map[string]string{"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY", "Cache-Control": "no-store"} {
		if got := rec.Header().Get(h); got != want {
			t.Errorf("%s = %q", h, got)
		}
	}
}

func TestReadinessReportsEachDependency(t *testing.T) {
	e := newTestServer(t, &bytes.Buffer{},
		Check{Name: "database", Fn: func(context.Context) error { return nil }},
		Check{Name: "redis", Fn: func(context.Context) error { return errors.New("connection refused") }},
	)
	rec := do(e, http.MethodGet, "/readyz", "")
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), `"database":"ok"`) || !strings.Contains(rec.Body.String(), `"redis":"unavailable"`) {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	if rec := do(newTestServer(t, &bytes.Buffer{}), http.MethodGet, "/healthz", ""); rec.Code != 200 {
		t.Fatalf("healthz %d", rec.Code)
	}
}

// contractServer registers two contract routes behind the validator.
func contractServer(t *testing.T) (*echo.Echo, *string) {
	t.Helper()
	k, err := LoadContract(contracts.OpenAPI)
	if err != nil {
		t.Fatal(err)
	}
	e := newTestServer(t, &bytes.Buffer{})
	seen := new(string)
	echoBody := func(status int) echo.HandlerFunc {
		return func(c echo.Context) error {
			b, _ := io.ReadAll(c.Request().Body)
			*seen = string(b)
			return c.JSON(status, map[string]any{"delivery": "BYPASS", "expires_in_seconds": 300, "resend_after_seconds": 30})
		}
	}
	e.POST("/v1/auth/otp/request", echoBody(202), k.Validate())
	e.POST("/v1/customer/bookings", echoBody(201), k.Validate())
	return e, seen
}

func TestValidRequestReachesHandlerWithBodyIntact(t *testing.T) {
	e, seen := contractServer(t)
	rec := do(e, http.MethodPost, "/v1/auth/otp/request", `{"phone":"+94771234567"}`)
	if rec.Code != 202 || *seen != `{"phone":"+94771234567"}` {
		t.Fatalf("got %d, handler saw %q", rec.Code, *seen)
	}
}

// AUTH-02: an invalid phone is a 422 that names the field.
func TestAUTH02_InvalidPhoneNamesTheField(t *testing.T) {
	e, _ := contractServer(t)
	b := decode(t, do(e, http.MethodPost, "/v1/auth/otp/request", `{"phone":"+94123"}`))
	if b.Status != 422 || b.Code != problem.CodeValidationFailed || len(b.Errors) != 1 || b.Errors[0].Field != "phone" || b.Errors[0].Code != "pattern" {
		t.Fatalf("got %+v", b)
	}
}

func TestMissingFieldAndNestedErrors(t *testing.T) {
	e, _ := contractServer(t)
	b := decode(t, do(e, http.MethodPost, "/v1/auth/otp/request", `{}`))
	if len(b.Errors) != 1 || b.Errors[0].Field != "phone" || b.Errors[0].Code != "required" {
		t.Fatalf("missing phone: %+v", b)
	}

	b = decode(t, do(e, http.MethodPost, "/v1/customer/bookings", `{"trip_id":"6a1f9c2e-3b4d-4e5f-8a9b-0c1d2e3f4a5b","seat_nos":[0]}`,
		"Idempotency-Key", "8f14e45f-ceea-4e3a-9b8e-2a1c3d4e5f60"))
	if len(b.Errors) != 1 || b.Errors[0].Field != "seat_nos[0]" || b.Errors[0].Code != "minimum" {
		t.Fatalf("nested: %+v", b)
	}
}

// BOOK-09 precondition: a booking without an Idempotency-Key is refused before any handler runs.
func TestMissingIdempotencyKeyIsRefused(t *testing.T) {
	e, seen := contractServer(t)
	b := decode(t, do(e, http.MethodPost, "/v1/customer/bookings", `{"trip_id":"6a1f9c2e-3b4d-4e5f-8a9b-0c1d2e3f4a5b","seat_nos":[6]}`))
	if b.Status != 422 || len(b.Errors) != 1 || b.Errors[0].Field != "Idempotency-Key" || b.Errors[0].Code != "required" || *seen != "" {
		t.Fatalf("got %+v, handler saw %q", b, *seen)
	}
}

func TestMalformedJSONIs400(t *testing.T) {
	e, _ := contractServer(t)
	b := decode(t, do(e, http.MethodPost, "/v1/auth/otp/request", `{"phone":`))
	if b.Status != 400 || b.Code != problem.CodeBadRequest {
		t.Fatalf("got %+v", b)
	}
}
