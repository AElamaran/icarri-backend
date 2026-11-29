package rpc

import (
	"context"
	"errors"
	"net/http"

	"connectrpc.com/connect"

	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/rpc/paymentsv1"
)

// A service and the Core API speak the same error language: the service returns a problem, it
// crosses the wire as a connect error with an Error detail, and the Core API turns it back into
// the same problem for the app. The HTTP status follows from the connect code:
//
//	422 ↔ InvalidArgument   409 ↔ FailedPrecondition   404 ↔ NotFound   403 ↔ PermissionDenied
//	429 ↔ ResourceExhausted 503 ↔ Unavailable          anything else ↔ Internal (details hidden)
var codeOfStatus = map[int]connect.Code{
	http.StatusBadRequest:          connect.CodeInvalidArgument,
	http.StatusUnprocessableEntity: connect.CodeInvalidArgument,
	http.StatusConflict:            connect.CodeFailedPrecondition,
	http.StatusNotFound:            connect.CodeNotFound,
	http.StatusForbidden:           connect.CodePermissionDenied,
	http.StatusTooManyRequests:     connect.CodeResourceExhausted,
	http.StatusServiceUnavailable:  connect.CodeUnavailable,
}

var statusOfCode = map[connect.Code]int{
	connect.CodeInvalidArgument:    http.StatusUnprocessableEntity,
	connect.CodeFailedPrecondition: http.StatusConflict,
	connect.CodeAlreadyExists:      http.StatusConflict,
	connect.CodeNotFound:           http.StatusNotFound,
	connect.CodePermissionDenied:   http.StatusForbidden,
	connect.CodeResourceExhausted:  http.StatusTooManyRequests,
}

// FromProblem turns a service error into a connect error. Problems keep their code, title and
// fields; any other error becomes Internal with a generic message (the caller logs the cause).
func FromProblem(err error) error {
	if err == nil {
		return nil
	}
	p, ok := problem.As(err)
	code, mapped := codeOfStatus[statusOf(p, ok)]
	if !ok || !mapped {
		return connect.NewError(connect.CodeInternal, errors.New("internal error"))
	}
	ce := connect.NewError(code, errors.New(p.Title))
	detail := &paymentsv1.Error{Code: p.Code}
	for _, f := range p.Errors {
		detail.Fields = append(detail.Fields, &paymentsv1.FieldViolation{Field: f.Field, Code: f.Code, Message: f.Message})
	}
	if d, err := connect.NewErrorDetail(detail); err == nil {
		ce.AddDetail(d)
	}
	return ce
}

func statusOf(p *problem.Problem, ok bool) int {
	if !ok {
		return http.StatusInternalServerError
	}
	return p.Status
}

// ToProblem turns an error from a service call into the problem the Core API returns. A service
// that can't be reached, or times out, is 503 service_unavailable: nothing was charged, and the
// app retries with the same idempotency key.
func ToProblem(err error) error {
	if err == nil {
		return nil
	}
	unavailable := problem.ServiceUnavailable("Payments are briefly unavailable. Please try again.").WithCause(err)
	if errors.Is(err, context.Canceled) {
		return err
	}
	var ce *connect.Error
	if !errors.As(err, &ce) {
		return unavailable
	}
	switch ce.Code() {
	case connect.CodeUnavailable, connect.CodeDeadlineExceeded, connect.CodeAborted:
		return unavailable
	}
	status, known := statusOfCode[ce.Code()]
	if !known {
		return problem.Internal().WithCause(err)
	}
	var detail *paymentsv1.Error
	for _, d := range ce.Details() {
		if v, err := d.Value(); err == nil {
			if e, ok := v.(*paymentsv1.Error); ok {
				detail = e
				break
			}
		}
	}
	if detail == nil || detail.Code == "" {
		return problem.Internal().WithCause(err)
	}
	title := ce.Message()
	var p *problem.Problem
	switch {
	case detail.Code == problem.CodeValidationFailed:
		fields := make([]problem.FieldError, len(detail.Fields))
		for i, f := range detail.Fields {
			fields[i] = problem.FieldError{Field: f.Field, Code: f.Code, Message: f.Message}
		}
		p = problem.Validation(fields...)
	case detail.Code == problem.CodeNotFound:
		p = problem.NotFound()
	case status == http.StatusConflict:
		p = problem.Conflict(detail.Code, title)
	case status == http.StatusUnprocessableEntity:
		p = problem.Unprocessable(detail.Code, title)
	case status == http.StatusForbidden:
		p = problem.Forbidden()
	default:
		p = problem.Internal()
	}
	return p.WithCause(err)
}
