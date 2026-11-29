package httpx

import "github.com/labstack/echo/v4"

// Groups are the endpoint groups of ADR 0003. Modules register routes on them, so every route
// gets its group's authentication, role check, actor kind and contract validation.
type Groups struct {
	Auth      *echo.Group // /v1/auth: public (logout adds User)
	Ref       *echo.Group // /v1/ref: public
	Me        *echo.Group // /v1/me: any signed-in user
	Customer  *echo.Group // /v1/customer: CUSTOMER role and a complete profile
	Driver    *echo.Group // /v1/driver: DRIVER role and a complete profile (approval per route)
	AdminAuth *echo.Group // /v1/admin/auth: public (logout adds Staff)
	Admin     *echo.Group // /v1/admin: staff token

	ApprovedDriver echo.MiddlewareFunc // on driver routes that need an approved driver profile

	// Can returns a check that the staff member has the permission (kyc.review, user.suspend, ...),
	// for admin routes; 403 forbidden otherwise.
	Can func(permission string) echo.MiddlewareFunc

	User       echo.MiddlewareFunc // user token, for single routes in public groups (logout)
	Staff      echo.MiddlewareFunc // staff token
	Idempotent echo.MiddlewareFunc // for operations marked x-idempotency: required
}

// Module is implemented by every Core API module that serves HTTP.
type Module interface {
	Register(g Groups)
}
