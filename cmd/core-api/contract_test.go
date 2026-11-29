package main

import (
	"sort"
	"strings"
	"testing"
)

// TestSignedInOperationsDeclareTheGuards fails if a signed-in operation leaves out the answers
// the route guards can give on any request: 401 (no token, or the session has ended) and 403
// (wrong role, suspended account).
func TestSignedInOperationsDeclareTheGuards(t *testing.T) {
	a := newApp(t)
	doc := a.contract.Doc()
	var missing []string
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			sec := doc.Security
			if op.Security != nil {
				sec = *op.Security
			}
			// Logout runs only the token check, not the session and role guards.
			if len(sec) == 0 || strings.HasPrefix(path, "/v1/auth/") || strings.HasPrefix(path, "/v1/admin/auth/") {
				continue
			}
			for _, status := range []string{"401", "403"} {
				if op.Responses.Value(status) == nil {
					missing = append(missing, method+" "+path+" "+status)
				}
			}
		}
	}
	sort.Strings(missing)
	for _, m := range missing {
		t.Error("missing response:", m)
	}
}
