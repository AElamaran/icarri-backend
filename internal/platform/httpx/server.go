// Package httpx builds the HTTP server every Core API route runs in: request ids, panic recovery,
// access logs, security headers, body limits, problem-details errors, health checks, and
// validation of every request against the contract (contract.go).
package httpx

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"runtime/debug"
	"strconv"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"

	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// Check is one readiness dependency, such as the database or Redis.
type Check struct {
	Name string
	Fn   func(ctx context.Context) error
}

// Options configure New.
type Options struct {
	Logger    *slog.Logger
	BodyLimit string  // e.g. "1M"
	Ready     []Check // run by GET /readyz
}

// New returns an Echo instance with the standard middleware and health routes.
func New(o Options) *echo.Echo {
	if o.BodyLimit == "" {
		o.BodyLimit = "1M"
	}
	e := echo.New()
	e.HideBanner, e.HidePort = true, true
	// Client IPs (used by rate limits) come from the connection, never from headers a client can
	// forge. Behind Cloud Run / Cloudflare this changes to trusting their forwarded header only.
	e.IPExtractor = echo.ExtractIPDirect()
	e.HTTPErrorHandler = ErrorHandler(o.Logger)
	// Order matters: ids first, then the access log around recovery, so a panic is still logged.
	e.Use(requestIDs, accessLog(o.Logger), recoverer, securityHeaders, middleware.BodyLimit(o.BodyLimit))

	e.GET("/healthz", func(c echo.Context) error {
		return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
	})
	e.GET("/readyz", func(c echo.Context) error {
		ctx, cancel := context.WithTimeout(c.Request().Context(), 3*time.Second)
		defer cancel()
		status, code := map[string]string{}, http.StatusOK
		for _, ch := range o.Ready {
			if err := ch.Fn(ctx); err != nil {
				status[ch.Name] = "unavailable"
				code = http.StatusServiceUnavailable
				o.Logger.WarnContext(ctx, "readiness check failed", "check", ch.Name, "error", err)
				continue
			}
			status[ch.Name] = "ok"
		}
		return c.JSON(code, status)
	})
	return e
}

// Server wraps the handler in an http.Server with safe timeouts.
func Server(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
}

// validRequestID accepts ids from a trusted proxy; anything else is replaced.
var validRequestID = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)

// traceparent is the W3C Trace Context header: version-traceid-parentid-flags.
var traceparent = regexp.MustCompile(`^[0-9a-f]{2}-([0-9a-f]{32})-[0-9a-f]{16}-[0-9a-f]{2}$`)

func requestIDs(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		req := c.Request()
		id := req.Header.Get(echo.HeaderXRequestID)
		if !validRequestID.MatchString(id) {
			id = newID()
		}
		ctx := reqctx.WithRequestID(req.Context(), id)
		if m := traceparent.FindStringSubmatch(req.Header.Get("traceparent")); m != nil {
			ctx = reqctx.WithTraceID(ctx, m[1])
		}
		c.SetRequest(req.WithContext(ctx))
		c.Response().Header().Set(echo.HeaderXRequestID, id)
		return next(c)
	}
}

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func recoverer(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) (err error) {
		defer func() {
			if r := recover(); r != nil {
				err = problem.Internal().WithCause(fmt.Errorf("panic: %v\n%s", r, debug.Stack()))
			}
		}()
		return next(c)
	}
}

func accessLog(log *slog.Logger) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			start := time.Now()
			err := next(c)
			if err != nil {
				c.Error(err) // render now so the status below is the one sent
			}
			status := c.Response().Status
			level := slog.LevelInfo
			if status >= 500 {
				level = slog.LevelError
			}
			if c.Path() == "/healthz" || c.Path() == "/readyz" {
				level = slog.LevelDebug
			}
			log.Log(c.Request().Context(), level, "http request",
				"method", c.Request().Method,
				"route", c.Path(),
				"status", status,
				"duration_ms", time.Since(start).Milliseconds(),
				"bytes", c.Response().Size,
			)
			return nil
		}
	}
}

func securityHeaders(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		h := c.Response().Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		h.Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains")
		h.Set("Cache-Control", "no-store")
		return next(c)
	}
}

// ErrorHandler renders every error as problem details. Problems pass through; framework errors are
// mapped; anything else becomes 500 `internal`, logged with its cause and never sent.
func ErrorHandler(log *slog.Logger) echo.HTTPErrorHandler {
	return func(err error, c echo.Context) {
		if c.Response().Committed {
			return
		}
		ctx := c.Request().Context()
		p, ok := problem.As(err)
		if !ok {
			p = fromEcho(err)
		}
		switch {
		case p.Status >= 500:
			log.ErrorContext(ctx, "request failed", "code", p.Code, "error", err)
		case errors.Unwrap(p) != nil:
			log.DebugContext(ctx, "request refused", "code", p.Code, "error", err)
		}
		if p.RetryAfter > 0 {
			c.Response().Header().Set("Retry-After", strconv.Itoa(int(p.RetryAfter.Seconds())))
		}
		body, mErr := json.Marshal(p.Body(reqctx.RequestID(ctx)))
		if mErr != nil {
			log.ErrorContext(ctx, "render problem", "error", mErr)
			_ = c.NoContent(http.StatusInternalServerError)
			return
		}
		_ = c.Blob(p.Status, "application/problem+json", body)
	}
}

func fromEcho(err error) *problem.Problem {
	var he *echo.HTTPError
	if errors.As(err, &he) {
		switch he.Code {
		case http.StatusNotFound:
			return problem.NotFound()
		case http.StatusMethodNotAllowed:
			p := problem.NotFound()
			p.Status = http.StatusMethodNotAllowed
			return p
		case http.StatusRequestEntityTooLarge:
			p := problem.BadRequest("The request is too large.")
			p.Status = http.StatusRequestEntityTooLarge
			return p
		case http.StatusBadRequest, http.StatusUnsupportedMediaType:
			return problem.BadRequest("The request body is not valid JSON.").WithCause(err)
		}
	}
	return problem.Internal().WithCause(err)
}
