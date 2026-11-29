package service

import (
	"context"
	"encoding/base64"
	"errors"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/payments/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/problem"
)

// Wallet is a user's balance and the top-up limits.
type Wallet struct {
	Balance    Money
	Status     string // ACTIVE or FROZEN
	MinTopUp   Money
	MaxTopUp   Money
	MaxBalance Money
}

// Wallet returns the user's wallet. A user who never topped up has an empty, active wallet (PAY-01).
func (s *Service) Wallet(ctx context.Context, userID uuid.UUID) (Wallet, error) {
	w := Wallet{Balance: s.money(0), Status: "ACTIVE", MinTopUp: s.money(s.cfg.MinTopUp), MaxTopUp: s.money(s.cfg.MaxTopUp), MaxBalance: s.money(s.cfg.MaxBalance)}
	acc, err := s.repo.UserAccount(ctx, repository.CustomerWallet, userID, s.cfg.Currency)
	if errors.Is(err, repository.ErrNotFound) {
		return w, nil
	}
	if err != nil {
		return Wallet{}, err
	}
	w.Balance = s.money(acc.Balance)
	if acc.Status != "ACTIVE" {
		w.Status = "FROZEN"
	}
	return w, nil
}

// Transaction is one line of the wallet history.
type Transaction struct {
	ID            uuid.UUID
	Type          string // TOP_UP, RIDE_PAYMENT, REFUND, REWARD, ADJUSTMENT
	Direction     string // CREDIT (in) or DEBIT (out)
	Amount        Money
	BalanceAfter  Money
	ReferenceType string // BOOKING, TOP_UP, PAYOUT, or "" when none
	ReferenceID   uuid.UUID
	At            time.Time
}

var transactionTypes = map[string]string{
	"WALLET_TOPUP": "TOP_UP", "BOOKING_CHARGE": "RIDE_PAYMENT", "REFUND": "REFUND", "REWARD": "REWARD",
}

var referenceTypes = map[string]string{"BOOKING": "BOOKING", "PAYMENT_INTENT": "TOP_UP", "PAYOUT": "PAYOUT"}

// Page sizes for history lists.
const (
	defaultLimit = 20
	maxLimit     = 100
)

func pageSize(limit int) int {
	if limit <= 0 {
		return defaultLimit
	}
	return min(limit, maxLimit)
}

var badCursor = problem.Validation(problem.FieldError{Field: "cursor", Code: "format", Message: "Start again from the first page."})

// Transactions pages through the wallet history, newest first. The cursor is opaque to callers.
func (s *Service) Transactions(ctx context.Context, userID uuid.UUID, limit int, cursor string) ([]Transaction, string, error) {
	var before int64
	if cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil {
			return nil, "", badCursor
		}
		if before, err = strconv.ParseInt(string(raw), 10, 64); err != nil || before <= 0 {
			return nil, "", badCursor
		}
	}
	acc, err := s.repo.UserAccount(ctx, repository.CustomerWallet, userID, s.cfg.Currency)
	if errors.Is(err, repository.ErrNotFound) {
		return []Transaction{}, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	n := pageSize(limit)
	entries, err := s.repo.WalletEntries(ctx, acc.ID, before, n+1)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(entries) > n {
		entries = entries[:n]
		next = base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(entries[n-1].EntryID, 10)))
	}
	out := make([]Transaction, len(entries))
	for i, e := range entries {
		typ, ok := transactionTypes[e.TxnType]
		if !ok {
			typ = "ADJUSTMENT"
		}
		out[i] = Transaction{
			ID: e.TxnID, Type: typ, Direction: e.Side, Amount: Money{e.Amount, e.Currency}, BalanceAfter: Money{e.BalanceAfter, e.Currency},
			ReferenceType: referenceTypes[e.ReferenceType], ReferenceID: e.ReferenceID, At: e.At,
		}
	}
	return out, next, nil
}

// TopUp is a wallet top-up as the apps see it.
type TopUp struct {
	ID            uuid.UUID
	Status        string // PENDING, SUCCEEDED, FAILED, EXPIRED
	Amount        Money
	CheckoutURL   *string
	ExpiresAt     *time.Time
	FailureReason *string
	CreatedAt     time.Time
}

func (s *Service) topUpView(i repository.Intent) TopUp {
	t := TopUp{ID: i.ID, Amount: Money{i.Amount, i.Currency}, ExpiresAt: i.ExpiresAt, FailureReason: i.FailureMessage, CreatedAt: i.CreatedAt}
	switch i.Status {
	case "SUCCEEDED":
		t.Status = "SUCCEEDED"
	case "FAILED":
		t.Status = "FAILED"
	case "CANCELLED", "EXPIRED":
		t.Status = "EXPIRED"
	default:
		t.Status = "PENDING"
		if i.ExpiresAt != nil && !s.now().Before(*i.ExpiresAt) {
			t.Status = "EXPIRED"
		}
	}
	if t.Status == "PENDING" {
		url := s.checkout.URL(i.Ref)
		t.CheckoutURL = &url
	}
	return t
}

// CreateTopUp starts a card top-up. The balance changes only when the provider confirms
// (PAY-02). The same idempotency key returns the same top-up.
func (s *Service) CreateTopUp(ctx context.Context, userID uuid.UUID, amount Money, idempotencyKey string) (TopUp, error) {
	if f := s.checkCurrency("amount", amount); f != nil {
		return TopUp{}, problem.Validation(*f)
	}
	if amount.Cents < s.cfg.MinTopUp || amount.Cents > s.cfg.MaxTopUp {
		return TopUp{}, problem.Validation(problem.FieldError{Field: "amount", Code: "range",
			Message: "Top up between " + FormatLKR(s.cfg.MinTopUp) + " and " + FormatLKR(s.cfg.MaxTopUp) + "."})
	}
	key := "topup:" + idempotencyKey
	if existing, err := s.repo.IntentByKey(ctx, userID, key); err == nil {
		if existing.Purpose != "WALLET_TOPUP" || existing.Amount != amount.Cents {
			return TopUp{}, idempotencyKeyReused()
		}
		return s.topUpView(existing), nil
	} else if !errors.Is(err, repository.ErrNotFound) {
		return TopUp{}, err
	}

	var intent repository.Intent
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		wallet, err := s.repo.EnsureUserAccount(ctx, repository.CustomerWallet, userID, s.cfg.Currency)
		if err != nil {
			return err
		}
		if wallet.Status != "ACTIVE" {
			return problem.InvalidState("Your wallet is frozen. Please contact support.")
		}
		if wallet.Balance+amount.Cents > s.cfg.MaxBalance {
			return problem.Unprocessable(problem.CodeLimitReached, "Your wallet can hold up to "+FormatLKR(s.cfg.MaxBalance)+".")
		}
		ref, provider := newRef("PI"), s.checkout.Name()
		expires := s.now().Add(s.cfg.TopUpTTL)
		intent, err = s.repo.CreateIntent(ctx, repository.NewIntent{
			Ref: ref, Purpose: "WALLET_TOPUP", PayerID: userID, ReferenceType: "WALLET", ReferenceID: wallet.ID,
			Amount: amount.Cents, Currency: amount.Currency, Method: "CARD", Status: "REQUIRES_ACTION",
			Provider: &provider, ProviderOrderID: &ref, IdempotencyKey: key, ExpiresAt: &expires,
		})
		return err
	})
	if errors.Is(err, repository.ErrDuplicate) { // a concurrent retry won
		if intent, err = s.repo.IntentByKey(ctx, userID, key); err == nil {
			return s.topUpView(intent), nil
		}
	}
	if err != nil {
		return TopUp{}, err
	}
	return s.topUpView(intent), nil
}

// TopUp returns one of the user's top-ups (404 for anyone else's).
func (s *Service) TopUp(ctx context.Context, userID, id uuid.UUID) (TopUp, error) {
	i, err := s.repo.PayerIntent(ctx, userID, id)
	if errors.Is(err, repository.ErrNotFound) || (err == nil && i.Purpose != "WALLET_TOPUP") {
		return TopUp{}, problem.NotFound()
	}
	if err != nil {
		return TopUp{}, err
	}
	return s.topUpView(i), nil
}

// CheckoutTopUp returns the top-up a checkout page is for, by its reference.
func (s *Service) CheckoutTopUp(ctx context.Context, ref string) (TopUp, error) {
	i, err := s.repo.IntentByRef(ctx, ref)
	if errors.Is(err, repository.ErrNotFound) || (err == nil && i.Purpose != "WALLET_TOPUP") {
		return TopUp{}, problem.NotFound()
	}
	if err != nil {
		return TopUp{}, err
	}
	return s.topUpView(i), nil
}

// Notification is a payment provider's server-to-server report on a checkout.
type Notification struct {
	Provider       string
	EventKey       string // unique per notification; repeats are ignored
	OrderRef       string // our intent reference
	Succeeded      bool
	PaymentID      string
	Amount         Money // as the provider reports it
	Reason         string
	SignatureValid bool
	Payload        []byte // the raw notification, without card data
}

// ErrInvalidSignature means the notification wasn't signed by the provider. It is recorded and
// otherwise ignored.
var ErrInvalidSignature = errors.New("payments: notification signature is invalid")

// HandleNotification applies a provider's report to its top-up: on success the wallet is credited
// once, however often the provider repeats it (PAY-03); on failure the top-up fails and the
// balance is unchanged (PAY-04). Every notification is kept for reconciliation.
func (s *Service) HandleNotification(ctx context.Context, n Notification) error {
	err := s.tx.InTx(ctx, func(ctx context.Context) error {
		intent, err := s.repo.LockIntentByRef(ctx, n.OrderRef)
		var intentID *uuid.UUID
		switch {
		case err == nil:
			intentID = &intent.ID
		case !errors.Is(err, repository.ErrNotFound):
			return err
		}
		fresh, err := s.repo.RecordProviderEvent(ctx, n.Provider, n.EventKey, intentID, n.SignatureValid, n.Payload)
		if err != nil || !fresh {
			return err // a repeat: already handled
		}
		done := func(problem string) error {
			var p *string
			if problem != "" {
				p = &problem
			}
			return s.repo.ProviderEventProcessed(ctx, n.Provider, n.EventKey, p)
		}
		switch {
		case !n.SignatureValid:
			return done("invalid signature")
		case intentID == nil:
			return done("unknown order")
		case intent.Status == "SUCCEEDED":
			return done("")
		case intent.Purpose != "WALLET_TOPUP":
			return done("not a top-up")
		case n.Amount.Cents != intent.Amount || n.Amount.Currency != intent.Currency:
			return done("amount differs from the order") // left for reconciliation
		case intent.Status != "CREATED" && intent.Status != "REQUIRES_ACTION" && intent.Status != "PROCESSING":
			if n.Succeeded {
				return done("paid after the top-up ended: refund needed") // left for reconciliation
			}
			return done("")
		case !n.Succeeded:
			reason := n.Reason
			if reason == "" {
				reason = "The payment was declined."
			}
			if err := s.repo.EndIntent(ctx, intent.ID, "FAILED", "DECLINED", reason); err != nil {
				return err
			}
			return done("")
		}
		clearing, err := s.repo.PlatformAccount(ctx, repository.CardClearing, intent.Currency)
		if err != nil {
			return err
		}
		txn, err := s.repo.Post(ctx, repository.Posting{
			Type: "WALLET_TOPUP", ReferenceType: "PAYMENT_INTENT", ReferenceID: intent.ID, IdempotencyKey: "topup:" + intent.ID.String() + ":capture",
			Entries: []repository.Entry{
				{AccountID: clearing.ID, Side: "DEBIT", Amount: intent.Amount, Currency: intent.Currency},
				{AccountID: intent.ReferenceID, Side: "CREDIT", Amount: intent.Amount, Currency: intent.Currency},
			},
		})
		if err != nil {
			return err
		}
		if err := s.repo.SucceedIntent(ctx, intent.ID, txn, n.PaymentID); err != nil {
			return err
		}
		if err := s.repo.Emit(ctx, "payment_intent", intent.ID, "wallet.topped_up", map[string]any{
			"top_up_id": intent.ID, "user_id": intent.PayerID, "amount_cents": intent.Amount, "currency": intent.Currency,
		}); err != nil {
			return err
		}
		return done("")
	})
	if err == nil && !n.SignatureValid {
		return ErrInvalidSignature
	}
	return err
}
