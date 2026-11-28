package archtest

import "testing"

func TestCheck(t *testing.T) {
	cases := []struct {
		from, to string
		allowed  bool
	}{
		// Core modules.
		{"internal/trips", "internal/platform", true},
		{"internal/trips", "internal/platform/outbox", true},
		{"internal/trips", "internal/profile", true},
		{"internal/trips/internal/store", "internal/trips", true},
		{"internal/trips", "internal/payments", false},
		{"internal/trips", "internal/notifications", false},
		{"internal/dispatch", "internal/realtime", false},
		{"internal/trips", "internal/archtest", false},

		// Services.
		{"internal/payments", "internal/platform", true},
		{"internal/payments/internal/ledger", "internal/payments", true},
		{"internal/payments", "internal/trips", false},
		{"internal/payments", "internal/notifications", false},
		{"internal/notifications", "internal/profile", false},
		{"internal/realtime", "internal/chat", false},
		{"internal/realtime", "internal/payments", false},

		// Shared kernel.
		{"internal/platform", "internal/identity", false},
		{"internal/platform", "internal/payments", false},
		{"internal/platform/db", "internal/platform/config", true},

		// Binaries.
		{"cmd/core-api", "internal/trips", true},
		{"cmd/core-api", "internal/platform", true},
		{"cmd/core-api", "internal/payments", false},
		{"cmd/payments", "internal/payments", true},
		{"cmd/payments", "internal/trips", false},
		{"cmd/unknown", "internal/trips", false},
		{"internal/trips", "cmd/core-api", false},

		// Layers inside a module: handler → service → repository.
		{"internal/identity/handler", "internal/identity/service", true},
		{"internal/identity/service", "internal/identity/internal/repository", true},
		{"internal/identity", "internal/identity/handler", true},
		{"internal/identity/handler", "internal/identity/internal/repository", false},
		{"internal/identity/service", "internal/identity/handler", false},
		{"internal/identity/internal/repository", "internal/identity/service", false},
		{"internal/identity/service", "internal/identity", false},

		// Other modules only through their root package.
		{"internal/profile/service", "internal/identity", true},
		{"internal/profile/service", "internal/identity/service", false},
		{"internal/profile", "internal/identity/handler", false},
		{"cmd/core-api", "internal/identity/service", false},
		{"cmd/core-api", "internal/platform/httpx", true},

		// Everything else.
		{"db", "internal/platform", false},
		{"gen/msr/payments/v1", "internal/payments", false},
		{"internal/trips", "gen/msr/payments/v1/paymentsv1connect", true},
		{"internal/newthing", "internal/platform", false},
		{"internal/trips", "internal/newthing", false},
	}
	for _, c := range cases {
		err := Check(c.from, c.to)
		if c.allowed && err != nil {
			t.Errorf("Check(%q, %q) = %v, want allowed", c.from, c.to, err)
		}
		if !c.allowed && err == nil {
			t.Errorf("Check(%q, %q) allowed, want an error", c.from, c.to)
		}
	}
}

func TestBinariesOnlyNameKnownModules(t *testing.T) {
	for bin, mods := range Binaries {
		for _, m := range mods {
			if _, ok := Modules[m]; !ok {
				t.Errorf("Binaries[%q] lists %q, which is not in Modules", bin, m)
			}
		}
	}
}
