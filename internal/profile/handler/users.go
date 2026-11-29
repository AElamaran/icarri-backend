package handler

import (
	"context"
	"net/http"
	"strconv"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/profile/service"
)

// registerUsers adds the staff user routes; they need the user.suspend permission.
func (h *Admin) registerUsers(g httpx.Groups) {
	can := g.Can("user.suspend")
	g.Admin.GET("/users", h.users, can)
	g.Admin.GET("/users/:userId", h.user, can)
	g.Admin.POST("/users/:userId/suspend", h.userDecision(h.svc.SuspendUser), can)
	g.Admin.POST("/users/:userId/reactivate", h.userDecision(h.svc.ReactivateUser), can)
}

func userSummaryAPI(u service.UserSummary) api.AdminUserSummary {
	out := api.AdminUserSummary{
		UserId: u.UserID, FullName: u.FullName, PhoneHint: u.Account.PhoneHint, Status: api.AdminUserSummaryStatus(u.Account.Status),
		CreatedAt: u.Account.CreatedAt.UTC(), Roles: make([]api.AdminUserSummaryRoles, len(u.Account.Roles)),
	}
	for i, r := range u.Account.Roles {
		out.Roles[i] = api.AdminUserSummaryRoles(r)
	}
	return out
}

func userAPI(u service.UserDetail) api.AdminUser {
	out := api.AdminUser{
		UserId: u.UserID, FullName: u.FullName, PhoneHint: u.Account.PhoneHint, Status: api.AdminUserStatus(u.Account.Status),
		CreatedAt: u.Account.CreatedAt.UTC(), Roles: make([]api.AdminUserRoles, len(u.Account.Roles)),
		EmailHint: u.Account.EmailHint, SuspendedReason: u.Account.SuspendedReason, LastLoginAt: utc(u.Account.LastLoginAt),
		CompletedBookingCount: u.Facts.CompletedCount, CancelledBookingCount: u.Facts.CancelledCount, NoShowCount: u.Facts.NoShowCount,
		CashPaymentAllowed: u.Facts.CashAllowed,
	}
	for i, r := range u.Account.Roles {
		out.Roles[i] = api.AdminUserRoles(r)
	}
	if u.Facts.DriverStatus != nil {
		s := api.AdminUserDriverStatus(*u.Facts.DriverStatus)
		out.DriverStatus = &s
	}
	return out
}

func (h *Admin) users(c echo.Context) error {
	limit, _ := strconv.Atoi(c.QueryParam("limit"))
	users, next, err := h.svc.Users(c.Request().Context(), c.QueryParam("query"), limit, c.QueryParam("cursor"))
	if err != nil {
		return err
	}
	items := make([]api.AdminUserSummary, len(users))
	for i, u := range users {
		items[i] = userSummaryAPI(u)
	}
	var cursor *string
	if next != "" {
		cursor = &next
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items, "next_cursor": cursor})
}

func (h *Admin) user(c echo.Context) error {
	id, err := pathUUID(c, "userId")
	if err != nil {
		return err
	}
	u, err := h.svc.User(c.Request().Context(), id)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, userAPI(u))
}

func (h *Admin) userDecision(decide func(ctx context.Context, id uuid.UUID, reason string) (service.UserDetail, error)) echo.HandlerFunc {
	return func(c echo.Context) error {
		id, err := pathUUID(c, "userId")
		if err != nil {
			return err
		}
		var in api.ReasonInput
		if err := httpx.Decode(c, &in); err != nil {
			return err
		}
		u, err := decide(c.Request().Context(), id, in.Reason)
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, userAPI(u))
	}
}
