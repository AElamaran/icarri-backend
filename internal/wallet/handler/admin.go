package handler

import (
	"context"
	"net/http"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	pb "github.com/icarri/icarri-backend/internal/platform/rpc/paymentsv1"
	"github.com/icarri/icarri-backend/internal/wallet/service"
)

// registerAdmin adds the finance routes; they need the payout.approve permission.
func (h *Handler) registerAdmin(g httpx.Groups) {
	finance := g.Can("payout.approve")
	g.Admin.GET("/payouts", h.payoutQueue, finance)
	g.Admin.POST("/payouts/:payoutId/approve", h.payoutAction(h.svc.ApprovePayout), finance)
	g.Admin.POST("/payouts/:payoutId/mark-sent", h.payoutAction(h.svc.MarkPayoutSent), finance)
	g.Admin.POST("/payouts/:payoutId/mark-paid", h.markPaid, finance)
	g.Admin.POST("/payouts/:payoutId/mark-failed", h.markFailed, finance)
	g.Admin.POST("/payout-accounts/:accountId/verify", h.verifyAccount, finance)
	g.Admin.GET("/commission-rules", h.commissionRules, finance)
	g.Admin.POST("/commission-rules", h.scheduleRule, finance)
}

func pathID(c echo.Context, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(c.Param(name))
	if err != nil {
		return uuid.Nil, problem.NotFound()
	}
	return id, nil
}

func adminPayout(p service.AdminPayout) api.AdminPayout {
	base := payout(p.Payout)
	needs := p.NeedsSecondApprover
	return api.AdminPayout{
		Id: base.Id, PayoutRef: base.PayoutRef, Kind: api.AdminPayoutKind(base.Kind), Amount: base.Amount,
		Status: api.AdminPayoutStatus(base.Status), RequestedAt: base.RequestedAt, PaidAt: base.PaidAt, FailureReason: base.FailureReason,
		DriverUserId: parseID(p.DriverUserId), DriverName: p.DriverName, Account: payoutAccount(p.Account),
		ApprovedByName: p.ApprovedByName, SecondApproverName: p.SecondApproverName, NeedsSecondApprover: &needs,
		BankReference: p.BankReference,
	}
}

func (h *Handler) payoutQueue(c echo.Context) error {
	limit, cursor := page(c)
	items, next, err := h.svc.PayoutQueue(c.Request().Context(), c.QueryParam("status"), limit, cursor)
	if err != nil {
		return err
	}
	out := make([]api.AdminPayout, len(items))
	for i, p := range items {
		out[i] = adminPayout(p)
	}
	return c.JSON(http.StatusOK, map[string]any{"items": out, "next_cursor": nextCursor(next)})
}

func (h *Handler) payoutAction(do func(ctx context.Context, id uuid.UUID) (service.AdminPayout, error)) echo.HandlerFunc {
	return func(c echo.Context) error {
		id, err := pathID(c, "payoutId")
		if err != nil {
			return err
		}
		p, err := do(c.Request().Context(), id)
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, adminPayout(p))
	}
}

func (h *Handler) markPaid(c echo.Context) error {
	id, err := pathID(c, "payoutId")
	if err != nil {
		return err
	}
	var in api.MarkPaidInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	p, err := h.svc.MarkPayoutPaid(c.Request().Context(), id, in.BankReference)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, adminPayout(p))
}

func (h *Handler) markFailed(c echo.Context) error {
	id, err := pathID(c, "payoutId")
	if err != nil {
		return err
	}
	var in api.ReasonInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	p, err := h.svc.MarkPayoutFailed(c.Request().Context(), id, in.Reason)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, adminPayout(p))
}

func (h *Handler) verifyAccount(c echo.Context) error {
	id, err := pathID(c, "accountId")
	if err != nil {
		return err
	}
	a, err := h.svc.VerifyPayoutAccount(c.Request().Context(), id)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, payoutAccount(a))
}

func commissionRule(r *pb.CommissionRule) api.CommissionRule {
	out := api.CommissionRule{
		Id: parseID(r.Id), ServiceType: api.CommissionRuleServiceType(enum(r.ServiceType, "SERVICE_TYPE_")),
		RateBps: int(r.RateBps), EffectiveFrom: r.EffectiveFrom.AsTime(),
	}
	if r.VehicleTypeCode != "" {
		v := api.VehicleTypeCode(r.VehicleTypeCode)
		out.VehicleType = &v
	}
	if r.EffectiveUntil != nil {
		until := r.EffectiveUntil.AsTime()
		out.EffectiveUntil = &until
	}
	return out
}

func (h *Handler) commissionRules(c echo.Context) error {
	rules, err := h.svc.CommissionRules(c.Request().Context())
	if err != nil {
		return err
	}
	out := make([]api.CommissionRule, len(rules))
	for i, r := range rules {
		out[i] = commissionRule(r)
	}
	return c.JSON(http.StatusOK, map[string]any{"items": out})
}

func (h *Handler) scheduleRule(c echo.Context) error {
	var in api.CommissionRuleInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	n := service.NewRule{ServiceType: string(in.ServiceType), Bps: in.RateBps, From: timestamppb.New(in.EffectiveFrom)}
	if in.VehicleType != nil {
		n.VehicleType = string(*in.VehicleType)
	}
	r, err := h.svc.ScheduleCommissionRule(c.Request().Context(), n)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, commissionRule(r))
}
