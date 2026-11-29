package handler

import (
	"context"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/icarri/icarri-backend/internal/payments/service"
	"github.com/icarri/icarri-backend/internal/platform/audit"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	pb "github.com/icarri/icarri-backend/internal/platform/rpc/paymentsv1"
)

func optID(p *uuid.UUID) *string {
	if p == nil {
		return nil
	}
	s := p.String()
	return &s
}

func staffPayout(p service.StaffPayout) *pb.StaffPayout {
	return &pb.StaffPayout{
		Payout: payout(p.Payout), DriverUserId: p.DriverID.String(), Account: payoutAccount(p.Account),
		ApprovedByUserId: optID(p.ApprovedBy), SecondApproverUserId: optID(p.SecondApprover),
		NeedsSecondApprover: p.NeedsSecond, BankReference: p.BankReference,
	}
}

// payoutIDs reads the payout and staff ids every payout action carries.
func payoutIDs(payoutID, staffID string) (uuid.UUID, uuid.UUID, error) {
	p, err := id("payout_id", payoutID)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	s, err := id("staff_user_id", staffID)
	return p, s, err
}

func (h *RPC) ListPayoutQueue(ctx context.Context, req *connect.Request[pb.ListPayoutQueueRequest]) (*connect.Response[pb.ListPayoutQueueResponse], error) {
	status := ""
	if req.Msg.Status != pb.PayoutStatus_PAYOUT_STATUS_UNSPECIFIED {
		status = name(req.Msg.Status, "PAYOUT_STATUS_")
	}
	items, next, err := h.svc.PayoutQueue(ctx, status, int(req.Msg.Limit), req.Msg.Cursor)
	if err != nil {
		return nil, h.fail(ctx, "ListPayoutQueue", err)
	}
	out := &pb.ListPayoutQueueResponse{NextCursor: next, Items: make([]*pb.StaffPayout, len(items))}
	for i, p := range items {
		out.Items[i] = staffPayout(p)
	}
	return connect.NewResponse(out), nil
}

func (h *RPC) ApprovePayout(ctx context.Context, req *connect.Request[pb.ApprovePayoutRequest]) (*connect.Response[pb.ApprovePayoutResponse], error) {
	p, s, err := payoutIDs(req.Msg.PayoutId, req.Msg.StaffUserId)
	if err != nil {
		return nil, h.fail(ctx, "ApprovePayout", err)
	}
	out, err := h.svc.ApprovePayout(ctx, p, s)
	if err != nil {
		return nil, h.fail(ctx, "ApprovePayout", err)
	}
	return connect.NewResponse(&pb.ApprovePayoutResponse{Payout: staffPayout(out)}), nil
}

func (h *RPC) MarkPayoutSent(ctx context.Context, req *connect.Request[pb.MarkPayoutSentRequest]) (*connect.Response[pb.MarkPayoutSentResponse], error) {
	p, s, err := payoutIDs(req.Msg.PayoutId, req.Msg.StaffUserId)
	if err != nil {
		return nil, h.fail(ctx, "MarkPayoutSent", err)
	}
	out, err := h.svc.MarkPayoutSent(ctx, p, s)
	if err != nil {
		return nil, h.fail(ctx, "MarkPayoutSent", err)
	}
	return connect.NewResponse(&pb.MarkPayoutSentResponse{Payout: staffPayout(out)}), nil
}

func (h *RPC) MarkPayoutPaid(ctx context.Context, req *connect.Request[pb.MarkPayoutPaidRequest]) (*connect.Response[pb.MarkPayoutPaidResponse], error) {
	p, s, err := payoutIDs(req.Msg.PayoutId, req.Msg.StaffUserId)
	if err != nil {
		return nil, h.fail(ctx, "MarkPayoutPaid", err)
	}
	out, err := h.svc.MarkPayoutPaid(ctx, p, s, req.Msg.BankReference)
	if err != nil {
		return nil, h.fail(ctx, "MarkPayoutPaid", err)
	}
	return connect.NewResponse(&pb.MarkPayoutPaidResponse{Payout: staffPayout(out)}), nil
}

func (h *RPC) MarkPayoutFailed(ctx context.Context, req *connect.Request[pb.MarkPayoutFailedRequest]) (*connect.Response[pb.MarkPayoutFailedResponse], error) {
	p, s, err := payoutIDs(req.Msg.PayoutId, req.Msg.StaffUserId)
	if err != nil {
		return nil, h.fail(ctx, "MarkPayoutFailed", err)
	}
	out, err := h.svc.MarkPayoutFailed(ctx, p, s, req.Msg.Reason)
	if err != nil {
		return nil, h.fail(ctx, "MarkPayoutFailed", err)
	}
	return connect.NewResponse(&pb.MarkPayoutFailedResponse{Payout: staffPayout(out)}), nil
}

func (h *RPC) VerifyPayoutAccount(ctx context.Context, req *connect.Request[pb.VerifyPayoutAccountRequest]) (*connect.Response[pb.VerifyPayoutAccountResponse], error) {
	account, err := id("account_id", req.Msg.AccountId)
	if err != nil {
		return nil, h.fail(ctx, "VerifyPayoutAccount", err)
	}
	staff, err := id("staff_user_id", req.Msg.StaffUserId)
	if err != nil {
		return nil, h.fail(ctx, "VerifyPayoutAccount", err)
	}
	a, err := h.svc.VerifyPayoutAccount(ctx, account, staff)
	if err != nil {
		return nil, h.fail(ctx, "VerifyPayoutAccount", err)
	}
	return connect.NewResponse(&pb.VerifyPayoutAccountResponse{Account: payoutAccount(a)}), nil
}

func (h *RPC) RefundBooking(ctx context.Context, req *connect.Request[pb.RefundBookingRequest]) (*connect.Response[pb.RefundBookingResponse], error) {
	booking, err := id("booking_id", req.Msg.BookingId)
	var staff uuid.UUID
	if err == nil {
		staff, err = id("staff_user_id", req.Msg.StaffUserId)
	}
	if err == nil {
		err = requireKey(req.Msg.IdempotencyKey)
	}
	if err != nil {
		return nil, h.fail(ctx, "RefundBooking", err)
	}
	r, err := h.svc.RefundBooking(ctx, booking, fromMoney(req.Msg.Amount), req.Msg.Reason, staff, req.Msg.IdempotencyKey)
	if err != nil {
		return nil, h.fail(ctx, "RefundBooking", err)
	}
	out := &pb.RefundBookingResponse{RefundId: r.ID.String(), Refunded: money(r.Refunded)}
	if r.WalletBalance.Currency != "" {
		out.WalletBalance = money(r.WalletBalance)
	}
	return connect.NewResponse(out), nil
}

func (h *RPC) GetBookingRefunds(ctx context.Context, req *connect.Request[pb.GetBookingRefundsRequest]) (*connect.Response[pb.GetBookingRefundsResponse], error) {
	ids := make([]uuid.UUID, len(req.Msg.BookingIds))
	for i, s := range req.Msg.BookingIds {
		var err error
		if ids[i], err = id("booking_ids", s); err != nil {
			return nil, h.fail(ctx, "GetBookingRefunds", err)
		}
	}
	refunds, err := h.svc.BookingRefunds(ctx, ids)
	if err != nil {
		return nil, h.fail(ctx, "GetBookingRefunds", err)
	}
	out := &pb.GetBookingRefundsResponse{Refunded: make(map[string]*pb.Money, len(refunds))}
	for booking, m := range refunds {
		out.Refunded[booking.String()] = money(m)
	}
	return connect.NewResponse(out), nil
}

func commissionRule(r service.CommissionRule) *pb.CommissionRule {
	out := &pb.CommissionRule{
		Id: r.ID.String(), ServiceType: pb.ServiceType(pb.ServiceType_value["SERVICE_TYPE_"+r.ServiceType]),
		RateBps: int32(r.Bps), EffectiveFrom: timestamppb.New(r.From), EffectiveUntil: ts(r.Until),
	}
	if r.VehicleType != nil {
		out.VehicleTypeCode = *r.VehicleType
	}
	return out
}

func (h *RPC) ListCommissionRules(ctx context.Context, _ *connect.Request[pb.ListCommissionRulesRequest]) (*connect.Response[pb.ListCommissionRulesResponse], error) {
	rules, err := h.svc.CommissionRules(ctx)
	if err != nil {
		return nil, h.fail(ctx, "ListCommissionRules", err)
	}
	out := &pb.ListCommissionRulesResponse{Items: make([]*pb.CommissionRule, len(rules))}
	for i, r := range rules {
		out.Items[i] = commissionRule(r)
	}
	return connect.NewResponse(out), nil
}

func (h *RPC) ScheduleCommissionRule(ctx context.Context, req *connect.Request[pb.ScheduleCommissionRuleRequest]) (*connect.Response[pb.ScheduleCommissionRuleResponse], error) {
	staff, err := id("staff_user_id", req.Msg.StaffUserId)
	if err != nil {
		return nil, h.fail(ctx, "ScheduleCommissionRule", err)
	}
	if req.Msg.EffectiveFrom == nil {
		return nil, h.fail(ctx, "ScheduleCommissionRule", problem.Validation(problem.FieldError{Field: "effective_from", Code: "required", Message: "Required."}))
	}
	var vehicle *string
	if v := req.Msg.VehicleTypeCode; v != "" {
		vehicle = &v
	}
	from := req.Msg.EffectiveFrom.AsTime().Truncate(time.Second)
	r, err := h.svc.ScheduleCommissionRule(ctx, name(req.Msg.ServiceType, "SERVICE_TYPE_"), vehicle, int(req.Msg.RateBps), from, staff)
	if err != nil {
		return nil, h.fail(ctx, "ScheduleCommissionRule", err)
	}
	return connect.NewResponse(&pb.ScheduleCommissionRuleResponse{Rule: commissionRule(r)}), nil
}

func optText(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (h *RPC) ListAuditLog(ctx context.Context, req *connect.Request[pb.ListAuditLogRequest]) (*connect.Response[pb.ListAuditLogResponse], error) {
	m := req.Msg
	f := audit.Filter{Action: optText(m.Action), TargetType: optText(m.TargetType), TargetID: optText(m.TargetId)}
	if m.ActorUserId != "" {
		actor, err := id("actor_user_id", m.ActorUserId)
		if err != nil {
			return nil, h.fail(ctx, "ListAuditLog", err)
		}
		f.ActorID = &actor
	}
	if m.From != nil {
		t := m.From.AsTime()
		f.From = &t
	}
	if m.To != nil {
		t := m.To.AsTime()
		f.To = &t
	}
	var before *audit.Cursor
	if m.Before != nil {
		before = &audit.Cursor{At: m.Before.AsTime(), ID: m.BeforeId, AtInclusive: m.BeforeInclusive}
	}
	entries, err := h.svc.AuditLog(ctx, f, before, int(m.Limit))
	if err != nil {
		return nil, h.fail(ctx, "ListAuditLog", err)
	}
	out := &pb.ListAuditLogResponse{Items: make([]*pb.AuditEntry, len(entries))}
	for i, e := range entries {
		out.Items[i] = &pb.AuditEntry{
			Id: e.ID, OccurredAt: timestamppb.New(e.OccurredAt), ActorKind: e.ActorKind, Action: e.Action,
			TargetType: e.TargetType, TargetId: e.TargetID, Reason: e.Reason, RequestId: e.RequestID,
		}
		if e.ActorID != nil {
			out.Items[i].ActorUserId = e.ActorID.String()
		}
	}
	return connect.NewResponse(out), nil
}
