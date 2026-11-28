// Package handler is the identity module's HTTP layer: /v1/auth/* for users and /v1/admin/auth/*
// plus /v1/admin/me for staff. It decodes requests into the contract's types, calls the service
// and encodes responses; it holds no business rules and no SQL.
package handler

import (
	"context"
	"net/http"
	"slices"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/internal/identity/service"
	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// MeFunc builds the signed-in user's profile (the profile module provides it).
type MeFunc func(ctx context.Context, userID uuid.UUID) (api.Me, error)

// Handler serves the identity endpoints.
type Handler struct {
	svc *service.Service
	me  func() MeFunc // looked up per request, because the profile module is wired after this one
}

// New returns the handler.
func New(svc *service.Service, me func() MeFunc) *Handler { return &Handler{svc: svc, me: me} }

// Register adds the routes to their endpoint groups.
func (h *Handler) Register(g httpx.Groups) {
	g.Auth.POST("/otp/request", h.requestCode)
	g.Auth.POST("/otp/verify", h.verify)
	g.Auth.POST("/token/refresh", h.refresh(reqctx.AudienceApp))
	g.Auth.POST("/logout", h.logout, g.User)

	g.AdminAuth.POST("/otp/request", h.requestCode)
	g.AdminAuth.POST("/otp/verify", h.staffVerify)
	g.AdminAuth.POST("/token/refresh", h.refresh(reqctx.AudienceAdmin))
	g.AdminAuth.POST("/logout", h.logout, g.Staff)
	g.Admin.GET("/me", h.staffMe)
}

func (h *Handler) requestCode(c echo.Context) error {
	var in api.OtpRequestInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	r, err := h.svc.RequestCode(c.Request().Context(), in.Phone, c.RealIP())
	if err != nil {
		return err
	}
	return c.JSON(http.StatusAccepted, api.OtpRequestResult{
		Delivery:           api.OtpRequestResultDelivery(r.Delivery),
		ExpiresInSeconds:   int(r.ExpiresIn.Seconds()),
		ResendAfterSeconds: int(r.ResendAfter.Seconds()),
	})
}

func (h *Handler) verify(c echo.Context) error {
	ctx := c.Request().Context()
	var in api.OtpVerifyInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	role := reqctx.RoleCustomer
	if in.Role != nil {
		role = string(*in.Role)
	}
	var accepted []service.Acceptance
	if in.AcceptedLegal != nil {
		for _, a := range *in.AcceptedLegal {
			accepted = append(accepted, service.Acceptance{DocType: string(a.DocumentType), Version: a.Version})
		}
	}
	s, err := h.svc.SignIn(ctx, service.SignIn{
		Phone: in.Phone, Code: in.Code, Role: role, Accepted: accepted, Audience: reqctx.AudienceApp,
		IP: c.RealIP(), UserAgent: c.Request().UserAgent(),
		Device: &service.Device{
			InstallID: in.Device.InstallId, Client: string(in.Device.Client), Platform: string(in.Device.Platform),
			AppVersion: in.Device.AppVersion, OSVersion: in.Device.OsVersion, Model: in.Device.DeviceModel,
		},
	})
	if err != nil {
		return err
	}
	me, err := h.me()(ctx, s.UserID)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, api.AuthSession{
		TokenType:   api.AuthSessionTokenType("Bearer"),
		AccessToken: s.AccessToken, AccessTokenExpiresIn: int(s.AccessTTL.Seconds()),
		RefreshToken: s.RefreshToken, RefreshTokenExpiresIn: int(s.RefreshTTL.Seconds()),
		IsNewUser: s.IsNewUser, Me: me,
	})
}

func (h *Handler) refresh(aud reqctx.Audience) echo.HandlerFunc {
	return func(c echo.Context) error {
		var in api.TokenRefreshInput
		if err := httpx.Decode(c, &in); err != nil {
			return err
		}
		s, err := h.svc.Refresh(c.Request().Context(), in.RefreshToken, aud)
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, api.AuthTokens{
			TokenType:   api.AuthTokensTokenType("Bearer"),
			AccessToken: s.AccessToken, AccessTokenExpiresIn: int(s.AccessTTL.Seconds()),
			RefreshToken: s.RefreshToken, RefreshTokenExpiresIn: int(s.RefreshTTL.Seconds()),
		})
	}
}

func (h *Handler) logout(c echo.Context) error {
	p, ok := reqctx.PrincipalFrom(c.Request().Context())
	if !ok {
		return problem.Unauthenticated()
	}
	if err := h.svc.Logout(c.Request().Context(), p.SessionID); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

func (h *Handler) staffVerify(c echo.Context) error {
	ctx := c.Request().Context()
	var in api.StaffOtpVerifyInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	s, err := h.svc.SignIn(ctx, service.SignIn{
		Phone: in.Phone, Code: in.Code, Audience: reqctx.AudienceAdmin, IP: c.RealIP(), UserAgent: c.Request().UserAgent(),
	})
	if err != nil {
		return err
	}
	staff, err := h.staffProfile(ctx, s.UserID)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, api.StaffSession{
		TokenType:   api.StaffSessionTokenType("Bearer"),
		AccessToken: s.AccessToken, AccessTokenExpiresIn: int(s.AccessTTL.Seconds()),
		RefreshToken: s.RefreshToken, RefreshTokenExpiresIn: int(s.RefreshTTL.Seconds()),
		Staff: staff,
	})
}

func (h *Handler) staffMe(c echo.Context) error {
	p, ok := reqctx.PrincipalFrom(c.Request().Context())
	if !ok {
		return problem.Unauthenticated()
	}
	staff, err := h.staffProfile(c.Request().Context(), p.UserID)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, staff)
}

var staffRoles = []string{reqctx.RoleSupport, reqctx.RoleFinance, reqctx.RoleAdmin, reqctx.RoleSuperAdmin}

func (h *Handler) staffProfile(ctx context.Context, userID uuid.UUID) (api.StaffMe, error) {
	acc, err := h.svc.Account(ctx, userID)
	if err != nil {
		return api.StaffMe{}, err
	}
	perms, err := h.svc.Permissions(ctx, userID)
	if err != nil {
		return api.StaffMe{}, err
	}
	me, err := h.me()(ctx, userID)
	if err != nil {
		return api.StaffMe{}, err
	}
	roles := []api.StaffMeRoles{}
	for _, r := range acc.Roles {
		if slices.Contains(staffRoles, r) {
			roles = append(roles, api.StaffMeRoles(r))
		}
	}
	if perms == nil {
		perms = []string{}
	}
	return api.StaffMe{Id: userID, DisplayName: me.DisplayName, Roles: roles, Permissions: perms}, nil
}
