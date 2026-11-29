// Package rpc holds the code generated from contracts/proto (service-to-service contracts) and
// the helpers both sides use: the service credential, the caller's identity passed to the
// service, and the shared error detail.
//
// Generated packages (never edit them; change the .proto and regenerate):
//
//	paymentsv1             messages of msr.payments.v1
//	paymentsv1/paymentsv1connect  connect-go client and handler
package rpc

//go:generate go tool -modfile=../../../tools/go.mod buf lint ../../../contracts/proto
//go:generate go tool -modfile=../../../tools/go.mod buf generate ../../../contracts/proto
