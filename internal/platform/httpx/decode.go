package httpx

import (
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/internal/platform/problem"
)

// Decode reads a JSON request body into v. Unknown fields are refused (422), so a typo in a field
// name fails loudly instead of being ignored. The contract validator has already checked types.
func Decode(c echo.Context, v any) error {
	dec := json.NewDecoder(c.Request().Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if field, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
			return problem.Validation(problem.FieldError{
				Field: strings.Trim(field, `"`), Code: "unknown", Message: "This field is not allowed.",
			})
		}
		if errors.Is(err, io.EOF) {
			return problem.Validation(problem.FieldError{Field: "body", Code: "required", Message: "A request body is required."})
		}
		return problem.BadRequest("The request body is not valid JSON.").WithCause(err)
	}
	return nil
}

// DecodeOptional is Decode for operations whose body may be empty.
func DecodeOptional(c echo.Context, v any) error {
	if c.Request().ContentLength == 0 {
		return nil
	}
	err := Decode(c, v)
	if p, ok := problem.As(err); ok && len(p.Errors) == 1 && p.Errors[0].Field == "body" {
		return nil
	}
	return err
}
