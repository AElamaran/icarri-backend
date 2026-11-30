// Package service holds the Payments service's business rules (spec PAY): wallets and top-ups,
// paying for rides, driver earnings after commission, payout accounts and payouts. Every money
// movement is a balanced ledger posting with an idempotency key; the database refuses overdrafts
// and duplicates, and this package turns those refusals into the API's problems.
package service

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/payments/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/audit"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/problem"
)

// Repository is the storage the service needs.
type Repository interface {
	UserAccount(ctx context.Context, accountType string, owner uuid.UUID, currency string) (repository.Account, error)
	EnsureUserAccount(ctx context.Context, accountType string, owner uuid.UUID, currency string) (repository.Account, error)
	PlatformAccount(ctx context.Context, accountType, currency string) (repository.Account, error)
	LockAccount(ctx context.Context, id uuid.UUID) error
	Post(ctx context.Context, p repository.Posting) (uuid.UUID, error)
	WalletEntries(ctx context.Context, accountID uuid.UUID, before int64, limit int) ([]repository.WalletEntry, error)
	Emit(ctx context.Context, aggregateType string, aggregateID uuid.UUID, eventType string, payload any) error

	CreateIntent(ctx context.Context, n repository.NewIntent) (repository.Intent, error)
	IntentByKey(ctx context.Context, payer uuid.UUID, key string) (repository.Intent, error)
	PayerIntent(ctx context.Context, payer, id uuid.UUID) (repository.Intent, error)
	IntentByRef(ctx context.Context, ref string) (repository.Intent, error)
	LockIntentByRef(ctx context.Context, ref string) (repository.Intent, error)
	SucceedIntent(ctx context.Context, id, ledgerTxnID uuid.UUID, providerPaymentID string) error
	EndIntent(ctx context.Context, id uuid.UUID, status, code, message string) error
	RecordProviderEvent(ctx context.Context, provider, key string, intentID *uuid.UUID, signatureValid bool, payload []byte) (bool, error)
	ProviderEventProcessed(ctx context.Context, provider, key string, processingError *string) error

	CommissionRule(ctx context.Context, serviceType, vehicleType string, at time.Time) (repository.Rule, error)
	OpenSettlement(ctx context.Context, driverID uuid.UUID, start, end time.Time) (uuid.UUID, error)
	DueSettlements(ctx context.Context, today time.Time, limit int) ([]repository.Settlement, error)
	LockSettlement(ctx context.Context, id uuid.UUID) (repository.Settlement, error)
	SetSettlementStatus(ctx context.Context, id uuid.UUID, status string) error
	AddEarning(ctx context.Context, n repository.NewEarning) (repository.Earning, error)
	EarningByBooking(ctx context.Context, bookingID uuid.UUID) (repository.Earning, error)
	Earnings(ctx context.Context, driverID uuid.UUID, from, to time.Time) ([]repository.Earning, error)

	PayoutAccount(ctx context.Context, driverID uuid.UUID) (repository.PayoutAccount, error)
	SavePayoutAccount(ctx context.Context, n repository.NewPayoutAccount) (repository.PayoutAccount, error)
	PayoutByKey(ctx context.Context, key string) (repository.Payout, error)
	CreatePayout(ctx context.Context, n repository.NewPayout) (repository.Payout, error)
	PayoutsInProgress(ctx context.Context, driverID uuid.UUID) (int64, error)
	Payouts(ctx context.Context, driverID uuid.UUID, after *repository.PayoutCursor, limit int) ([]repository.Payout, error)

	AdminRepository
}

// Cipher encrypts bank account numbers (platform/pii).
type Cipher interface {
	Seal(value, column string) ([]byte, error)
	BlindIndex(domain, value string) []byte
}

// Checkout is the card provider's hosted checkout: PayHere in production, a fake page locally.
type Checkout interface {
	// Name is stored as the intent's provider, such as FAKE or PAYHERE.
	Name() string
	// URL is the page where the customer pays the intent.
	URL(intentRef string) string
}

// Config holds the money limits (spec PAY).
type Config struct {
	Currency       string
	MinTopUp       int64
	MaxTopUp       int64
	MaxBalance     int64
	TopUpTTL       time.Duration
	MinPayout      int64
	PayoutCoolDown time.Duration
	// SecondApprovalAbove is the payout amount above which two different approvers are needed.
	SecondApprovalAbove int64
}

// DefaultConfig is the spec's limits: top-ups of Rs. 100 to Rs. 50,000, a balance of up to
// Rs. 100,000, payouts from Rs. 1,000, a 48-hour cool-down after a bank account change, and two
// approvers for payouts above Rs. 50,000.
func DefaultConfig() Config {
	return Config{
		Currency: "LKR", MinTopUp: 10000, MaxTopUp: 5000000, MaxBalance: 10000000,
		TopUpTTL: 10 * time.Minute, MinPayout: 100000, PayoutCoolDown: 48 * time.Hour, SecondApprovalAbove: 5000000,
	}
}

// Service is the Payments service's business logic.
type Service struct {
	cfg      Config
	tx       db.Transactor
	repo     Repository
	cipher   Cipher
	checkout Checkout
	audit    audit.Store // staff actions, in the payments database
	now      func() time.Time
}

// New returns the service.
func New(cfg Config, tx db.Transactor, repo Repository, cipher Cipher, checkout Checkout, rec audit.Store) *Service {
	return &Service{cfg: cfg, tx: tx, repo: repo, cipher: cipher, checkout: checkout, audit: rec, now: time.Now}
}

// Money is an amount in cents with its currency.
type Money struct {
	Cents    int64
	Currency string
}

func (s *Service) money(cents int64) Money { return Money{Cents: cents, Currency: s.cfg.Currency} }

// checkCurrency refuses amounts in another currency (Phase 1 is LKR only).
func (s *Service) checkCurrency(field string, m Money) *problem.FieldError {
	if m.Currency != s.cfg.Currency {
		return &problem.FieldError{Field: field, Code: "currency", Message: "Amounts must be in " + s.cfg.Currency + "."}
	}
	return nil
}

// Commission is the platform's share of a fare at the rate, rounded half up to the cent:
// 15% of Rs. 850.00 is Rs. 127.50.
func Commission(fare int64, bps int) int64 {
	return (fare*int64(bps) + 5000) / 10000
}

// FormatLKR writes an amount for people: 80000 → "Rs. 800", 12750 → "Rs. 127.50".
func FormatLKR(cents int64) string {
	rupees, rest := cents/100, cents%100
	s := fmt.Sprint(rupees)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if rest != 0 {
		return fmt.Sprintf("Rs. %s.%02d", s, rest)
	}
	return "Rs. " + s
}

// newRef makes a short reference people can read out: "PI-8KD2M4QX". No 0/O or 1/I/L.
func newRef(prefix string) string {
	const alphabet = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	var sb strings.Builder
	sb.WriteString(prefix + "-")
	for _, c := range b {
		sb.WriteByte(alphabet[int(c)%len(alphabet)])
	}
	return sb.String()
}

func idempotencyKeyReused() *problem.Problem {
	return problem.Conflict(problem.CodeIdempotencyKeyReused, "This request was already made with different details.")
}
