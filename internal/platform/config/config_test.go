package config

import (
	"strings"
	"testing"
	"time"
)

// localEnv mirrors .env.example.
func localEnv() map[string]string {
	return map[string]string{
		"APP_ENV":                 "local",
		"CORE_DATABASE_URL":       "postgres://postgres:postgres@localhost:5432/msr_core?sslmode=disable",
		"AUTH_OTP_MODE":           "bypass",
		"AUTH_OTP_BYPASS_CODE":    "1234",
		"AUTH_JWT_SIGNING_KEY":    "kg6C7YKKLO09gjmyzS2ZFg9/pNg+pBIBjc8VWPSMLgw=",
		"CRYPTO_FIELD_KEYS":       "dev1:HwHQBGb29vSmUpAUcyroFSgyuRVlzcj+87FUR95COgU=",
		"CRYPTO_FIELD_ACTIVE_KEY": "dev1",
		"CRYPTO_BLIND_INDEX_KEY":  "iYdnFPBGoIzYupEDhGkCQ9Y4zPVom5OsKOOiIX14h7Y=",
	}
}

func getter(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestLoadLocalDefaults(t *testing.T) {
	c, err := Load(getter(localEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if c.Auth.OTPMode != OTPBypass || c.Auth.OTPBypassCode != "1234" || c.Auth.AccessTTL != 15*time.Minute ||
		c.HTTPAddr != ":8080" || c.Auth.SigningKey == nil || len(c.Crypto.FieldKeys["dev1"]) != 32 {
		t.Fatalf("unexpected config: %+v", c)
	}
}

// AUTH-12: the server must refuse to start with OTP bypass in production.
func TestAUTH12_BypassRefusedInProduction(t *testing.T) {
	env := localEnv()
	env["APP_ENV"] = "production"
	_, err := Load(getter(env))
	if err == nil || !strings.Contains(err.Error(), "bypass is not allowed in production") {
		t.Fatalf("want the production bypass refusal, got %v", err)
	}
}

func TestOTPModeMustBeChosenInStaging(t *testing.T) {
	env := localEnv()
	env["APP_ENV"] = "staging"
	delete(env, "AUTH_OTP_MODE")
	if _, err := Load(getter(env)); err == nil || !strings.Contains(err.Error(), "AUTH_OTP_MODE") {
		t.Fatalf("want AUTH_OTP_MODE error, got %v", err)
	}
}

func TestDevelopmentKeysRefusedOutsideLocal(t *testing.T) {
	env := localEnv()
	env["APP_ENV"] = "staging"
	if _, err := Load(getter(env)); err == nil || !strings.Contains(err.Error(), "public development key") {
		t.Fatalf("want dev-key refusal, got %v", err)
	}
}

func TestMissingAndInvalidValuesAreAllReported(t *testing.T) {
	env := localEnv()
	delete(env, "CORE_DATABASE_URL")
	env["AUTH_JWT_SIGNING_KEY"] = "short"
	env["AUTH_OTP_BYPASS_CODE"] = "12"
	env["CRYPTO_FIELD_ACTIVE_KEY"] = "missing"
	_, err := Load(getter(env))
	if err == nil {
		t.Fatal("want errors")
	}
	for _, want := range []string{"CORE_DATABASE_URL is required", "AUTH_JWT_SIGNING_KEY must be 32 bytes", "AUTH_OTP_BYPASS_CODE", "CRYPTO_FIELD_ACTIVE_KEY must name"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

func TestObjectStoreNeedsRealSettingsOutsideLocal(t *testing.T) {
	env := localEnv()
	c, err := Load(getter(env))
	if err != nil || c.ObjectStore.Endpoint != "localhost:9000" || c.ObjectStore.PublicEndpoint != "localhost:9000" || c.ObjectStore.Bucket != "icarri-private" {
		t.Fatalf("local defaults: %+v %v", c.ObjectStore, err)
	}
	env["APP_ENV"] = "staging"
	env["AUTH_OTP_MODE"] = "bypass"
	_, err = Load(getter(env))
	for _, want := range []string{"OBJECT_STORE_ENDPOINT", "OBJECT_STORE_ACCESS_KEY", "OBJECT_STORE_SECRET_KEY", "OBJECT_STORE_USE_SSL"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("staging without %s: %v", want, err)
		}
	}
}

func TestServiceTokenOutsideLocal(t *testing.T) {
	env := localEnv()
	if c, err := Load(getter(env)); err != nil || c.Payments.Token != DevServiceToken || c.Payments.URL != "http://localhost:8090" {
		t.Fatalf("local defaults: %+v %v", c.Payments, err)
	}
	env["APP_ENV"] = "staging"
	env["INTERNAL_SERVICE_TOKEN"] = DevServiceToken
	if _, err := Load(getter(env)); err == nil || !strings.Contains(err.Error(), "public development token") {
		t.Fatalf("staging with the dev token: %v", err)
	}
}

func TestLoadPayments(t *testing.T) {
	env := localEnv()
	env["PAYMENTS_DATABASE_URL"] = "postgres://postgres:postgres@localhost:5432/msr_payments?sslmode=disable"
	c, err := LoadPayments(getter(env))
	if err != nil || c.HTTPAddr != ":8090" || c.CardProvider != "fake" || c.ServiceToken != DevServiceToken || c.Crypto.BlindIndexKey == nil {
		t.Fatalf("local: %+v %v", c, err)
	}
	env["APP_ENV"] = "production"
	env["AUTH_OTP_MODE"] = "sms"
	_, err = LoadPayments(getter(env))
	for _, want := range []string{"CARD_PROVIDER=fake is not allowed in production", "INTERNAL_SERVICE_TOKEN", "public development key"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("production: want %q in %v", want, err)
		}
	}
	delete(env, "PAYMENTS_DATABASE_URL")
	if _, err := LoadPayments(getter(env)); err == nil || !strings.Contains(err.Error(), "PAYMENTS_DATABASE_URL is required") {
		t.Errorf("missing database: %v", err)
	}
}
