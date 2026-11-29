package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/redis/go-redis/v9"

	"github.com/icarri/icarri-backend/internal/platform/authn"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/idempotency"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// deps are what the routes need. pool, redis, objects and idem are nil in route tests.
type deps struct {
	log      *slog.Logger
	pool     *pgxpool.Pool
	redis    *redis.Client
	objects  interface{ Ping(context.Context) error }
	tokens   *authn.Tokens
	contract *httpx.Contract
	idem     idempotency.Store

	// profileGuard refuses customer and driver endpoints until the profile is complete.
	profileGuard echo.MiddlewareFunc
	// approvedDriver refuses driver routes that need an approved driver profile.
	approvedDriver echo.MiddlewareFunc
	// can checks a staff permission on admin routes.
	can func(permission string) echo.MiddlewareFunc
	// active refuses suspended accounts on every signed-in group, even with a valid access token.
	active echo.MiddlewareFunc
}

func newServer(d deps, modules ...httpx.Module) *echo.Echo {
	var ready []httpx.Check
	if d.pool != nil {
		ready = append(ready, httpx.Check{Name: "database", Fn: d.pool.Ping})
	}
	if d.redis != nil {
		ready = append(ready, httpx.Check{Name: "redis", Fn: func(ctx context.Context) error { return d.redis.Ping(ctx).Err() }})
	}
	if d.objects != nil {
		ready = append(ready, httpx.Check{Name: "objects", Fn: d.objects.Ping})
	}
	e := httpx.New(httpx.Options{Logger: d.log, Ready: ready})

	validate := d.contract.Validate()
	user := d.tokens.Require(reqctx.AudienceApp)
	staff := d.tokens.Require(reqctx.AudienceAdmin)
	pass := func(next echo.HandlerFunc) echo.HandlerFunc { return next }
	guard := pass
	if d.profileGuard != nil {
		guard = d.profileGuard
	}
	approved := pass
	if d.approvedDriver != nil {
		approved = d.approvedDriver
	}
	active := pass
	if d.active != nil {
		active = d.active
	}
	can := func(string) echo.MiddlewareFunc { return pass }
	if d.can != nil {
		can = d.can
	}
	idempotent := pass
	if d.idem != nil {
		idempotent = idempotency.Middleware(d.idem, 24*time.Hour, d.log)
	}

	v1 := e.Group("/v1")
	g := httpx.Groups{
		Auth:      v1.Group("/auth", validate),
		Ref:       v1.Group("/ref", validate),
		Me:        v1.Group("/me", user, active, validate),
		Customer:  v1.Group("/customer", user, authn.RequireRole(reqctx.RoleCustomer), authn.ActAs("CUSTOMER"), active, guard, validate),
		Driver:    v1.Group("/driver", user, authn.RequireRole(reqctx.RoleDriver), authn.ActAs("DRIVER"), active, guard, validate),
		AdminAuth: v1.Group("/admin/auth", validate),
		Admin:     v1.Group("/admin", staff, active, validate),

		ApprovedDriver: approved,
		Can:            can,

		User:       user,
		Staff:      staff,
		Idempotent: idempotent,
	}
	for _, m := range modules {
		m.Register(g)
	}
	return e
}
