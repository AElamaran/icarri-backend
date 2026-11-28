package contracts_test

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
)

func loadContract(t *testing.T) *openapi3.T {
	t.Helper()
	doc, err := openapi3.NewLoader().LoadFromFile("openapi/openapi.yaml")
	if err != nil {
		t.Fatalf("load contract: %v (run go generate ./contracts)", err)
	}
	return doc
}

// TestContractIsValid checks the bundle against the OpenAPI 3.0 rules, including that every
// example matches its schema (the mock server serves those examples to the app developers).
func TestContractIsValid(t *testing.T) {
	doc := loadContract(t)
	if err := doc.Validate(context.Background()); err != nil {
		t.Fatalf("invalid contract: %v", err)
	}
}

// securityRules maps a path prefix to the security it must have. The first matching prefix wins.
var securityRules = []struct{ prefix, scheme string }{
	{"/v1/auth/logout", "userBearer"},
	{"/v1/auth/", "public"},
	{"/v1/ref/", "public"},
	{"/v1/admin/auth/logout", "staffBearer"},
	{"/v1/admin/auth/", "public"},
	{"/v1/admin/", "staffBearer"},
	{"/v1/me", "userBearer"},
	{"/v1/customer/", "userBearer"},
	{"/v1/driver/", "userBearer"},
}

var (
	stages       = map[string]bool{"L": true, "S-notify": true, "S-live": true, "S-card": true}
	operationID  = regexp.MustCompile(`^[a-z][A-Za-z0-9]+$`)
	snakeCase    = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	numberFields = map[string]bool{"lat": true, "lng": true, "accuracy_m": true, "heading_deg": true, "rating_avg": true}
)

// TestContractConventions enforces the rules in openapi/README.md that a validator can't know.
func TestContractConventions(t *testing.T) {
	doc := loadContract(t)
	tags := map[string]bool{}
	for _, tag := range doc.Tags {
		tags[tag.Name] = true
	}

	for path, item := range doc.Paths.Map() {
		if !strings.HasPrefix(path, "/v1/") {
			t.Errorf("%s: every path starts with /v1/", path)
		}
		want := ""
		for _, r := range securityRules {
			if strings.HasPrefix(path, r.prefix) {
				want = r.scheme
				break
			}
		}
		if want == "" {
			t.Errorf("%s: not in an endpoint group (auth, ref, me, customer, driver, admin)", path)
		}

		for method, op := range item.Operations() {
			name := method + " " + path
			if !operationID.MatchString(op.OperationID) {
				t.Errorf("%s: operationId %q must be lowerCamelCase", name, op.OperationID)
			}
			if op.Summary == "" {
				t.Errorf("%s: needs a summary", name)
			}
			if len(op.Tags) == 0 {
				t.Errorf("%s: needs a tag", name)
			}
			for _, tag := range op.Tags {
				if !tags[tag] {
					t.Errorf("%s: tag %q is not declared at the top of the contract", name, tag)
				}
			}
			if stage, _ := op.Extensions["x-stage"].(string); !stages[stage] {
				t.Errorf("%s: x-stage must be one of L, S-notify, S-live, S-card", name)
			}

			got := effectiveSecurity(doc, op)
			if got != want {
				t.Errorf("%s: security is %q, want %q", name, got, want)
			}
			if got != "public" && op.Responses.Value("401") == nil {
				t.Errorf("%s: a protected operation must document 401", name)
			}
			if !has2xx(op) {
				t.Errorf("%s: needs a 2xx response", name)
			}
			if idem, _ := op.Extensions["x-idempotency"].(string); idem == "required" && !hasHeader(op, "Idempotency-Key") {
				t.Errorf("%s: x-idempotency is required but the Idempotency-Key header is missing", name)
			}
		}
	}

	seen := map[*openapi3.Schema]bool{}
	for name, ref := range doc.Components.Schemas {
		checkSchema(t, "components.schemas."+name, ref, seen)
	}
}

func effectiveSecurity(doc *openapi3.T, op *openapi3.Operation) string {
	reqs := doc.Security
	if op.Security != nil {
		reqs = *op.Security
	}
	if len(reqs) == 0 {
		return "public"
	}
	for scheme := range reqs[0] {
		return scheme
	}
	return "public"
}

func has2xx(op *openapi3.Operation) bool {
	for code := range op.Responses.Map() {
		if strings.HasPrefix(code, "2") {
			return true
		}
	}
	return false
}

func hasHeader(op *openapi3.Operation, name string) bool {
	for _, p := range op.Parameters {
		if p.Value != nil && p.Value.In == "header" && strings.EqualFold(p.Value.Name, name) {
			return true
		}
	}
	return false
}

// checkSchema enforces snake_case property names and keeps floats away from money: only
// coordinates and ratings may be `number`; amounts use the Money schema (integer cents).
func checkSchema(t *testing.T, where string, ref *openapi3.SchemaRef, seen map[*openapi3.Schema]bool) {
	if ref == nil || ref.Value == nil || seen[ref.Value] {
		return
	}
	s := ref.Value
	seen[s] = true
	for prop, child := range s.Properties {
		if !snakeCase.MatchString(prop) {
			t.Errorf("%s.%s: property names are snake_case", where, prop)
		}
		if child.Value != nil && child.Value.Type != nil && child.Value.Type.Is("number") && !numberFields[prop] {
			t.Errorf("%s.%s: `number` is only for coordinates and ratings; money is Money (integer cents)", where, prop)
		}
		checkSchema(t, where+"."+prop, child, seen)
	}
	checkSchema(t, where+"[]", s.Items, seen)
	for _, refs := range []openapi3.SchemaRefs{s.AllOf, s.OneOf, s.AnyOf} {
		for _, r := range refs {
			checkSchema(t, where, r, seen)
		}
	}
}
