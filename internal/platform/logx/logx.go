// Package logx sets up structured logging. Every record written with a request's context
// (slog.InfoContext(ctx, ...)) automatically carries request_id, trace_id and user_id, so one id
// finds every line of a request (docs/engineering/debugging.md).
//
// Never log personal data: phone numbers, names, emails, tokens, codes or document numbers. Log
// ids and hints instead.
package logx

import (
	"context"
	"io"
	"log/slog"

	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// New returns a logger writing JSON (format "json") or human-readable text ("text") to w.
func New(level slog.Level, format string, w io.Writer) *slog.Logger {
	opts := &slog.HandlerOptions{Level: level}
	var h slog.Handler
	if format == "text" {
		h = slog.NewTextHandler(w, opts)
	} else {
		h = slog.NewJSONHandler(w, opts)
	}
	return slog.New(contextHandler{h})
}

// contextHandler adds the request's ids to every record.
type contextHandler struct{ slog.Handler }

func (h contextHandler) Handle(ctx context.Context, r slog.Record) error {
	if id := reqctx.RequestID(ctx); id != "" {
		r.AddAttrs(slog.String("request_id", id))
	}
	if id := reqctx.TraceID(ctx); id != "" {
		r.AddAttrs(slog.String("trace_id", id))
	}
	if p, ok := reqctx.PrincipalFrom(ctx); ok {
		r.AddAttrs(slog.String("user_id", p.UserID.String()))
	}
	return h.Handler.Handle(ctx, r)
}

func (h contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return contextHandler{h.Handler.WithAttrs(attrs)}
}

func (h contextHandler) WithGroup(name string) slog.Handler {
	return contextHandler{h.Handler.WithGroup(name)}
}
