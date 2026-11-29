package rpc

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// Headers that carry the caller across a service call, so the service's audit columns, change log
// and logs name the same user, request and trace as the Core API's.
const (
	headerRequestID = "X-Request-Id"
	headerTraceID   = "X-Trace-Id"
	headerActorID   = "X-Actor-User-Id"
	headerActorKind = "X-Actor-Kind"
	headerReason    = "X-Change-Reason"
)

// ErrUnauthenticated is returned by the server interceptor for a missing or wrong credential.
var ErrUnauthenticated = errors.New("rpc: missing or invalid service credential")

// ClientInterceptor adds the service credential and the caller's context to every call.
//
// The credential is a shared secret for now. On Cloud Run the services sit behind private ingress
// and the token check becomes a Google-signed identity token check, with no change to callers.
func ClientInterceptor(token string) connect.Interceptor {
	return connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			h := req.Header()
			h.Set("Authorization", "Bearer "+token)
			setIf(h, headerRequestID, reqctx.RequestID(ctx))
			setIf(h, headerTraceID, reqctx.TraceID(ctx))
			setIf(h, headerActorKind, reqctx.ActorKind(ctx))
			setIf(h, headerReason, reqctx.Reason(ctx))
			if p, ok := reqctx.PrincipalFrom(ctx); ok {
				h.Set(headerActorID, p.UserID.String())
			}
			return next(ctx, req)
		}
	})
}

// ServerInterceptor checks the service credential and restores the caller's context.
func ServerInterceptor(token string) connect.Interceptor {
	want := []byte("Bearer " + token)
	return connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			h := req.Header()
			if token == "" || subtle.ConstantTimeCompare([]byte(h.Get("Authorization")), want) != 1 {
				return nil, connect.NewError(connect.CodeUnauthenticated, ErrUnauthenticated)
			}
			if id := h.Get(headerRequestID); id != "" {
				ctx = reqctx.WithRequestID(ctx, id)
			}
			if id := h.Get(headerTraceID); id != "" {
				ctx = reqctx.WithTraceID(ctx, id)
			}
			if kind := h.Get(headerActorKind); kind != "" {
				ctx = reqctx.WithActorKind(ctx, kind)
			}
			if reason := h.Get(headerReason); reason != "" {
				ctx = reqctx.WithReason(ctx, reason)
			}
			if id, err := uuid.Parse(h.Get(headerActorID)); err == nil {
				ctx = reqctx.WithPrincipal(ctx, reqctx.Principal{UserID: id})
			}
			return next(ctx, req)
		}
	})
}

func setIf(h http.Header, key, value string) {
	if strings.TrimSpace(value) != "" {
		h.Set(key, value)
	}
}
