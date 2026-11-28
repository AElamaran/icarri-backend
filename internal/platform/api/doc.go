// Package api holds the Go types generated from the HTTP contract (contracts/openapi). Handlers
// decode requests into these types and encode responses from them, so a field that drifts from the
// contract fails to compile. Never edit types.gen.go; change the contract and run
// `go generate ./...`.
package api

//go:generate go tool oapi-codegen -config oapi.yaml ../../../contracts/openapi/openapi.yaml
