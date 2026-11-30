// Package servicetest provides an in-memory Payments repository for tests. It keeps the
// database's money rules: entries move balances, accounts that may not go negative refuse an
// overdraft, an idempotency key posts once, and a booking has one live payment.
package servicetest

import (
	"bytes"
	"context"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/payments/internal/repository"
)

// Repository is an in-memory payments repository.
type Repository struct {
	mu       sync.Mutex
	accounts map[uuid.UUID]*account
	posted   map[string]bool // idempotency keys
	entries  []entry
	txns     map[uuid.UUID]repository.Posting
	intents  []*intentRow
	events   map[string]*string // provider/key → processing error
	rules    []rule
	settle   map[string]uuid.UUID
	weeks    map[uuid.UUID]*repository.Settlement
	earnings []earningRow
	payouts  []*payoutRow
	payAccts []*payAcct
	refunds  []refundRow
	Outbox   []Event
	Now      func() time.Time
}

type account struct {
	repository.Account
	owner         *uuid.UUID
	normal        string
	allowNegative bool
}

type entry struct {
	id      int64
	txn     uuid.UUID
	account uuid.UUID
	side    string
	amount  int64
	at      time.Time
}

type intentRow struct {
	repository.Intent
	ledger *uuid.UUID
}

type payAcct struct {
	repository.PayoutAccount
	driver uuid.UUID
}

type rule struct {
	repository.Rule
	service, vehicle string // vehicle "": every type
	from             time.Time
	until            *time.Time // nil: open-ended
}

type payoutRow struct {
	repository.Payout
	account       uuid.UUID
	approvedBy    *uuid.UUID
	second        *uuid.UUID
	bankReference *string
	ledger        *uuid.UUID
}

type refundRow struct {
	repository.Refund
	booking uuid.UUID
}

type earningRow struct {
	repository.Earning
	driver uuid.UUID
}

// Event is an outbox event.
type Event struct {
	AggregateType string
	AggregateID   uuid.UUID
	Type          string
	Payload       any
}

// NewRepository returns a repository with the platform accounts the migrations seed and a 15%
// commission on every service, as the dev seed sets.
func NewRepository() *Repository {
	r := &Repository{
		accounts: map[uuid.UUID]*account{}, posted: map[string]bool{}, txns: map[uuid.UUID]repository.Posting{},
		events: map[string]*string{}, settle: map[string]uuid.UUID{}, Now: time.Now,
	}
	for typ, side := range map[string]string{
		"BOOKING_ESCROW": "CREDIT", "PLATFORM_REVENUE": "CREDIT", "PLATFORM_BANK": "DEBIT", "PAYHERE_CLEARING": "DEBIT",
		"PAYOUT_CLEARING": "CREDIT", "PROVIDER_FEES": "DEBIT", "PROMO_EXPENSE": "DEBIT",
	} {
		id := uuid.New()
		r.accounts[id] = &account{Account: repository.Account{ID: id, Type: typ, Currency: "LKR", Status: "ACTIVE"},
			normal: side, allowNegative: typ != "BOOKING_ESCROW"}
	}
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, svc := range []string{"SEAT_BOOKING", "ON_DEMAND_RIDE", "PARCEL"} {
		r.rules = append(r.rules, rule{Rule: repository.Rule{ID: uuid.New(), Bps: 1500}, service: svc, from: from})
	}
	return r
}

// SetRule adds a commission rule from the given time (tests of other rates).
func (r *Repository) SetRule(service, vehicle string, bps int, from time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rules = append(r.rules, rule{Rule: repository.Rule{ID: uuid.New(), Bps: bps}, service: service, vehicle: vehicle, from: from})
}

func (r *Repository) find(typ string, owner *uuid.UUID, currency string) *account {
	for _, a := range r.accounts {
		if a.Type == typ && a.Currency == currency && ((owner == nil && a.owner == nil) || (owner != nil && a.owner != nil && *a.owner == *owner)) {
			return a
		}
	}
	return nil
}

func (r *Repository) UserAccount(_ context.Context, typ string, owner uuid.UUID, currency string) (repository.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if a := r.find(typ, &owner, currency); a != nil {
		return a.Account, nil
	}
	return repository.Account{}, repository.ErrNotFound
}

func (r *Repository) EnsureUserAccount(_ context.Context, typ string, owner uuid.UUID, currency string) (repository.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if a := r.find(typ, &owner, currency); a != nil {
		return a.Account, nil
	}
	id, o := uuid.New(), owner
	side := "CREDIT"
	if typ == repository.CashReceivable {
		side = "DEBIT"
	}
	a := &account{Account: repository.Account{ID: id, Type: typ, Currency: currency, Status: "ACTIVE"}, owner: &o, normal: side}
	r.accounts[id] = a
	return a.Account, nil
}

func (r *Repository) PlatformAccount(_ context.Context, typ, currency string) (repository.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if a := r.find(typ, nil, currency); a != nil {
		return a.Account, nil
	}
	return repository.Account{}, repository.ErrNotFound
}

// LockAccount is a no-op: the mutex already serialises everything.
func (r *Repository) LockAccount(context.Context, uuid.UUID) error { return nil }

// Freeze freezes an account, as staff would (tests).
func (r *Repository) Freeze(id uuid.UUID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.accounts[id].Status = "FROZEN"
}

func (r *Repository) Post(_ context.Context, p repository.Posting) (uuid.UUID, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.posted[p.IdempotencyKey] {
		return uuid.Nil, repository.ErrDuplicate
	}
	var debits, credits int64
	next := map[uuid.UUID]int64{}
	for _, e := range p.Entries {
		a := r.accounts[e.AccountID]
		if a == nil || e.Amount <= 0 || e.Currency != a.Currency {
			panic("servicetest: bad entry")
		}
		delta := e.Amount
		if e.Side != a.normal {
			delta = -delta
		}
		if _, ok := next[a.ID]; !ok {
			next[a.ID] = a.Balance
		}
		next[a.ID] += delta
		if next[a.ID] < 0 && !a.allowNegative {
			return uuid.Nil, repository.ErrInsufficientFunds
		}
		if e.Side == "DEBIT" {
			debits += e.Amount
		} else {
			credits += e.Amount
		}
	}
	if debits != credits || len(p.Entries) < 2 {
		panic("servicetest: unbalanced posting")
	}
	id := uuid.New()
	for _, e := range p.Entries {
		r.entries = append(r.entries, entry{id: int64(len(r.entries) + 1), txn: id, account: e.AccountID, side: e.Side, amount: e.Amount, at: r.Now()})
	}
	for acc, bal := range next {
		r.accounts[acc].Balance = bal
	}
	r.posted[p.IdempotencyKey], r.txns[id] = true, p
	return id, nil
}

func (r *Repository) WalletEntries(_ context.Context, accountID uuid.UUID, before int64, limit int) ([]repository.WalletEntry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a := r.accounts[accountID]
	var running int64
	var all []repository.WalletEntry
	for _, e := range r.entries {
		if e.account != accountID {
			continue
		}
		if e.side == a.normal {
			running += e.amount
		} else {
			running -= e.amount
		}
		t := r.txns[e.txn]
		all = append(all, repository.WalletEntry{EntryID: e.id, TxnID: e.txn, TxnType: t.Type, ReferenceType: t.ReferenceType,
			ReferenceID: t.ReferenceID, Side: e.side, Amount: e.amount, Currency: a.Currency, BalanceAfter: running, At: e.at})
	}
	var out []repository.WalletEntry
	for i := len(all) - 1; i >= 0 && len(out) < limit; i-- {
		if before == 0 || all[i].EntryID < before {
			out = append(out, all[i])
		}
	}
	return out, nil
}

func (r *Repository) Emit(_ context.Context, aggregateType string, id uuid.UUID, eventType string, payload any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Outbox = append(r.Outbox, Event{AggregateType: aggregateType, AggregateID: id, Type: eventType, Payload: payload})
	return nil
}

func live(status string) bool {
	return status == "CREATED" || status == "REQUIRES_ACTION" || status == "PROCESSING" || status == "SUCCEEDED"
}

func (r *Repository) CreateIntent(_ context.Context, n repository.NewIntent) (repository.Intent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, i := range r.intents {
		if i.PayerID == n.PayerID && i.IdempotencyKey == n.IdempotencyKey {
			return repository.Intent{}, repository.ErrDuplicate
		}
		if n.Purpose == "BOOKING" && i.Purpose == "BOOKING" && i.ReferenceID == n.ReferenceID && live(i.Status) {
			return repository.Intent{}, repository.ErrAlreadyPaid
		}
	}
	now := r.Now()
	in := repository.Intent{ID: uuid.New(), Ref: n.Ref, Purpose: n.Purpose, PayerID: n.PayerID, PayeeID: n.PayeeID,
		ReferenceType: n.ReferenceType, ReferenceID: n.ReferenceID, Amount: n.Amount, Currency: n.Currency, Method: n.Method,
		Status: n.Status, Provider: n.Provider, IdempotencyKey: n.IdempotencyKey, ExpiresAt: n.ExpiresAt, CreatedAt: now}
	if n.Status == "SUCCEEDED" {
		in.SucceededAt = &now
	}
	r.intents = append(r.intents, &intentRow{Intent: in, ledger: n.LedgerTxnID})
	return in, nil
}

func (r *Repository) findIntent(match func(*intentRow) bool) (repository.Intent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, i := range r.intents {
		if match(i) {
			return i.Intent, nil
		}
	}
	return repository.Intent{}, repository.ErrNotFound
}

func (r *Repository) IntentByKey(_ context.Context, payer uuid.UUID, key string) (repository.Intent, error) {
	return r.findIntent(func(i *intentRow) bool { return i.PayerID == payer && i.IdempotencyKey == key })
}

func (r *Repository) PayerIntent(_ context.Context, payer, id uuid.UUID) (repository.Intent, error) {
	return r.findIntent(func(i *intentRow) bool { return i.PayerID == payer && i.ID == id })
}

func (r *Repository) IntentByRef(_ context.Context, ref string) (repository.Intent, error) {
	return r.findIntent(func(i *intentRow) bool { return i.Ref == ref })
}

func (r *Repository) LockIntentByRef(_ context.Context, ref string) (repository.Intent, error) {
	return r.findIntent(func(i *intentRow) bool { return i.Ref == ref })
}

func (r *Repository) update(id uuid.UUID, f func(*intentRow)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, i := range r.intents {
		if i.ID == id {
			f(i)
		}
	}
}

func (r *Repository) SucceedIntent(_ context.Context, id, txn uuid.UUID, _ string) error {
	now := r.Now()
	r.update(id, func(i *intentRow) { i.Status, i.SucceededAt, i.ledger = "SUCCEEDED", &now, &txn })
	return nil
}

func (r *Repository) EndIntent(_ context.Context, id uuid.UUID, status, code, message string) error {
	r.update(id, func(i *intentRow) { i.Status, i.FailureCode, i.FailureMessage = status, &code, &message })
	return nil
}

func (r *Repository) RecordProviderEvent(_ context.Context, provider, key string, _ *uuid.UUID, _ bool, _ []byte) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := provider + "/" + key
	if _, seen := r.events[k]; seen {
		return false, nil
	}
	r.events[k] = nil
	return true, nil
}

func (r *Repository) ProviderEventProcessed(_ context.Context, provider, key string, processingError *string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events[provider+"/"+key] = processingError
	return nil
}

// EventError returns the processing error recorded for a provider notification (tests).
func (r *Repository) EventError(provider, key string) *string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.events[provider+"/"+key]
}

func (r *Repository) CommissionRule(_ context.Context, service, vehicle string, at time.Time) (repository.Rule, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var best *rule
	for i := range r.rules {
		c := &r.rules[i]
		if c.service != service || at.Before(c.from) || (c.until != nil && !at.Before(*c.until)) || (c.vehicle != "" && c.vehicle != vehicle) {
			continue
		}
		if best == nil || (c.vehicle != "" && best.vehicle == "") || (c.vehicle == best.vehicle && c.from.After(best.from)) {
			best = c
		}
	}
	if best == nil {
		return repository.Rule{}, repository.ErrNotFound
	}
	return best.Rule, nil
}

func (r *Repository) OpenSettlement(_ context.Context, driver uuid.UUID, start, _ time.Time) (uuid.UUID, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := driver.String() + start.Format(time.DateOnly)
	if id, ok := r.settle[k]; ok {
		return id, nil
	}
	id := uuid.New()
	r.settle[k] = id
	if r.weeks == nil {
		r.weeks = map[uuid.UUID]*repository.Settlement{}
	}
	r.weeks[id] = &repository.Settlement{ID: id, DriverID: driver, PeriodStart: start, PeriodEnd: start.AddDate(0, 0, 7), Status: "OPEN"}
	return id, nil
}

func (r *Repository) DueSettlements(_ context.Context, today time.Time, limit int) ([]repository.Settlement, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []repository.Settlement
	for _, s := range r.weeks {
		if s.Status == "OPEN" && !s.PeriodEnd.After(today) && len(out) < limit {
			out = append(out, *s)
		}
	}
	return out, nil
}

func (r *Repository) LockSettlement(_ context.Context, id uuid.UUID) (repository.Settlement, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.weeks[id]; ok {
		return *s, nil
	}
	return repository.Settlement{}, repository.ErrNotFound
}

func (r *Repository) SetSettlementStatus(_ context.Context, id uuid.UUID, status string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.weeks[id]; ok {
		s.Status = status
	}
	return nil
}

// EndWeeks moves every open settlement into the past, as if the week had ended (tests).
func (r *Repository) EndWeeks() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.weeks {
		if s.Status == "OPEN" {
			s.PeriodStart, s.PeriodEnd = s.PeriodStart.AddDate(0, 0, -7), s.PeriodEnd.AddDate(0, 0, -7)
		}
	}
}

// SettlementStatuses returns the driver's settlement statuses (tests).
func (r *Repository) SettlementStatuses(driver uuid.UUID) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, s := range r.weeks {
		if s.DriverID == driver {
			out = append(out, s.Status)
		}
	}
	return out
}

func (r *Repository) AddEarning(_ context.Context, n repository.NewEarning) (repository.Earning, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.earnings {
		if e.BookingID == n.BookingID {
			return repository.Earning{}, repository.ErrDuplicate
		}
	}
	e := repository.Earning{ID: uuid.New(), BookingID: n.BookingID, ServiceType: n.ServiceType, Collection: n.Collection, RouteLabel: n.RouteLabel,
		Gross: n.Gross, Bps: n.Rule.Bps, Commission: n.Commission, Net: n.Gross - n.Commission, EarnedAt: n.EarnedAt}
	r.earnings = append(r.earnings, earningRow{Earning: e, driver: n.DriverID})
	return e, nil
}

func (r *Repository) EarningByBooking(_ context.Context, booking uuid.UUID) (repository.Earning, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.earnings {
		if e.BookingID == booking {
			return e.Earning, nil
		}
	}
	return repository.Earning{}, repository.ErrNotFound
}

func (r *Repository) Earnings(_ context.Context, driver uuid.UUID, from, to time.Time) ([]repository.Earning, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []repository.Earning{}
	for _, e := range r.earnings {
		if e.driver == driver && !e.EarnedAt.Before(from) && e.EarnedAt.Before(to) {
			out = append(out, e.Earning)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].EarnedAt.After(out[j].EarnedAt) })
	return out, nil
}

func (r *Repository) PayoutAccount(_ context.Context, driver uuid.UUID) (repository.PayoutAccount, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range r.payAccts {
		if a.driver == driver && a.Status != "DISABLED" {
			return a.PayoutAccount, nil
		}
	}
	return repository.PayoutAccount{}, repository.ErrNotFound
}

func (r *Repository) SavePayoutAccount(_ context.Context, n repository.NewPayoutAccount) (repository.PayoutAccount, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var keep *payAcct
	for _, a := range r.payAccts {
		if a.driver != n.DriverID {
			continue
		}
		if bytes.Equal(a.NumberBidx, n.NumberBidx) {
			keep = a
		} else {
			a.Status = "DISABLED"
		}
	}
	if keep == nil {
		keep = &payAcct{PayoutAccount: repository.PayoutAccount{ID: uuid.New(), OwnerID: n.DriverID, NumberBidx: n.NumberBidx}, driver: n.DriverID}
		r.payAccts = append(r.payAccts, keep)
	}
	keep.BankCode, keep.BranchCode, keep.Holder, keep.NumberHint = n.BankCode, n.BranchCode, n.Holder, n.NumberHint
	keep.Status, keep.AllowedAfter = "PENDING_VERIFICATION", r.Now().Add(n.CoolDown)
	return keep.PayoutAccount, nil
}

// VerifyPayoutAccount marks the driver's account verified and past its cool-down, as finance
// would (tests).
func (r *Repository) VerifyPayoutAccount(driver uuid.UUID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range r.payAccts {
		if a.driver == driver && a.Status != "DISABLED" {
			a.Status, a.AllowedAfter = "VERIFIED", r.Now().Add(-time.Hour)
		}
	}
}

func (r *Repository) PayoutByKey(_ context.Context, key string) (repository.Payout, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.payouts {
		if p.IdempotencyKey == key {
			return p.Payout, nil
		}
	}
	return repository.Payout{}, repository.ErrNotFound
}

func (r *Repository) CreatePayout(_ context.Context, n repository.NewPayout) (repository.Payout, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	kind := "EARLY"
	if n.SettlementID != nil {
		kind = "WEEKLY"
	}
	for _, p := range r.payouts {
		if p.IdempotencyKey == n.IdempotencyKey {
			return repository.Payout{}, repository.ErrDuplicate
		}
	}
	p := repository.Payout{ID: uuid.New(), Ref: n.Ref, DriverID: n.DriverID, Kind: kind, Amount: n.Amount, Status: "REQUESTED",
		IdempotencyKey: n.IdempotencyKey, RequestedAt: r.Now().Add(time.Duration(len(r.payouts)) * time.Microsecond)}
	r.payouts = append(r.payouts, &payoutRow{Payout: p, account: n.AccountID})
	return p, nil
}

func (r *Repository) PayoutsInProgress(_ context.Context, driver uuid.UUID) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var total int64
	for _, p := range r.payouts {
		if p.DriverID == driver && (p.Status == "REQUESTED" || p.Status == "PENDING_APPROVAL" || p.Status == "APPROVED") {
			total += p.Amount
		}
	}
	return total, nil
}

func (r *Repository) Payouts(_ context.Context, driver uuid.UUID, after *repository.PayoutCursor, limit int) ([]repository.Payout, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []repository.Payout
	for i := len(r.payouts) - 1; i >= 0 && len(out) < limit; i-- {
		p := r.payouts[i]
		if p.DriverID != driver {
			continue
		}
		if after != nil && !(p.RequestedAt.Before(after.CreatedAt) || (p.RequestedAt.Equal(after.CreatedAt) && p.ID.String() < after.ID.String())) {
			continue
		}
		out = append(out, p.Payout)
	}
	return out, nil
}
