package contracts

import _ "embed"

// OpenAPI is the bundled HTTP contract. The Core API validates every request against it, so the
// running server and the contract can't disagree.
//
//go:embed openapi/openapi.yaml
var OpenAPI []byte
