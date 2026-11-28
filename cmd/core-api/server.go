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

// deps are what the routes need. pool, redis and idem are nil in route tests.
type deps struct {
	log      *slog.Logger
	pool     *pgxpool.Pool
	redis    *redis.Client
	tokens   *authn.Tokens
	contract *httpx.Contract
	idem     idempotency.Store
}

// Groups are the endpoint groups of ADR 0003. Modules register their routes on them, so every
// route gets its group's authentication, role check, actor kind and contract validation.
type Groups struct {
	Auth      *echo.Group // /v1/auth: public (logout adds User)
	Ref       *echo.Group // /v1/ref: public
	Me        *echo.Group // /v1/me: any signed-in user
	Customer  *echo.Group // /v1/customer: CUSTOMER role
	Driver    *echo.Group // /v1/driver: DRIVER role (approval checked by the module)
	AdminAuth *echo.Group // /v1/admin/auth: public (logout adds Staff)
	Admin     *echo.Group // /v1/admin: staff token

	User       echo.MiddlewareFunc // user token, for single public-group routes such as logout
	Staff      echo.MiddlewareFunc // staff token
	Idempotent echo.MiddlewareFunc // for operations marked x-idempotency: required
}

// module is implemented by every Core API module that serves HTTP.
type module interface {
	Register(g Groups)
}

func newServer(d deps, modules ...module) *echo.Echo {
	var ready []httpx.Check
	if d.pool != nil {
		ready = append(ready, httpx.Check{Name: "database", Fn: d.pool.Ping})
	}
	if d.redis != nil {
		ready = append(ready, httpx.Check{Name: "redis", Fn: func(ctx context.Context) error { return d.redis.Ping(ctx).Err() }})
	}
	e := httpx.New(httpx.Options{Logger: d.log, Ready: ready})

	validate := d.contract.Validate()
	user := d.tokens.Require(reqctx.AudienceApp)
	staff := d.tokens.Require(reqctx.AudienceAdmin)
	idempotent := func(next echo.HandlerFunc) echo.HandlerFunc { return next }
	if d.idem != nil {
		idempotent = idempotency.Middleware(d.idem, 24*time.Hour, d.log)
	}

	v1 := e.Group("/v1")
	g := Groups{
		Auth:      v1.Group("/auth", validate),
		Ref:       v1.Group("/ref", validate),
		Me:        v1.Group("/me", user, validate),
		Customer:  v1.Group("/customer", user, authn.RequireRole(reqctx.RoleCustomer), authn.ActAs("CUSTOMER"), validate),
		Driver:    v1.Group("/driver", user, authn.RequireRole(reqctx.RoleDriver), authn.ActAs("DRIVER"), validate),
		AdminAuth: v1.Group("/admin/auth", validate),
		Admin:     v1.Group("/admin", staff, validate),

		User:       user,
		Staff:      staff,
		Idempotent: idempotent,
	}
	for _, m := range modules {
		m.Register(g)
	}
	return e
}
