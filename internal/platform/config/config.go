// Package config loads the Core API's settings from environment variables (12-factor). In local
// development a .env file fills in variables that aren't set; see .env.example for every setting.
//
// Load refuses unsafe combinations, so a mistake stops the server at start-up instead of running:
// OTP bypass in production (ADR 0005, AUTH-12) and the public development keys outside local/test.
package config

import (
	"bufio"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"time"
)

// Environments.
const (
	EnvLocal      = "local"
	EnvTest       = "test"
	EnvStaging    = "staging"
	EnvProduction = "production"
)

// OTP modes.
const (
	OTPBypass = "bypass"
	OTPSMS    = "sms"
)

// Config is everything the Core API needs to start.
type Config struct {
	Env             string
	HTTPAddr        string
	ShutdownTimeout time.Duration
	LogLevel        slog.Level
	LogFormat       string // json or text

	CoreDatabaseURL string
	RedisURL        string
	JobsEnabled     bool // run background jobs in this instance (ADR 0008)

	Auth        Auth
	Crypto      Crypto
	ObjectStore ObjectStore
	Payments    PaymentsClient
}

// PaymentsClient is how the Core API reaches the Payments service.
type PaymentsClient struct {
	URL   string // such as http://localhost:8090
	Token string // the service credential (INTERNAL_SERVICE_TOKEN)
}

// DevServiceToken is the public development service credential in .env.example. It is refused
// in staging and production.
const DevServiceToken = "icarri-local-service-token"

// ObjectStore locates the private bucket for documents and photos (MinIO locally, R2 in the cloud).
type ObjectStore struct {
	Endpoint       string // host:port the server reaches
	PublicEndpoint string // host:port the apps reach; signed upload URLs point here
	AccessKey      string
	SecretKey      string
	Bucket         string
	Region         string
	UseSSL         bool
}

// Auth holds sign-in and token settings.
type Auth struct {
	OTPMode         string
	OTPBypassCode   string
	SigningKey      ed25519.PrivateKey
	Issuer          string
	AccessTTL       time.Duration
	RefreshTTL      time.Duration
	SessionTTL      time.Duration // absolute lifetime of a user session
	StaffAccessTTL  time.Duration
	StaffRefreshTTL time.Duration
}

// Crypto holds the keys for personal data.
type Crypto struct {
	FieldKeys      map[string][]byte // key id -> 32-byte AES key
	ActiveFieldKey string
	BlindIndexKey  []byte
}

// IsProductionLike is true for staging and production.
func (c Config) IsProductionLike() bool { return c.Env == EnvStaging || c.Env == EnvProduction }

// devKeyFingerprints are SHA-256 hashes of the public keys in .env.example.
var devKeyFingerprints = fingerprints(
	"kg6C7YKKLO09gjmyzS2ZFg9/pNg+pBIBjc8VWPSMLgw=",
	"HwHQBGb29vSmUpAUcyroFSgyuRVlzcj+87FUR95COgU=",
	"iYdnFPBGoIzYupEDhGkCQ9Y4zPVom5OsKOOiIX14h7Y=",
)

func fingerprints(keys ...string) map[string]bool {
	m := map[string]bool{}
	for _, k := range keys {
		raw, _ := base64.StdEncoding.DecodeString(k)
		m[fingerprint(raw)] = true
	}
	return m
}

func fingerprint(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

var bypassCode = regexp.MustCompile(`^[0-9]{4,6}$`)

// Load reads the configuration through getenv (os.Getenv in production code).
func Load(getenv func(string) string) (Config, error) {
	r := reader{get: getenv}
	c := Config{
		Env:             r.str("APP_ENV", EnvLocal),
		HTTPAddr:        r.str("HTTP_ADDR", ":8080"),
		ShutdownTimeout: r.duration("HTTP_SHUTDOWN_TIMEOUT", 20*time.Second),
		LogFormat:       r.str("LOG_FORMAT", "json"),
		CoreDatabaseURL: r.required("CORE_DATABASE_URL"),
		RedisURL:        r.str("REDIS_URL", "redis://localhost:6379/0"),
	}
	c.LogLevel = r.level("LOG_LEVEL", slog.LevelInfo)
	jobsOn := r.str("JOBS_ENABLED", "true")
	r.check(jobsOn == "true" || jobsOn == "false", "JOBS_ENABLED must be true or false")
	c.JobsEnabled = jobsOn == "true"

	defaultOTP := OTPBypass
	if c.Env == EnvStaging || c.Env == EnvProduction {
		defaultOTP = "" // must be chosen explicitly
	}
	c.Auth = Auth{
		OTPMode:         r.str("AUTH_OTP_MODE", defaultOTP),
		OTPBypassCode:   r.str("AUTH_OTP_BYPASS_CODE", "1234"),
		Issuer:          r.str("AUTH_JWT_ISSUER", "icarri-core-api"),
		AccessTTL:       r.duration("AUTH_ACCESS_TTL", 15*time.Minute),
		RefreshTTL:      r.duration("AUTH_REFRESH_TTL", 30*24*time.Hour),
		SessionTTL:      r.duration("AUTH_SESSION_TTL", 60*24*time.Hour),
		StaffAccessTTL:  r.duration("AUTH_STAFF_ACCESS_TTL", 10*time.Minute),
		StaffRefreshTTL: r.duration("AUTH_STAFF_REFRESH_TTL", 12*time.Hour),
	}
	seed := r.base64Key("AUTH_JWT_SIGNING_KEY")
	if seed != nil {
		c.Auth.SigningKey = ed25519.NewKeyFromSeed(seed)
	}

	c.Crypto = r.crypto()
	c.Payments = PaymentsClient{URL: r.str("PAYMENTS_URL", "http://localhost:8090"), Token: r.serviceToken(c.Env)}

	// Local MinIO has fixed, public development credentials (compose.yaml), like the local database.
	localStore := func(name, def string) string {
		if c.IsProductionLike() {
			return r.required(name)
		}
		return r.str(name, def)
	}
	c.ObjectStore = ObjectStore{
		Endpoint:  localStore("OBJECT_STORE_ENDPOINT", "localhost:9000"),
		AccessKey: localStore("OBJECT_STORE_ACCESS_KEY", "icarri"),
		SecretKey: localStore("OBJECT_STORE_SECRET_KEY", "icarri-local-only"),
		Bucket:    r.str("OBJECT_STORE_BUCKET", "icarri-private"),
		Region:    r.str("OBJECT_STORE_REGION", "auto"),
		UseSSL:    r.str("OBJECT_STORE_USE_SSL", "false") == "true",
	}
	c.ObjectStore.PublicEndpoint = r.str("OBJECT_STORE_PUBLIC_ENDPOINT", c.ObjectStore.Endpoint)
	r.check(!c.IsProductionLike() || c.ObjectStore.UseSSL, "OBJECT_STORE_USE_SSL must be true in "+c.Env)

	r.check(c.Env == EnvLocal || c.Env == EnvTest || c.Env == EnvStaging || c.Env == EnvProduction,
		"APP_ENV must be local, test, staging or production")
	r.check(c.LogFormat == "json" || c.LogFormat == "text", "LOG_FORMAT must be json or text")
	r.check(c.Auth.OTPMode == OTPBypass || c.Auth.OTPMode == OTPSMS, "AUTH_OTP_MODE must be bypass or sms")
	r.check(!(c.Env == EnvProduction && c.Auth.OTPMode == OTPBypass),
		"AUTH_OTP_MODE=bypass is not allowed in production (ADR 0005)")
	r.check(c.Auth.OTPMode != OTPSMS, "AUTH_OTP_MODE=sms is not implemented yet; use bypass outside production")
	r.check(bypassCode.MatchString(c.Auth.OTPBypassCode), "AUTH_OTP_BYPASS_CODE must be 4 to 6 digits")
	r.refuseDevKeys(c.Env, c.Crypto, seed)

	if len(r.errs) > 0 {
		return Config{}, errors.New("config: " + strings.Join(r.errs, "; "))
	}
	return c, nil
}

// LoadDotEnv sets variables from a KEY=VALUE file that aren't already set. It is a convenience
// for local development; a missing file is not an error.
func LoadDotEnv(path string) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.Trim(strings.TrimSpace(v), `"'`)
		if _, set := os.LookupEnv(k); !set {
			if err := os.Setenv(k, v); err != nil {
				return err
			}
		}
	}
	return s.Err()
}

// crypto reads the personal data keys.
func (r *reader) crypto() Crypto {
	c := Crypto{
		FieldKeys:      r.keyRing("CRYPTO_FIELD_KEYS"),
		ActiveFieldKey: r.required("CRYPTO_FIELD_ACTIVE_KEY"),
		BlindIndexKey:  r.base64Key("CRYPTO_BLIND_INDEX_KEY"),
	}
	if c.ActiveFieldKey != "" {
		_, ok := c.FieldKeys[c.ActiveFieldKey]
		r.check(ok, "CRYPTO_FIELD_ACTIVE_KEY must name a key in CRYPTO_FIELD_KEYS")
	}
	return c
}

// refuseDevKeys fails staging and production that use a public development key.
func (r *reader) refuseDevKeys(env string, c Crypto, more ...[]byte) {
	if env != EnvStaging && env != EnvProduction {
		return
	}
	keys := append([][]byte{c.BlindIndexKey}, more...)
	for _, k := range c.FieldKeys {
		keys = append(keys, k)
	}
	for _, k := range keys {
		if k != nil && devKeyFingerprints[fingerprint(k)] {
			r.errs = append(r.errs, "a public development key from .env.example is set; use real secrets in "+env)
			return
		}
	}
}

// serviceToken reads the credential the Core API and the services share. Locally it defaults to
// the public development token; staging and production must set their own.
func (r *reader) serviceToken(env string) string {
	if env == EnvStaging || env == EnvProduction {
		t := r.required("INTERNAL_SERVICE_TOKEN")
		r.check(t != DevServiceToken, "INTERNAL_SERVICE_TOKEN is the public development token; use a real secret in "+env)
		r.check(t == "" || len(t) >= 32, "INTERNAL_SERVICE_TOKEN must be at least 32 characters")
		return t
	}
	return r.str("INTERNAL_SERVICE_TOKEN", DevServiceToken)
}

type reader struct {
	get  func(string) string
	errs []string
}

func (r *reader) check(ok bool, msg string) {
	if !ok {
		r.errs = append(r.errs, msg)
	}
}

func (r *reader) str(name, def string) string {
	if v := strings.TrimSpace(r.get(name)); v != "" {
		return v
	}
	return def
}

func (r *reader) required(name string) string {
	v := strings.TrimSpace(r.get(name))
	if v == "" {
		r.errs = append(r.errs, name+" is required")
	}
	return v
}

func (r *reader) duration(name string, def time.Duration) time.Duration {
	v := strings.TrimSpace(r.get(name))
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		r.errs = append(r.errs, name+" must be a positive duration such as 15m")
		return def
	}
	return d
}

func (r *reader) level(name string, def slog.Level) slog.Level {
	v := strings.TrimSpace(r.get(name))
	if v == "" {
		return def
	}
	var l slog.Level
	if err := l.UnmarshalText([]byte(v)); err != nil {
		r.errs = append(r.errs, name+" must be debug, info, warn or error")
		return def
	}
	return l
}

func (r *reader) base64Key(name string) []byte {
	v := r.required(name)
	if v == "" {
		return nil
	}
	b, err := base64.StdEncoding.DecodeString(v)
	if err != nil || len(b) != 32 {
		r.errs = append(r.errs, name+" must be 32 bytes, base64-encoded")
		return nil
	}
	return b
}

// keyRing parses "id1:base64,id2:base64".
func (r *reader) keyRing(name string) map[string][]byte {
	ring := map[string][]byte{}
	v := r.required(name)
	if v == "" {
		return ring
	}
	for _, part := range strings.Split(v, ",") {
		id, k, ok := strings.Cut(strings.TrimSpace(part), ":")
		b, err := base64.StdEncoding.DecodeString(k)
		if !ok || id == "" || err != nil || len(b) != 32 {
			r.errs = append(r.errs, name+" entries must be id:base64 with a 32-byte key")
			continue
		}
		ring[id] = b
	}
	return ring
}
