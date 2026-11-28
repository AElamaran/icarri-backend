package httpx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/internal/platform/problem"
)

// Contract validates requests against the OpenAPI contract.
type Contract struct {
	doc    *openapi3.T
	router routers.Router
}

// LoadContract parses the bundled contract (contracts.OpenAPI).
func LoadContract(spec []byte) (*Contract, error) {
	doc, err := openapi3.NewLoader().LoadFromData(spec)
	if err != nil {
		return nil, fmt.Errorf("httpx: load contract: %w", err)
	}
	if err := doc.Validate(context.Background()); err != nil {
		return nil, fmt.Errorf("httpx: invalid contract: %w", err)
	}
	// Match on paths only; the contract's servers list local and mock hosts.
	doc.Servers = openapi3.Servers{{URL: "/"}}
	router, err := gorillamux.NewRouter(doc)
	if err != nil {
		return nil, fmt.Errorf("httpx: contract router: %w", err)
	}
	return &Contract{doc: doc, router: router}, nil
}

// Doc returns the parsed contract (route coverage tests use it).
func (k *Contract) Doc() *openapi3.T { return k.doc }

// ValidateResponse checks a response against the contract: status, content type and body schema.
// Handler tests use it to prove the server answers exactly as the apps expect.
func (k *Contract) ValidateResponse(req *http.Request, status int, header http.Header, body []byte) error {
	route, params, err := k.router.FindRoute(req)
	if err != nil {
		return err
	}
	opts := &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc, IncludeResponseStatus: true, MultiError: true}
	return openapi3filter.ValidateResponse(context.Background(), &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{Request: req, PathParams: params, Route: route, Options: opts},
		Status:                 status,
		Header:                 header,
		Body:                   io.NopCloser(bytes.NewReader(body)),
		Options:                opts,
	})
}

// Validate checks parameters, headers and body of each request against its operation. Invalid
// input gets 422 `validation_failed` with the fields; a body that isn't JSON gets 400. Run it after
// authentication, so unauthenticated calls get 401 first.
func (k *Contract) Validate() echo.MiddlewareFunc {
	opts := &openapi3filter.Options{
		AuthenticationFunc: openapi3filter.NoopAuthenticationFunc, // authn middleware does this
		MultiError:         true,
	}
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			req := c.Request()
			route, params, err := k.router.FindRoute(req)
			if err != nil {
				return next(c) // not a contract route: Echo answers 404/405
			}
			in := &openapi3filter.RequestValidationInput{Request: req, PathParams: params, Route: route, Options: opts}
			if err := openapi3filter.ValidateRequest(req.Context(), in); err != nil {
				return toProblem(err)
			}
			return next(c)
		}
	}
}

// toProblem turns kin-openapi errors into a 400 or a 422 listing every invalid field.
func toProblem(err error) *problem.Problem {
	var fields []problem.FieldError
	for _, e := range flatten(err) {
		var re *openapi3filter.RequestError
		if !errors.As(e, &re) {
			continue
		}
		var se *openapi3.SchemaError
		hasSchemaErr := errors.As(re.Err, &se)
		switch {
		case re.Parameter != nil:
			code := "invalid"
			if errors.Is(re.Err, openapi3filter.ErrInvalidRequired) {
				code = "required"
			} else if hasSchemaErr {
				code = se.SchemaField
			}
			fields = append(fields, problem.FieldError{Field: re.Parameter.Name, Code: code, Message: message(code)})
		case re.RequestBody != nil && hasSchemaErr:
			fields = append(fields, schemaFields(re.Err)...)
		case re.RequestBody != nil:
			if errors.Is(re.Err, openapi3filter.ErrInvalidRequired) {
				fields = append(fields, problem.FieldError{Field: "body", Code: "required", Message: "A request body is required."})
				continue
			}
			return problem.BadRequest("The request body is not valid JSON.").WithCause(err)
		}
	}
	if len(fields) == 0 {
		return problem.BadRequest("The request is not valid.").WithCause(err)
	}
	return problem.Validation(fields...).WithCause(err)
}

func schemaFields(err error) []problem.FieldError {
	var out []problem.FieldError
	for _, e := range flatten(err) {
		var se *openapi3.SchemaError
		if !errors.As(e, &se) {
			continue
		}
		ptr := se.JSONPointer()
		field := jsonPath(ptr)
		code := se.SchemaField
		if code == "required" {
			// Some kin-openapi versions point at the parent object, others at the missing property.
			if m := missingProperty.FindStringSubmatch(se.Reason); m != nil && (len(ptr) == 0 || ptr[len(ptr)-1] != m[1]) {
				field = join(field, m[1])
			}
		}
		if field == "" {
			field = "body"
		}
		out = append(out, problem.FieldError{Field: field, Code: code, Message: message(code)})
	}
	return out
}

var missingProperty = regexp.MustCompile(`property "([^"]+)" is missing`)

// flatten expands multi-errors into single errors, keeping each field error wrapped in its
// RequestError (which says whether it came from the body or a parameter). It matches exact types:
// errors.As would look through a RequestError and lose that wrapper.
func flatten(err error) []error {
	switch e := err.(type) {
	case openapi3.MultiError:
		var out []error
		for _, x := range e {
			out = append(out, flatten(x)...)
		}
		return out
	case *openapi3filter.RequestError:
		if inner, ok := e.Err.(openapi3.MultiError); ok {
			var out []error
			for _, x := range inner {
				out = append(out, &openapi3filter.RequestError{Input: e.Input, Parameter: e.Parameter, RequestBody: e.RequestBody, Reason: e.Reason, Err: x})
			}
			return out
		}
	}
	return []error{err}
}

// jsonPath renders a JSON pointer as seat_nos[0].label.
func jsonPath(ptr []string) string {
	var b strings.Builder
	for _, seg := range ptr {
		if _, err := strconv.Atoi(seg); err == nil {
			b.WriteString("[" + seg + "]")
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('.')
		}
		b.WriteString(seg)
	}
	return b.String()
}

func join(parent, child string) string {
	if parent == "" {
		return child
	}
	return parent + "." + child
}

// message gives a short, user-safe explanation per JSON Schema keyword.
func message(code string) string {
	switch code {
	case "required":
		return "This field is required."
	case "pattern", "format":
		return "This value has the wrong format."
	case "minLength", "minItems":
		return "This value is too short."
	case "maxLength", "maxItems":
		return "This value is too long."
	case "minimum", "exclusiveMinimum":
		return "This value is too small."
	case "maximum", "exclusiveMaximum":
		return "This value is too large."
	case "enum":
		return "Choose one of the allowed values."
	case "type":
		return "This value has the wrong type."
	case "uniqueItems":
		return "Each value must appear only once."
	case "minProperties":
		return "Send at least one field."
	default:
		return "This value is not valid."
	}
}
