// Package reqctx carries per-request values through context.Context: the request id, the trace id
// and the authenticated principal. Logging, errors and database transactions read them from here,
// so they never need to be passed by hand.
package reqctx

import (
	"context"
	"slices"

	"github.com/google/uuid"
)

// Audience says which kind of token authenticated the request.
type Audience string

const (
	AudienceApp   Audience = "app"   // customers and drivers (mobile app and user web app)
	AudienceAdmin Audience = "admin" // staff (admin portal)
)

// Role names as stored in identity.roles.
const (
	RoleCustomer   = "CUSTOMER"
	RoleDriver     = "DRIVER"
	RoleSupport    = "SUPPORT"
	RoleFinance    = "FINANCE"
	RoleAdmin      = "ADMIN"
	RoleSuperAdmin = "SUPER_ADMIN"
)

// Principal is the authenticated caller.
type Principal struct {
	UserID    uuid.UUID
	SessionID uuid.UUID
	Audience  Audience
	Roles     []string
}

// Has reports whether the principal holds the role.
func (p Principal) Has(role string) bool { return slices.Contains(p.Roles, role) }

// ActorKind is the value written to the audit columns: CUSTOMER, DRIVER, STAFF or SYSTEM. Staff
// tokens act as STAFF; an app token acts as DRIVER on /v1/driver and as CUSTOMER elsewhere, which
// the caller states with WithActorKind.
func (p Principal) defaultActorKind() string {
	if p.Audience == AudienceAdmin {
		return "STAFF"
	}
	return "CUSTOMER"
}

type key int

const (
	requestIDKey key = iota
	traceIDKey
	principalKey
	actorKindKey
	reasonKey
)

func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey, id)
}

// RequestID returns the request id, or "" outside a request.
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey).(string)
	return id
}

func WithTraceID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, traceIDKey, id)
}

// TraceID returns the W3C trace id, or "".
func TraceID(ctx context.Context) string {
	id, _ := ctx.Value(traceIDKey).(string)
	return id
}

func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey, p)
}

// PrincipalFrom returns the authenticated caller, if any.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey).(Principal)
	return p, ok
}

// WithActorKind overrides the actor kind recorded for this request (DRIVER on driver endpoints).
func WithActorKind(ctx context.Context, kind string) context.Context {
	return context.WithValue(ctx, actorKindKey, kind)
}

// ActorKind returns the kind to record in audit columns for this request.
func ActorKind(ctx context.Context) string {
	if k, ok := ctx.Value(actorKindKey).(string); ok && k != "" {
		return k
	}
	if p, ok := PrincipalFrom(ctx); ok {
		return p.defaultActorKind()
	}
	return "SYSTEM"
}

// WithReason attaches a human reason (rejections, cancellations) for the change log and history.
func WithReason(ctx context.Context, reason string) context.Context {
	return context.WithValue(ctx, reasonKey, reason)
}

// Reason returns the change reason, or "".
func Reason(ctx context.Context) string {
	r, _ := ctx.Value(reasonKey).(string)
	return r
}
