package servicetest

import (
	"context"
	"slices"
	"sort"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/payments/internal/repository"
)

func (r *Repository) staffPayout(p *payoutRow) repository.StaffPayout {
	out := repository.StaffPayout{Payout: p.Payout, ApprovedBy: p.approvedBy, SecondApprover: p.second, BankReference: p.bankReference, LedgerTxnID: p.ledger}
	for _, a := range r.payAccts {
		if a.ID == p.account {
			out.Account = a.PayoutAccount
		}
	}
	return out
}

func (r *Repository) PayoutQueue(_ context.Context, statuses []string, after *repository.PayoutCursor, limit int) ([]repository.StaffPayout, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []repository.StaffPayout
	for _, p := range r.payouts { // in request order
		if !slices.Contains(statuses, p.Status) {
			continue
		}
		if after != nil && !(p.RequestedAt.After(after.CreatedAt) || p.RequestedAt.Equal(after.CreatedAt) && p.ID.String() > after.ID.String()) {
			continue
		}
		if len(out) < limit {
			out = append(out, r.staffPayout(p))
		}
	}
	return out, nil
}

func (r *Repository) StaffPayout(_ context.Context, id uuid.UUID, _ bool) (repository.StaffPayout, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.payouts {
		if p.ID == id {
			return r.staffPayout(p), nil
		}
	}
	return repository.StaffPayout{}, repository.ErrNotFound
}

// ChangePayout keeps the database's two-person rule: the second approver differs from the first.
func (r *Repository) ChangePayout(_ context.Context, id uuid.UUID, c repository.PayoutChange) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.payouts {
		if p.ID != id {
			continue
		}
		if !slices.Contains(c.From, p.Status) {
			return repository.ErrStale
		}
		if c.Second != nil && p.approvedBy != nil && *c.Second == *p.approvedBy {
			panic("servicetest: payouts_two_person_chk")
		}
		p.Status = c.To
		if c.Approver != nil {
			p.approvedBy = c.Approver
		}
		if c.Second != nil {
			p.second = c.Second
		}
		if c.LedgerTxnID != nil {
			p.ledger = c.LedgerTxnID
		}
		if c.BankReference != nil {
			p.bankReference = c.BankReference
		}
		if c.FailureReason != nil {
			p.FailureReason = c.FailureReason
		}
		if c.To == "PAID" {
			now := r.Now()
			p.PaidAt = &now
		}
		return nil
	}
	return repository.ErrStale
}

func (r *Repository) PayoutAccountByID(_ context.Context, id uuid.UUID) (repository.PayoutAccount, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range r.payAccts {
		if a.ID == id {
			return a.PayoutAccount, nil
		}
	}
	return repository.PayoutAccount{}, repository.ErrNotFound
}

func (r *Repository) VerifyAccount(_ context.Context, id, _ uuid.UUID) (repository.PayoutAccount, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range r.payAccts {
		if a.ID == id {
			if a.Status != "PENDING_VERIFICATION" {
				return repository.PayoutAccount{}, repository.ErrStale
			}
			a.Status = "VERIFIED"
			return a.PayoutAccount, nil
		}
	}
	return repository.PayoutAccount{}, repository.ErrStale
}

func (r *Repository) LockBookingPayment(_ context.Context, bookingID uuid.UUID) (repository.Intent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, i := range r.intents {
		if i.Purpose == "BOOKING" && i.ReferenceID == bookingID && i.Status == "SUCCEEDED" {
			return i.Intent, nil
		}
	}
	return repository.Intent{}, repository.ErrNotFound
}

func (r *Repository) RefundByKey(_ context.Context, key string) (repository.Refund, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, f := range r.refunds {
		if f.IdempotencyKey == key {
			return f.Refund, nil
		}
	}
	return repository.Refund{}, repository.ErrNotFound
}

func (r *Repository) RefundedAmount(_ context.Context, intentID uuid.UUID) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var total int64
	for _, f := range r.refunds {
		if f.IntentID == intentID {
			total += f.Amount
		}
	}
	return total, nil
}

func (r *Repository) CreateRefund(_ context.Context, n repository.NewRefund) (repository.Refund, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var booking uuid.UUID
	for _, i := range r.intents {
		if i.ID == n.IntentID {
			booking = i.ReferenceID
		}
	}
	for _, f := range r.refunds {
		if f.IdempotencyKey == n.IdempotencyKey {
			return repository.Refund{}, repository.ErrDuplicate
		}
	}
	f := repository.Refund{ID: uuid.New(), IntentID: n.IntentID, Amount: n.Amount, IdempotencyKey: n.IdempotencyKey}
	r.refunds = append(r.refunds, refundRow{Refund: f, booking: booking})
	return f, nil
}

func (r *Repository) BookingRefunds(_ context.Context, bookingIDs []uuid.UUID) (map[uuid.UUID]int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[uuid.UUID]int64{}
	for _, f := range r.refunds {
		if slices.Contains(bookingIDs, f.booking) {
			out[f.booking] += f.Amount
		}
	}
	return out, nil
}

func ruleRow(c rule) repository.CommissionRuleRow {
	out := repository.CommissionRuleRow{ID: c.ID, ServiceType: c.service, Bps: c.Bps, From: c.from, Until: c.until}
	if c.vehicle != "" {
		v := c.vehicle
		out.VehicleType = &v
	}
	return out
}

func (r *Repository) CommissionRules(context.Context) ([]repository.CommissionRuleRow, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]repository.CommissionRuleRow, len(r.rules))
	for i, c := range r.rules {
		out[i] = ruleRow(c)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.ServiceType != b.ServiceType {
			return a.ServiceType < b.ServiceType
		}
		if (a.VehicleType == nil) != (b.VehicleType == nil) {
			return a.VehicleType == nil
		}
		return a.From.Before(b.From)
	})
	return out, nil
}

func vehicleKey(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func (r *Repository) LockOpenRule(_ context.Context, serviceType string, vehicleType *string) (repository.CommissionRuleRow, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var open *rule
	for i := range r.rules {
		c := &r.rules[i]
		// SetRule adds rules without ending the previous one; the latest open one counts.
		if c.service == serviceType && c.vehicle == vehicleKey(vehicleType) && c.until == nil && (open == nil || c.from.After(open.from)) {
			open = c
		}
	}
	if open == nil {
		return repository.CommissionRuleRow{}, repository.ErrNotFound
	}
	return ruleRow(*open), nil
}

func (r *Repository) EndRule(_ context.Context, id uuid.UUID, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.rules {
		if r.rules[i].ID == id {
			r.rules[i].until = &at
		}
	}
	return nil
}

// AddRule keeps the database's exclusion constraint: no overlapping open-ended rules.
func (r *Repository) AddRule(_ context.Context, serviceType string, vehicleType *string, bps int, from time.Time) (repository.CommissionRuleRow, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.rules {
		if c.service == serviceType && c.vehicle == vehicleKey(vehicleType) && (c.until == nil || c.until.After(from)) && c.from.After(from) {
			return repository.CommissionRuleRow{}, repository.ErrOverlap
		}
	}
	c := rule{Rule: repository.Rule{ID: uuid.New(), Bps: bps}, service: serviceType, vehicle: vehicleKey(vehicleType), from: from}
	r.rules = append(r.rules, c)
	return ruleRow(c), nil
}
