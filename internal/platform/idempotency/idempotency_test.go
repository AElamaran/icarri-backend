package idempotency

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/logx"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// memStore is an in-memory Store for tests.
type memStore struct {
	mu      sync.Mutex
	records map[Key]*Record
	failing bool
}

func (m *memStore) Begin(_ context.Context, k Key, hash []byte, _ time.Duration) (*Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failing {
		return nil, errors.New("database down")
	}
	if r, ok := m.records[k]; ok {
		cp := *r
		return &cp, nil
	}
	m.records[k] = &Record{InProgress: true, RequestHash: hash}
	return nil, nil
}

func (m *memStore) Complete(_ context.Context, k Key, status int, body []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.records[k]
	r.InProgress, r.Status, r.Body = false, status, append([]byte(nil), body...)
	return nil
}

func (m *memStore) Release(_ context.Context, k Key) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.records, k)
	return nil
}

type fixture struct {
	store *memStore
	calls int
	reply func(c echo.Context) error
	e     *echo.Echo
	user  uuid.UUID
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{store: &memStore{records: map[Key]*Record{}}, user: uuid.New()}
	f.reply = func(c echo.Context) error {
		return c.JSON(http.StatusCreated, map[string]string{"booking_ref": "BK-4M9X2QTA"})
	}
	log := logx.New(slog.LevelError, "json", &bytes.Buffer{})
	f.e = httpx.New(httpx.Options{Logger: log})
	asUser := func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			p := reqctx.Principal{UserID: f.user, Audience: reqctx.AudienceApp}
			c.SetRequest(c.Request().WithContext(reqctx.WithPrincipal(c.Request().Context(), p)))
			return next(c)
		}
	}
	f.e.POST("/v1/customer/bookings", func(c echo.Context) error { f.calls++; return f.reply(c) },
		asUser, Middleware(f.store, 24*time.Hour, log))
	return f
}

func (f *fixture) post(key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/v1/customer/bookings", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	rec := httptest.NewRecorder()
	f.e.ServeHTTP(rec, req)
	return rec
}

// BOOK-09: the same key and body returns the first result and runs the handler once.
func TestBOOK09_RetryReplaysFirstResult(t *testing.T) {
	f := newFixture(t)
	first := f.post("k1", `{"seat_nos":[6]}`)
	second := f.post("k1", `{"seat_nos":[6]}`)
	if f.calls != 1 {
		t.Fatalf("handler ran %d times", f.calls)
	}
	if second.Code != first.Code || second.Body.String() != first.Body.String() || second.Header().Get(ReplayedHeader) != "true" {
		t.Fatalf("replay differs: %d %s vs %d %s", first.Code, first.Body, second.Code, second.Body)
	}
}

// BOOK-09: the same key with a different body is refused.
func TestBOOK09_SameKeyDifferentBodyIsRefused(t *testing.T) {
	f := newFixture(t)
	f.post("k1", `{"seat_nos":[6]}`)
	rec := f.post("k1", `{"seat_nos":[7]}`)
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), problem.CodeIdempotencyKeyReused) || f.calls != 1 {
		t.Fatalf("got %d %s after %d calls", rec.Code, rec.Body, f.calls)
	}
}

func TestDifferentKeysRunSeparately(t *testing.T) {
	f := newFixture(t)
	f.post("k1", `{}`)
	f.post("k2", `{}`)
	if f.calls != 2 {
		t.Fatalf("calls %d", f.calls)
	}
}

func TestBusinessErrorsAreStoredAndReplayed(t *testing.T) {
	f := newFixture(t)
	f.reply = func(echo.Context) error {
		return problem.Conflict(problem.CodeSeatUnavailable, "That seat was just taken.")
	}
	first := f.post("k1", `{}`)
	second := f.post("k1", `{}`)
	if first.Code != 409 || second.Code != 409 || f.calls != 1 || second.Header().Get("Content-Type") != "application/problem+json" {
		t.Fatalf("got %d then %d (%s), calls %d", first.Code, second.Code, second.Header().Get("Content-Type"), f.calls)
	}
}

func TestServerErrorsReleaseTheKey(t *testing.T) {
	f := newFixture(t)
	f.reply = func(echo.Context) error { return errors.New("payments timed out") }
	if rec := f.post("k1", `{}`); rec.Code != 500 {
		t.Fatalf("first: %d", rec.Code)
	}
	f.reply = func(c echo.Context) error { return c.JSON(http.StatusCreated, map[string]string{"ok": "yes"}) }
	if rec := f.post("k1", `{}`); rec.Code != 201 || f.calls != 2 {
		t.Fatalf("retry after 500 must run again: %d, calls %d", rec.Code, f.calls)
	}
}

func TestInProgressIsAConflict(t *testing.T) {
	f := newFixture(t)
	f.post("k1", `{}`) // stores the record with the real request hash
	k := Key{UserID: f.user, Scope: "POST /v1/customer/bookings", Value: "k1"}
	f.store.records[k].InProgress = true // as if the first request were still running
	rec := f.post("k1", `{}`)
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), "still being processed") || f.calls != 1 {
		t.Fatalf("got %d %s, calls %d", rec.Code, rec.Body, f.calls)
	}
}

func TestStoreDownIs503AndHandlerDoesNotRun(t *testing.T) {
	f := newFixture(t)
	f.store.failing = true
	if rec := f.post("k1", `{}`); rec.Code != 503 || f.calls != 0 {
		t.Fatalf("got %d, calls %d", rec.Code, f.calls)
	}
}

func TestKeysAreScopedPerUser(t *testing.T) {
	f := newFixture(t)
	f.post("shared-key", `{}`)
	f.user = uuid.New() // another customer reusing the same key value
	f.post("shared-key", `{}`)
	if f.calls != 2 {
		t.Fatalf("keys leaked across users: calls %d", f.calls)
	}
}
