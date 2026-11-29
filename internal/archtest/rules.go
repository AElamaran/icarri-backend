// Package archtest enforces the module boundaries of the backend. The rules
// below are checked against every Go file in the module by
// boundaries_test.go, so a forbidden import fails `go test ./...` and CI.
//
// The boundaries, in short (see docs/adr/0001-modular-monolith-and-services.md):
//
//   - platform is the shared kernel and imports no module or service.
//   - A Core API module may import platform and other Core API modules (their
//     root package only; Go's internal/ rule already hides each module's
//     internal/store). It never imports a service: it calls Payments,
//     Notifications and Realtime over the network through generated clients.
//   - A service (payments, notifications, realtime) imports only platform and
//     itself.
//   - cmd/<binary> wires in only the modules listed for it in Binaries.
//   - Code outside internal/ and cmd/ (db, generated code) imports no module.
//
// Adding a directory under internal/ or cmd/ fails the test until it is
// classified here, so every new module gets a conscious decision.
package archtest

import (
	"fmt"
	"slices"
	"strings"
)

// Kind is what a top-level package under internal/ is.
type Kind int

const (
	KindUnknown    Kind = iota
	KindPlatform        // the shared kernel
	KindCoreModule      // a domain module served by the Core API
	KindService         // a separately deployed service with its own database role
	KindTool            // test-only helpers, such as this package
)

func (k Kind) String() string {
	switch k {
	case KindPlatform:
		return "platform"
	case KindCoreModule:
		return "core module"
	case KindService:
		return "service"
	case KindTool:
		return "tool"
	default:
		return "unknown"
	}
}

// Modules classifies every directory directly under internal.
var Modules = map[string]Kind{
	"platform": KindPlatform,

	"identity": KindCoreModule,
	"profile":  KindCoreModule,
	"fleet":    KindCoreModule,
	"trips":    KindCoreModule,
	"dispatch": KindCoreModule,
	"tracking": KindCoreModule,
	"reviews":  KindCoreModule,
	"chat":     KindCoreModule,
	"activity": KindCoreModule,
	"wallet":   KindCoreModule, // the money screens; calls the payments service

	"payments":      KindService,
	"notifications": KindService,
	"realtime":      KindService,

	"archtest": KindTool,
}

// Binaries lists, for each planned directory under cmd, the modules it
// may wire in. A binary may always import platform.
var Binaries = map[string][]string{
	"core-api":      {"identity", "profile", "fleet", "trips", "dispatch", "tracking", "reviews", "chat", "activity", "wallet"},
	"payments":      {"payments"},
	"notifications": {"notifications"},
	"realtime":      {"realtime"},
	"devdb":         {}, // local database tool: platform only
}

// unit is the top-level owner of a package path relative to the Go module
// root: area is "internal", "cmd" or "" (anything else), and name is the first
// directory below internal/ or cmd/.
type unit struct {
	area string
	name string
}

func unitOf(rel string) unit {
	parts := strings.Split(rel, "/")
	if len(parts) >= 2 && (parts[0] == "internal" || parts[0] == "cmd") {
		return unit{area: parts[0], name: parts[1]}
	}
	return unit{}
}

// Check reports whether the package at from may import the package at to.
// Both are slash-separated paths relative to the backend Go module root, such
// as "internal/trips" or "cmd/core-api". Imports from outside the module are
// not this package's concern and are never passed in.
func Check(from, to string) error {
	src, dst := unitOf(from), unitOf(to)

	if dst.area == "cmd" {
		return fmt.Errorf("%s imports %s: nothing may import a cmd/ package", from, to)
	}
	if dst.area != "internal" {
		return nil // db, generated code and other shared packages
	}
	dstKind, ok := Modules[dst.name]
	if !ok {
		return fmt.Errorf("%s imports %s: internal/%s is not classified in archtest.Modules", from, to, dst.name)
	}
	if src == dst {
		return checkLayers(from, to)
	}
	// Other modules are reached only through their root package (module.go), never through
	// their handler, service or repository. Platform packages are shared by everyone.
	if dstKind != KindPlatform && dstKind != KindTool && to != "internal/"+dst.name {
		return fmt.Errorf("%s imports %s: use the module's public API in internal/%s, not its layers", from, to, dst.name)
	}

	switch src.area {
	case "cmd":
		allowed, ok := Binaries[src.name]
		if !ok {
			return fmt.Errorf("%s: cmd/%s is not listed in archtest.Binaries", from, src.name)
		}
		if dstKind == KindPlatform || slices.Contains(allowed, dst.name) {
			return nil
		}
		return fmt.Errorf("%s imports %s: cmd/%s may only wire in %v and platform", from, to, src.name, allowed)
	case "internal":
		// handled below
	default:
		return fmt.Errorf("%s imports %s: only internal/ and cmd/ packages may import a module", from, to)
	}

	srcKind, ok := Modules[src.name]
	if !ok {
		return fmt.Errorf("%s: internal/%s is not classified in archtest.Modules", from, src.name)
	}
	if dstKind == KindTool && srcKind != KindTool {
		return fmt.Errorf("%s imports %s: %s is test-only", from, to, dst.name)
	}

	switch srcKind {
	case KindTool:
		return nil
	case KindPlatform:
		return fmt.Errorf("%s imports %s: platform is the shared kernel and must not depend on a %s", from, to, dstKind)
	case KindCoreModule:
		if dstKind == KindPlatform || dstKind == KindCoreModule {
			return nil
		}
		return fmt.Errorf("%s imports %s: a core module reaches the %s service only through its generated network client", from, to, dst.name)
	case KindService:
		if dstKind == KindPlatform {
			return nil
		}
		return fmt.Errorf("%s imports %s: the %s service may only import platform and itself", from, to, src.name)
	}
	return fmt.Errorf("%s imports %s: no rule for a %s", from, to, srcKind)
}

// Layers inside a module: handler (HTTP) → service (business rules) → repository (SQL).
const (
	layerRoot       = "module root"
	layerHandler    = "handler"
	layerService    = "service"
	layerRepository = "repository"
	layerOther      = "other"
)

func layerOf(path string) string {
	parts := strings.Split(path, "/")
	if len(parts) < 3 {
		return layerRoot
	}
	switch {
	case parts[2] == "handler":
		return layerHandler
	case parts[2] == "service":
		return layerService
	case parts[2] == "internal" && len(parts) > 3 && parts[3] == "repository":
		return layerRepository
	}
	return layerOther
}

// checkLayers enforces the direction of calls inside one module. The module root wires the
// layers together, so it may import all of them.
func checkLayers(from, to string) error {
	if !strings.HasPrefix(from, "internal/") {
		return nil
	}
	src, dst := layerOf(from), layerOf(to)
	forbidden := map[string][]string{
		layerHandler:    {layerRepository},
		layerService:    {layerHandler, layerRoot},
		layerRepository: {layerHandler, layerService, layerRoot},
	}
	if slices.Contains(forbidden[src], dst) {
		return fmt.Errorf("%s imports %s: a %s must not depend on the %s (handler → service → repository)", from, to, src, dst)
	}
	return nil
}
