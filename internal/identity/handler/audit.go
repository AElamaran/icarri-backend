package handler

import (
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/internal/identity/service"
	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/audit"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/problem"
)

// Audit serves the admin audit log (audit.view).
type Audit struct{ log *service.AuditLog }

// NewAudit returns the handler.
func NewAudit(log *service.AuditLog) *Audit { return &Audit{log: log} }

// Register adds the route.
func (h *Audit) Register(g httpx.Groups) {
	g.Admin.GET("/audit-log", h.list, g.Can("audit.view"))
}

func optQuery(c echo.Context, name string) *string {
	if v := c.QueryParam(name); v != "" {
		return &v
	}
	return nil
}

// queryTime reads an optional RFC 3339 time (the contract has checked the format).
func queryTime(c echo.Context, name string) (*time.Time, error) {
	v := c.QueryParam(name)
	if v == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return nil, problem.Validation(problem.FieldError{Field: name, Code: "format", Message: "Use an RFC 3339 time."})
	}
	return &t, nil
}

func (h *Audit) list(c echo.Context) error {
	f := audit.Filter{Action: optQuery(c, "action"), TargetType: optQuery(c, "subject_type"), TargetID: optQuery(c, "subject_id")}
	if v := c.QueryParam("actor_user_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			return problem.Validation(problem.FieldError{Field: "actor_user_id", Code: "format", Message: "Not a valid id."})
		}
		f.ActorID = &id
	}
	var err error
	if f.From, err = queryTime(c, "from"); err != nil {
		return err
	}
	if f.To, err = queryTime(c, "to"); err != nil {
		return err
	}
	limit, _ := strconv.Atoi(c.QueryParam("limit"))
	entries, next, err := h.log.Entries(c.Request().Context(), f, limit, c.QueryParam("cursor"))
	if err != nil {
		return err
	}
	items := make([]api.AuditEntry, len(entries))
	for i, e := range entries {
		it := api.AuditEntry{Id: e.EntryID, OccurredAt: e.OccurredAt.UTC(), Action: e.Action, SubjectType: e.TargetType,
			SubjectId: e.TargetID, Reason: e.Reason, RequestId: e.RequestID}
		it.Actor.Kind = api.AuditEntryActorKind(e.ActorKind)
		it.Actor.UserId, it.Actor.DisplayName = e.ActorID, e.ActorName
		items[i] = it
	}
	var cursor *string
	if next != "" {
		cursor = &next
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items, "next_cursor": cursor})
}
