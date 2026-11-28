// Package contracts holds the API contracts of Icarri:
//
//   - openapi/: the HTTP API that the mobile app, the user web app and the admin portal use.
//     Edit the sources in openapi/src; `go generate ./contracts` bundles them into
//     openapi/openapi.yaml, the single file every tool reads (Go server code, app clients,
//     the mock server and the docs). Never edit openapi.yaml by hand.
//   - proto/: the internal API between the Core API and the services.
//
// contract_test.go validates the bundle and enforces the conventions in openapi/README.md.
package contracts

//go:generate go run ./bundle -src openapi/src -out openapi/openapi.yaml
