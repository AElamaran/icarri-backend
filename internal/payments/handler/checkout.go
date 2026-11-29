package handler

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/icarri/icarri-backend/internal/payments/service"
)

// FakeCheckout stands in for the card provider outside production (spec PAY): its page offers
// "Pay" and "Fail", and its notification is signed like a real provider's, so the webhook path
// that credits wallets is the one PayHere will use. The real provider replaces it with no change
// to the apps or the Core API.
type FakeCheckout struct {
	baseURL string // where the apps reach this service, such as http://localhost:8090
	secret  []byte // signs notifications, so only this page can confirm a payment
	svc     *service.Service
	log     *slog.Logger
}

// NewFakeCheckout returns the fake provider. Call Bind before serving.
func NewFakeCheckout(baseURL string, secret []byte) *FakeCheckout {
	return &FakeCheckout{baseURL: strings.TrimRight(baseURL, "/"), secret: secret}
}

// Bind gives the provider the service its notifications go to.
func (f *FakeCheckout) Bind(svc *service.Service, log *slog.Logger) { f.svc, f.log = svc, log }

// Name is stored as the payment intent's provider.
func (f *FakeCheckout) Name() string { return "FAKE" }

// URL is the checkout page for a payment intent.
func (f *FakeCheckout) URL(ref string) string {
	return f.baseURL + "/fake-checkout/" + url.PathEscape(ref)
}

// Routes adds the checkout page and the webhook.
func (f *FakeCheckout) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /fake-checkout/{ref}", f.page)
	mux.HandleFunc("POST /webhooks/fake", f.webhook)
}

// Sign signs a notification's fields, as the provider's merchant secret does.
func (f *FakeCheckout) Sign(order, status, amountCents, currency, paymentID string) string {
	m := hmac.New(sha256.New, f.secret)
	m.Write([]byte(strings.Join([]string{order, status, amountCents, currency, paymentID}, "|")))
	return hex.EncodeToString(m.Sum(nil))
}

var pageTemplate = template.Must(template.New("checkout").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Test checkout</title>
<style>
 body{font-family:system-ui,sans-serif;background:#f4f5f7;margin:0;padding:24px 16px;color:#1d2433}
 main{max-width:420px;margin:0 auto;background:#fff;border-radius:12px;padding:24px;box-shadow:0 1px 3px #0002}
 .tag{display:inline-block;background:#fff3cd;color:#7a5b00;border-radius:6px;padding:2px 8px;font-size:13px}
 h1{font-size:28px;margin:16px 0 4px} p{color:#5b6475;margin:0 0 20px}
 button{width:100%;padding:14px;border:0;border-radius:8px;font-size:16px;margin-top:8px;cursor:pointer}
 .pay{background:#1a7f37;color:#fff} .fail{background:#eef0f3;color:#9a1b1b}
</style></head><body><main>
<span class="tag">Test payment: no real money</span>
{{if .Open}}
<h1>{{.Amount}}</h1><p>Wallet top-up {{.Ref}}</p>
<form method="post" action="/webhooks/fake">{{range .Pay}}<input type="hidden" name="{{.Name}}" value="{{.Value}}">{{end}}<button class="pay">Pay</button></form>
<form method="post" action="/webhooks/fake">{{range .Fail}}<input type="hidden" name="{{.Name}}" value="{{.Value}}">{{end}}<button class="fail">Fail</button></form>
{{else}}
<h1>{{.Amount}}</h1><p>This top-up is {{.Status}}. Return to the app.</p>
{{end}}
</main></body></html>`))

var doneTemplate = template.Must(template.New("done").Parse(`<!doctype html><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1"><title>Test checkout</title>
<body style="font-family:system-ui,sans-serif;padding:24px 16px;background:#f4f5f7"><p>{{.}}</p></body>`))

type field struct{ Name, Value string }

func (f *FakeCheckout) fields(ref, status string, t service.TopUp) []field {
	amount, payment := strconv.FormatInt(t.Amount.Cents, 10), "FAKE-"+ref
	return []field{
		{"order_id", ref}, {"status", status}, {"amount_cents", amount}, {"currency", t.Amount.Currency},
		{"payment_id", payment}, {"signature", f.Sign(ref, status, amount, t.Amount.Currency, payment)},
	}
}

func (f *FakeCheckout) page(w http.ResponseWriter, r *http.Request) {
	ref := r.PathValue("ref")
	t, err := f.svc.CheckoutTopUp(r.Context(), ref)
	if err != nil {
		http.Error(w, "This checkout doesn't exist.", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = pageTemplate.Execute(w, map[string]any{
		"Open": t.Status == "PENDING", "Status": strings.ToLower(t.Status), "Ref": ref, "Amount": service.FormatLKR(t.Amount.Cents),
		"Pay": f.fields(ref, "PAID", t), "Fail": f.fields(ref, "FAILED", t),
	})
}

// webhook receives the provider's notification. Repeats are harmless: each is recorded once and
// the wallet is credited once.
func (f *FakeCheckout) webhook(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	v := r.PostForm
	order, status, amount, currency, payment := v.Get("order_id"), v.Get("status"), v.Get("amount_cents"), v.Get("currency"), v.Get("payment_id")
	cents, _ := strconv.ParseInt(amount, 10, 64)
	valid := hmac.Equal([]byte(v.Get("signature")), []byte(f.Sign(order, status, amount, currency, payment)))
	payload, _ := json.Marshal(map[string]string{
		"order_id": order, "status": status, "amount_cents": amount, "currency": currency, "payment_id": payment,
	})
	err := f.svc.HandleNotification(r.Context(), service.Notification{
		Provider: "FAKE", EventKey: order + ":" + status, OrderRef: order, Succeeded: status == "PAID", PaymentID: payment,
		Amount: service.Money{Cents: cents, Currency: currency}, SignatureValid: valid, Payload: payload,
	})
	switch {
	case errors.Is(err, service.ErrInvalidSignature):
		http.Error(w, "invalid signature", http.StatusBadRequest)
		return
	case err != nil:
		f.log.ErrorContext(r.Context(), "payments: fake notification failed", "error", err)
		http.Error(w, "try again", http.StatusServiceUnavailable)
		return
	}
	// The fake page posts from the customer's browser, so answer with a page they can read.
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	msg := "Payment received. Return to the app."
	if status != "PAID" {
		msg = "Payment failed. Return to the app."
	}
	_ = doneTemplate.Execute(w, msg)
}
