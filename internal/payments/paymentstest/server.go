// Package paymentstest runs the real Payments service, on an in-memory ledger, behind a test HTTP
// server. Other programs' tests (the Core API's end-to-end tests) call it with the generated
// client, so every call crosses the proto contract and the service credential, as in production.
package paymentstest

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/icarri/icarri-backend/internal/payments"
	"github.com/icarri/icarri-backend/internal/payments/service/servicetest"
	"github.com/icarri/icarri-backend/internal/platform/audit"
)

// Token is the service credential the test server accepts.
const Token = "test-service-token"

// Server is a running Payments service.
type Server struct {
	URL   string
	Repo  *servicetest.Repository // the ledger, for arranging state finance or staff would set
	Audit *audit.Memory           // staff actions the service recorded
	Mod   *payments.Module        // the service itself, for running its jobs
	srv   *httptest.Server
	last  url.Values // the last notification sent
}

// Start runs the service until the test ends.
func Start(t testing.TB, cipher payments.Cipher) *Server {
	t.Helper()
	repo := servicetest.NewRepository()
	s := &Server{Repo: repo, Audit: &audit.Memory{}}
	mod := payments.NewWithRepository(repo, payments.Deps{
		Config: payments.DefaultConfig(), Cipher: cipher, ServiceToken: Token,
		PublicURL: "http://payments.test", Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Audit: s.Audit,
	})
	s.Mod = mod
	s.srv = httptest.NewServer(mod.Handler())
	t.Cleanup(s.srv.Close)
	s.URL = s.srv.URL
	return s
}

// Client is an HTTP client for the server.
func (s *Server) Client() *http.Client { return s.srv.Client() }

var hiddenField = regexp.MustCompile(`<input type="hidden" name="([a-z_]+)" value="([^"]*)">`)

// Checkout opens a top-up's checkout page and presses Pay (or Fail), as the customer would in the
// browser view, which sends the provider's signed notification to the webhook. It returns the
// webhook's status code.
func (s *Server) Checkout(t testing.TB, checkoutURL string, pay bool) int {
	t.Helper()
	page, err := s.Client().Get(s.URL + strings.TrimPrefix(checkoutURL, "http://payments.test"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(page.Body)
	page.Body.Close()
	forms := strings.Split(string(body), "<form")
	if page.StatusCode != http.StatusOK || len(forms) != 3 {
		t.Fatalf("checkout page: %d\n%s", page.StatusCode, body)
	}
	form := forms[1] // Pay
	if !pay {
		form = forms[2]
	}
	s.last = url.Values{}
	for _, m := range hiddenField.FindAllStringSubmatch(form, -1) {
		s.last.Set(m[1], m[2])
	}
	return s.notify(t)
}

// Repeat sends the last notification again, as providers do when they retry.
func (s *Server) Repeat(t testing.TB) int {
	t.Helper()
	return s.notify(t)
}

func (s *Server) notify(t testing.TB) int {
	t.Helper()
	res, err := s.Client().PostForm(s.URL+"/webhooks/fake", s.last)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}
