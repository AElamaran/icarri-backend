package problem

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
)

func TestAsFindsWrappedProblem(t *testing.T) {
	err := fmt.Errorf("booking: %w", Conflict(CodeSeatUnavailable, "That seat was just taken."))
	p, ok := As(err)
	if !ok || p.Status != http.StatusConflict || p.Code != CodeSeatUnavailable {
		t.Fatalf("As() = %+v, %v", p, ok)
	}
}

func TestCauseIsLoggedButNotRendered(t *testing.T) {
	cause := errors.New("pq: connection refused at 10.0.0.5")
	p := Internal().WithCause(cause)
	if !errors.Is(p, cause) {
		t.Fatal("cause must stay in the chain for logging")
	}
	b := p.Body("req-1")
	if b.Detail != nil || b.Title != "Something went wrong. Please try again." || b.RequestID != "req-1" {
		t.Fatalf("body leaks or misses fields: %+v", b)
	}
}

func TestValidationCarriesFieldErrors(t *testing.T) {
	p := Validation(FieldError{Field: "phone", Code: "pattern", Message: "Enter a Sri Lankan mobile number."})
	b := p.Body("r")
	if b.Status != 422 || b.Code != CodeValidationFailed || len(b.Errors) != 1 || b.Errors[0].Field != "phone" {
		t.Fatalf("unexpected body %+v", b)
	}
}
