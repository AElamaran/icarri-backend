package config

import (
	"errors"
	"log/slog"
	"strings"
	"time"
)

// Payments is everything the Payments service needs to start.
type Payments struct {
	Env             string
	HTTPAddr        string
	ShutdownTimeout time.Duration
	LogLevel        slog.Level
	LogFormat       string

	DatabaseURL  string
	PublicURL    string // where the apps reach the service's checkout pages
	ServiceToken string // the credential the Core API presents
	CardProvider string // fake (PayHere comes later)
	Crypto       Crypto // bank account numbers
	JobsEnabled  bool   // run background jobs (weekly payouts) in this instance (ADR 0008)
}

// IsProductionLike is true for staging and production.
func (c Payments) IsProductionLike() bool { return c.Env == EnvStaging || c.Env == EnvProduction }

// LoadPayments reads the Payments service configuration through getenv.
func LoadPayments(getenv func(string) string) (Payments, error) {
	r := reader{get: getenv}
	c := Payments{
		Env:             r.str("APP_ENV", EnvLocal),
		HTTPAddr:        r.str("PAYMENTS_HTTP_ADDR", ":8090"),
		ShutdownTimeout: r.duration("HTTP_SHUTDOWN_TIMEOUT", 20*time.Second),
		LogFormat:       r.str("LOG_FORMAT", "json"),
		DatabaseURL:     r.required("PAYMENTS_DATABASE_URL"),
		PublicURL:       r.str("PAYMENTS_PUBLIC_URL", "http://localhost:8090"),
		CardProvider:    r.str("CARD_PROVIDER", "fake"),
	}
	c.LogLevel = r.level("LOG_LEVEL", slog.LevelInfo)
	jobsOn := r.str("JOBS_ENABLED", "true")
	r.check(jobsOn == "true" || jobsOn == "false", "JOBS_ENABLED must be true or false")
	c.JobsEnabled = jobsOn == "true"
	c.ServiceToken = r.serviceToken(c.Env)
	c.Crypto = r.crypto()

	r.check(c.Env == EnvLocal || c.Env == EnvTest || c.Env == EnvStaging || c.Env == EnvProduction,
		"APP_ENV must be local, test, staging or production")
	r.check(c.LogFormat == "json" || c.LogFormat == "text", "LOG_FORMAT must be json or text")
	r.check(c.CardProvider == "fake", "CARD_PROVIDER must be fake (PayHere is not implemented yet)")
	r.check(!(c.Env == EnvProduction && c.CardProvider == "fake"), "CARD_PROVIDER=fake is not allowed in production")
	r.check(strings.HasPrefix(c.PublicURL, "http://") || strings.HasPrefix(c.PublicURL, "https://"), "PAYMENTS_PUBLIC_URL must be an http(s) URL")
	r.refuseDevKeys(c.Env, c.Crypto)

	if len(r.errs) > 0 {
		return Payments{}, errors.New("config: " + strings.Join(r.errs, "; "))
	}
	return c, nil
}
