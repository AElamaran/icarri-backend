package service

import (
	"context"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/icarri/icarri-backend/internal/platform/audit"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
	pb "github.com/icarri/icarri-backend/internal/platform/rpc/paymentsv1"
)

// Names gives people's full names (the profile module): drivers and approvers on payouts.
type Names interface {
	FullName(ctx context.Context, userID uuid.UUID) (string, error)
}

// AdminPayout is a payout with the names finance sees.
type AdminPayout struct {
	*pb.StaffPayout
	DriverName         string
	ApprovedByName     *string
	SecondApproverName *string
}

func staff(ctx context.Context) (uuid.UUID, error) {
	p, ok := reqctx.PrincipalFrom(ctx)
	if !ok {
		return uuid.Nil, problem.Unauthenticated()
	}
	return p.UserID, nil
}

// named adds names; cache keeps one lookup per person across a page.
func (s *Service) named(ctx context.Context, p *pb.StaffPayout, cache map[string]string) (AdminPayout, error) {
	name := func(id string) (string, error) {
		if n, ok := cache[id]; ok {
			return n, nil
		}
		uid, err := uuid.Parse(id)
		if err != nil {
			return "", nil
		}
		n, err := s.names.FullName(ctx, uid)
		cache[id] = n
		return n, err
	}
	out := AdminPayout{StaffPayout: p}
	var err error
	if out.DriverName, err = name(p.DriverUserId); err != nil {
		return AdminPayout{}, err
	}
	for _, f := range []struct {
		id  *string
		dst **string
	}{{p.ApprovedByUserId, &out.ApprovedByName}, {p.SecondApproverUserId, &out.SecondApproverName}} {
		if f.id == nil {
			continue
		}
		n, err := name(*f.id)
		if err != nil {
			return AdminPayout{}, err
		}
		*f.dst = &n
	}
	return out, nil
}

// PayoutQueue lists payouts for finance, oldest first: in the status, or waiting for approval.
func (s *Service) PayoutQueue(ctx context.Context, status string, limit int, cursor string) ([]AdminPayout, string, error) {
	req := &pb.ListPayoutQueueRequest{Limit: int32(limit), Cursor: cursor}
	if status != "" {
		req.Status = pb.PayoutStatus(pb.PayoutStatus_value["PAYOUT_STATUS_"+status])
	}
	res, err := call(ctx, s.payments.ListPayoutQueue, req)
	if err != nil {
		return nil, "", err
	}
	cache := map[string]string{}
	out := make([]AdminPayout, len(res.Items))
	for i, p := range res.Items {
		if out[i], err = s.named(ctx, p, cache); err != nil {
			return nil, "", err
		}
	}
	return out, res.NextCursor, nil
}

// payoutAction runs a payout action as the signed-in staff member.
func (s *Service) payoutAction(ctx context.Context, do func(staff string) (*pb.StaffPayout, error)) (AdminPayout, error) {
	me, err := staff(ctx)
	if err != nil {
		return AdminPayout{}, err
	}
	p, err := do(me.String())
	if err != nil {
		return AdminPayout{}, err
	}
	return s.named(ctx, p, map[string]string{})
}

// ApprovePayout approves a payout (two different approvers above Rs. 50,000, ADM-08).
func (s *Service) ApprovePayout(ctx context.Context, id uuid.UUID) (AdminPayout, error) {
	return s.payoutAction(ctx, func(me string) (*pb.StaffPayout, error) {
		res, err := call(ctx, s.payments.ApprovePayout, &pb.ApprovePayoutRequest{PayoutId: id.String(), StaffUserId: me})
		if err != nil {
			return nil, err
		}
		return res.Payout, nil
	})
}

// MarkPayoutSent records that the bank transfer was initiated.
func (s *Service) MarkPayoutSent(ctx context.Context, id uuid.UUID) (AdminPayout, error) {
	return s.payoutAction(ctx, func(me string) (*pb.StaffPayout, error) {
		res, err := call(ctx, s.payments.MarkPayoutSent, &pb.MarkPayoutSentRequest{PayoutId: id.String(), StaffUserId: me})
		if err != nil {
			return nil, err
		}
		return res.Payout, nil
	})
}

// MarkPayoutPaid records the bank's confirmation.
func (s *Service) MarkPayoutPaid(ctx context.Context, id uuid.UUID, bankReference string) (AdminPayout, error) {
	return s.payoutAction(ctx, func(me string) (*pb.StaffPayout, error) {
		res, err := call(ctx, s.payments.MarkPayoutPaid, &pb.MarkPayoutPaidRequest{PayoutId: id.String(), StaffUserId: me, BankReference: bankReference})
		if err != nil {
			return nil, err
		}
		return res.Payout, nil
	})
}

// MarkPayoutFailed records a failed transfer; the amount returns to the driver's earnings.
func (s *Service) MarkPayoutFailed(ctx context.Context, id uuid.UUID, reason string) (AdminPayout, error) {
	return s.payoutAction(ctx, func(me string) (*pb.StaffPayout, error) {
		res, err := call(ctx, s.payments.MarkPayoutFailed, &pb.MarkPayoutFailedRequest{PayoutId: id.String(), StaffUserId: me, Reason: reason})
		if err != nil {
			return nil, err
		}
		return res.Payout, nil
	})
}

// VerifyPayoutAccount marks a driver's bank account as verified.
func (s *Service) VerifyPayoutAccount(ctx context.Context, accountID uuid.UUID) (*pb.PayoutAccount, error) {
	me, err := staff(ctx)
	if err != nil {
		return nil, err
	}
	res, err := call(ctx, s.payments.VerifyPayoutAccount, &pb.VerifyPayoutAccountRequest{AccountId: accountID.String(), StaffUserId: me.String()})
	if err != nil {
		return nil, err
	}
	return res.Account, nil
}

// CommissionRules lists the commission rates, past, current and scheduled.
func (s *Service) CommissionRules(ctx context.Context) ([]*pb.CommissionRule, error) {
	res, err := call(ctx, s.payments.ListCommissionRules, &pb.ListCommissionRulesRequest{})
	if err != nil {
		return nil, err
	}
	return res.Items, nil
}

// NewRule is a commission rate to schedule.
type NewRule struct {
	ServiceType string
	VehicleType string // empty: every vehicle type
	Bps         int
	From        *timestamppb.Timestamp
}

// ScheduleCommissionRule schedules a rate from a future time.
func (s *Service) ScheduleCommissionRule(ctx context.Context, n NewRule) (*pb.CommissionRule, error) {
	me, err := staff(ctx)
	if err != nil {
		return nil, err
	}
	res, err := call(ctx, s.payments.ScheduleCommissionRule, &pb.ScheduleCommissionRuleRequest{
		ServiceType: pb.ServiceType(pb.ServiceType_value["SERVICE_TYPE_"+n.ServiceType]), VehicleTypeCode: n.VehicleType,
		RateBps: int32(n.Bps), EffectiveFrom: n.From, StaffUserId: me.String(),
	})
	if err != nil {
		return nil, err
	}
	return res.Rule, nil
}

// AuditEntries reads the Payments service's audit entries, newest first.
func (s *Service) AuditEntries(ctx context.Context, f audit.Filter, before *audit.Cursor, limit int) ([]audit.Stored, error) {
	req := &pb.ListAuditLogRequest{Limit: int32(limit)}
	if f.ActorID != nil {
		req.ActorUserId = f.ActorID.String()
	}
	if f.Action != nil {
		req.Action = *f.Action
	}
	if f.TargetType != nil {
		req.TargetType = *f.TargetType
	}
	if f.TargetID != nil {
		req.TargetId = *f.TargetID
	}
	if f.From != nil {
		req.From = timestamppb.New(*f.From)
	}
	if f.To != nil {
		req.To = timestamppb.New(*f.To)
	}
	if before != nil {
		req.Before, req.BeforeId, req.BeforeInclusive = timestamppb.New(before.At), before.ID, before.AtInclusive
	}
	res, err := call(ctx, s.payments.ListAuditLog, req)
	if err != nil {
		return nil, err
	}
	out := make([]audit.Stored, len(res.Items))
	for i, e := range res.Items {
		out[i] = audit.Stored{ID: e.Id, OccurredAt: e.OccurredAt.AsTime(), ActorKind: e.ActorKind, Action: e.Action,
			TargetType: e.TargetType, TargetID: e.TargetId, Reason: e.Reason, RequestID: e.RequestId}
		if id, err := uuid.Parse(e.ActorUserId); err == nil {
			out[i].ActorID = &id
		}
	}
	return out, nil
}

// DeletionBlocker says why the account can't be deleted yet: commission owed on cash rides.
// "" when nothing is owed.
func (s *Service) DeletionBlocker(ctx context.Context, userID uuid.UUID) (string, error) {
	e, err := s.Earnings(ctx, userID, "")
	if err != nil {
		return "", err
	}
	if e.GetCashCommissionOwed().GetAmountCents() > 0 {
		return "You owe commission on cash rides. Contact support to settle it first.", nil
	}
	return "", nil
}
