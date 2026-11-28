// Package problem defines the API's error responses: RFC 9457 problem details with a stable `code`
// and the request id (contracts/openapi Problem schema). Handlers return a *Problem as an error;
// the HTTP layer renders it. Any other error becomes a 500 `internal` whose details are logged,
// never sent.
package problem

import (
	"errors"
	"fmt"
	"net/http"
	"time"
)

// Stable codes from the contract. Apps branch on these, so never rename one.
const (
	CodeBadRequest              = "bad_request"
	CodeUnauthenticated         = "unauthenticated"
	CodeSessionRevoked          = "session_revoked"
	CodeForbidden               = "forbidden"
	CodeDriverNotApproved       = "driver_not_approved"
	CodeAccountSuspended        = "account_suspended"
	CodeProfileIncomplete       = "profile_incomplete"
	CodeNotFound                = "not_found"
	CodeValidationFailed        = "validation_failed"
	CodeLimitReached            = "limit_reached"
	CodeConflict                = "conflict"
	CodeInvalidState            = "invalid_state"
	CodeIdempotencyKeyReused    = "idempotency_key_reused"
	CodeSeatUnavailable         = "seat_unavailable"
	CodeInsufficientSeats       = "insufficient_seats"
	CodeTripOverlap             = "trip_overlap"
	CodeInsufficientFunds       = "insufficient_funds"
	CodeActiveRequestExists     = "active_request_exists"
	CodeOfferUnavailable        = "offer_unavailable"
	CodeOnboardingIncomplete    = "onboarding_incomplete"
	CodeDocumentsNotApproved    = "documents_not_approved"
	CodePayoutBelowMinimum      = "payout_below_minimum"
	CodePayoutAboveAvailable    = "payout_above_available"
	CodePayoutAccountUnverified = "payout_account_unverified"
	CodeSecondApproverRequired  = "second_approver_required"
	CodeOTPInvalid              = "otp_invalid"
	CodeOTPAttemptsExceeded     = "otp_attempts_exceeded"
	CodeRateLimited             = "rate_limited"
	CodeServiceUnavailable      = "service_unavailable"
	CodeInternal                = "internal"
)

// FieldError points at one invalid field.
type FieldError struct {
	Field   string `json:"field"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Problem is an error that the API returns to the caller as-is.
type Problem struct {
	Status     int
	Code       string
	Title      string // safe to show to the user
	Detail     string // optional, safe to show; never secrets or personal data
	Errors     []FieldError
	RetryAfter time.Duration
	cause      error // logged, never sent
}

func (p *Problem) Error() string {
	if p.cause != nil {
		return fmt.Sprintf("%d %s: %s: %v", p.Status, p.Code, p.Title, p.cause)
	}
	return fmt.Sprintf("%d %s: %s", p.Status, p.Code, p.Title)
}

func (p *Problem) Unwrap() error { return p.cause }

// WithCause attaches an internal error for the logs.
func (p *Problem) WithCause(err error) *Problem { p.cause = err; return p }

// WithDetail adds a user-safe detail.
func (p *Problem) WithDetail(format string, args ...any) *Problem {
	p.Detail = fmt.Sprintf(format, args...)
	return p
}

// As finds a *Problem in err's chain.
func As(err error) (*Problem, bool) {
	var p *Problem
	ok := errors.As(err, &p)
	return p, ok
}

func newP(status int, code, title string) *Problem {
	return &Problem{Status: status, Code: code, Title: title}
}

func BadRequest(title string) *Problem { return newP(http.StatusBadRequest, CodeBadRequest, title) }

func Unauthenticated() *Problem {
	return newP(http.StatusUnauthorized, CodeUnauthenticated, "Please sign in again.")
}

func SessionRevoked() *Problem {
	return newP(http.StatusUnauthorized, CodeSessionRevoked, "Your session has ended. Please sign in again.")
}

func Forbidden() *Problem {
	return newP(http.StatusForbidden, CodeForbidden, "You don't have access to this.")
}

func DriverNotApproved() *Problem {
	return newP(http.StatusForbidden, CodeDriverNotApproved, "Your driver profile is not approved yet.")
}

func AccountSuspended() *Problem {
	return newP(http.StatusForbidden, CodeAccountSuspended, "This account is suspended. Please contact support.")
}

// ProfileIncomplete is returned until a new user saves their name (PROF-11).
func ProfileIncomplete() *Problem {
	return newP(http.StatusForbidden, CodeProfileIncomplete, "Please add your name to continue.")
}

// NotFound is also the answer for "exists but isn't yours", so ids can't be probed.
func NotFound() *Problem { return newP(http.StatusNotFound, CodeNotFound, "Not found.") }

// Conflict is a 409 with a specific code, such as CodeSeatUnavailable.
func Conflict(code, title string) *Problem { return newP(http.StatusConflict, code, title) }

// InvalidState is a 409 for "valid request, but not allowed in the current state".
func InvalidState(title string) *Problem {
	return newP(http.StatusConflict, CodeInvalidState, title)
}

// Validation is a 422 listing the invalid fields.
func Validation(errs ...FieldError) *Problem {
	p := newP(http.StatusUnprocessableEntity, CodeValidationFailed, "Some fields need fixing.")
	p.Errors = errs
	return p
}

// Unprocessable is a 422 with a specific code, such as CodeLimitReached or CodeOTPInvalid.
func Unprocessable(code, title string) *Problem {
	return newP(http.StatusUnprocessableEntity, code, title)
}

func RateLimited(retryAfter time.Duration) *Problem {
	p := newP(http.StatusTooManyRequests, CodeRateLimited, "Too many attempts. Please try again later.")
	p.RetryAfter = retryAfter
	return p
}

func ServiceUnavailable(title string) *Problem {
	return newP(http.StatusServiceUnavailable, CodeServiceUnavailable, title)
}

func Internal() *Problem {
	return newP(http.StatusInternalServerError, CodeInternal, "Something went wrong. Please try again.")
}

// Body is the JSON written for a problem (the contract's Problem schema).
type Body struct {
	Type      string       `json:"type"`
	Title     string       `json:"title"`
	Status    int          `json:"status"`
	Code      string       `json:"code"`
	Detail    *string      `json:"detail,omitempty"`
	RequestID string       `json:"request_id"`
	Errors    []FieldError `json:"errors,omitempty"`
}

// Body renders the problem for the given request id.
func (p *Problem) Body(requestID string) Body {
	b := Body{Type: "about:blank", Title: p.Title, Status: p.Status, Code: p.Code, RequestID: requestID, Errors: p.Errors}
	if p.Detail != "" {
		d := p.Detail
		b.Detail = &d
	}
	return b
}
