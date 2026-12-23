package main

import (
	"context"
	"sync"

	"github.com/nwverse/persona/sdk/go/ext"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
	"github.com/nwverse/persona-extensions/extensions/health/internal/intake"
)

const homeUI = "home"

// Options are the compile-time seams used by integration and tests. Production
// leaves them empty until the real feature slices and host capability checks
// are wired; in particular the default Access denies every write.
type Options struct {
	Registry *healthapi.Registry
	Access   healthapi.Access
	Clock    healthapi.Clock
	// Intake and Devices are the trusted feature slices the composition root registered. Nil fails closed with an
	// unavailable result; the program never invents local storage or a default identity for a quick action.
	Intake  *intake.Intake
	Devices *devices.Devices
}

type service struct {
	registry *healthapi.Registry
	access   healthapi.Access
	clock    healthapi.Clock
	intake   *intake.Intake
	devices  *devices.Devices

	mu        sync.RWMutex
	hubLocale string

	quickKnown     bool
	quickSupported bool
}

func newService(options Options) *service {
	svc := &service{
		registry: options.Registry,
		access:   options.Access,
		clock:    options.Clock,
		intake:   options.Intake,
		devices:  options.Devices,
	}
	if svc.access == nil {
		svc.access = healthapi.NoAccess
	}
	if svc.clock == nil {
		svc.clock = healthapi.SystemClock{}
	}
	return svc
}

// Program builds the standalone Health program with only the home route.
func Program() ext.Program { return newService(Options{}).program() }

func (svc *service) program() ext.Program {
	return ext.Program{
		ID:       about.ID,
		Version:  about.Version,
		Manifest: manifest,
		Init:     svc.initialize,
		UI: map[string]ext.Page{
			homeUI: {Render: svc.render, Action: svc.action},
		},
		Shortcuts: svc.quickShortcuts(),
	}
}

func (svc *service) initialize(_ context.Context, init *ext.Init, _ *ext.Hub) (map[string]any, error) {
	locale := ""
	capabilities := []string(nil)
	if init != nil {
		locale = init.Hub.Locale
		capabilities = init.Hub.Capabilities
	}
	svc.mu.Lock()
	svc.hubLocale = locale
	svc.quickKnown = init != nil
	svc.quickSupported = quickCapabilitySupported(capabilities)
	svc.mu.Unlock()
	// No background loop, writer or hub call starts with this package root.
	return nil, nil
}

func (svc *service) hubLanguage() string {
	svc.mu.RLock()
	defer svc.mu.RUnlock()
	return svc.hubLocale
}
