// Package idempotency makes retried writes safe. Routes that book seats or move money carry an
// Idempotency-Key header (the contract's `x-idempotency: required`). The first request with a key
// runs and its response is stored in platform.idempotency_keys; a retry with the same key and the
// same body gets the stored response replayed, without running the handler again.
//
// This is the outer guard. Tables such as trips.bookings also hold the key under a unique
// constraint, so even if storing a response fails, the write can't happen twice.
package idempotency

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// Key identifies one user action.
type Key struct {
	UserID uuid.UUID
	Scope  string // method and path, e.g. "POST /v1/customer/bookings"
	Value  string // the Idempotency-Key header
}

// Record is what an earlier request with the same key left behind.
type Record struct {
	InProgress  bool
	RequestHash []byte
	Status      int
	Body        []byte
}

// Store persists keys.
type Store interface {
	// Begin claims the key and returns nil, or returns the existing record if the key is taken.
	Begin(ctx context.Context, k Key, requestHash []byte, ttl time.Duration) (*Record, error)
	// Complete stores the response of a claimed key.
	Complete(ctx context.Context, k Key, status int, body []byte) error
	// Release frees a claimed key so the request can be retried.
	Release(ctx context.Context, k Key) error
}

// ReplayedHeader marks a response that was replayed from an earlier request.
const ReplayedHeader = "Idempotent-Replayed"

// Middleware applies idempotency to a route. Use it after authentication and contract validation.
func Middleware(store Store, ttl time.Duration, log *slog.Logger) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			req := c.Request()
			ctx := req.Context()
			value := req.Header.Get("Idempotency-Key")
			if value == "" {
				return next(c) // the contract validator enforces the header where it is required
			}
			p, ok := reqctx.PrincipalFrom(ctx)
			if !ok {
				return problem.Unauthenticated()
			}
			body, err := io.ReadAll(req.Body)
			if err != nil {
				return problem.BadRequest("The request body could not be read.").WithCause(err)
			}
			req.Body = io.NopCloser(bytes.NewReader(body))

			key := Key{UserID: p.UserID, Scope: req.Method + " " + req.URL.Path, Value: value}
			sum := sha256.Sum256(append([]byte(key.Scope+"\n"), body...))
			hash := sum[:]

			existing, err := store.Begin(ctx, key, hash, ttl)
			if err != nil {
				return problem.ServiceUnavailable("Please try again in a moment.").WithCause(err)
			}
			if existing != nil {
				return replay(c, existing, hash)
			}

			capture := &captureWriter{ResponseWriter: c.Response().Writer}
			c.Response().Writer = capture
			if err := next(c); err != nil {
				c.Error(err) // render now so the response can be stored
			}
			status := c.Response().Status
			// Store the outcome of anything the server decided. Free the key when the server could
			// not decide (5xx) or asked the client to slow down (429), so a retry runs again.
			if status >= 500 || status == http.StatusTooManyRequests {
				if err := store.Release(context.WithoutCancel(ctx), key); err != nil {
					log.ErrorContext(ctx, "idempotency: release key", "error", err)
				}
				return nil
			}
			stored := capture.buf.Bytes()
			if len(stored) > 0 && !json.Valid(stored) {
				stored = nil
			}
			if err := store.Complete(context.WithoutCancel(ctx), key, status, stored); err != nil {
				log.ErrorContext(ctx, "idempotency: store response", "error", err)
			}
			return nil
		}
	}
}

func replay(c echo.Context, r *Record, hash []byte) error {
	if !bytes.Equal(r.RequestHash, hash) {
		return problem.Conflict(problem.CodeIdempotencyKeyReused,
			"This request key was already used for a different request.")
	}
	if r.InProgress {
		return problem.Conflict(problem.CodeConflict, "This request is still being processed. Please try again in a moment.")
	}
	c.Response().Header().Set(ReplayedHeader, "true")
	if len(r.Body) == 0 {
		return c.NoContent(r.Status)
	}
	contentType := echo.MIMEApplicationJSON
	if r.Status >= 400 {
		contentType = "application/problem+json"
	}
	return c.Blob(r.Status, contentType, r.Body)
}

// captureWriter keeps a copy of the response body.
type captureWriter struct {
	http.ResponseWriter
	buf bytes.Buffer
}

func (w *captureWriter) Write(b []byte) (int, error) {
	w.buf.Write(b)
	return w.ResponseWriter.Write(b)
}
