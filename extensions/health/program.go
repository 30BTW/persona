package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/archive"
	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
	"github.com/nwverse/persona-extensions/extensions/health/internal/intake"
	"github.com/nwverse/persona-extensions/extensions/health/internal/strength"
)

const homeUI = "home"

// Options are the compile-time seams used by integration and tests. Production
// leaves host-specific conversation/task/card adapters nil; those ports fail
// closed until their trusted Manager implementation is available.
type Options struct {
	Registry *healthapi.Registry
	Access   healthapi.Access
	Clock    healthapi.Clock

	Intake   *intake.Intake
	Strength *strength.Strength
	Archive  *archive.Archive
	Devices  *devices.Devices

	Notifier     intake.ReminderNotifier
	LegacyWater  intake.LegacyWater
	DefaultItems []intake.ItemID

	Catalog strength.Catalog
	Media   strength.Media
	Cards   strength.CardProjector

	TellDelivery devices.TellDelivery
	WorkoutTasks devices.WorkoutTaskPort
	DeviceID     string

	// Background enables the runtime-admission probe and the resident
	// loops. Program sets it; focused root tests can inject Qualify and short
	// poll intervals without opening a real hub.
	Background       bool
	Qualify          func(context.Context) error
	TellPollInterval time.Duration
}

type service struct {
	options  Options
	registry *healthapi.Registry
	access   healthapi.Access
	clock    healthapi.Clock

	intake   *intake.Intake
	strength *strength.Strength
	archive  *archive.Archive
	devices  *devices.Devices

	migration     *migrationService
	migrationMode bool

	mu        sync.RWMutex
	hubLocale string
	location  *time.Location

	accessProvided bool
	init           *ext.Init // which contributions are on, for this run
	quickKnown     bool
	quickSupported bool

	lifecycleMu  sync.Mutex
	drainMu      sync.Mutex
	business     ext.DrainGate
	runtimeMu    sync.RWMutex
	runContext   context.Context
	hub          *ext.Hub
	offlineCache *offlineCacheStore
	httpClient   *ext.HubHTTPClient
	loops        *loopGeneration
	loopsPaused  bool
	drainEpoch   uint64

	assembly         uint64
	runtimeEligible  bool
	runtimeQualified bool
	drainSupported   bool
	background       bool
	qualify          func(context.Context) error
	tellPollInterval time.Duration

	// hostInstallation is the stable Manager installation ref from Init. It is
	// the same value devices binds at assembly and the only installation id
	// accepted by the mcp_tools namespace handler.
	hostInstallation string
	// hostState caches the host-owned enablement/notification gate.
	hostState healthStatePort

	conversationPrefs *conversationPreferencesStore

	// Only completed, approved writes are remembered, with a digest of the
	// host arguments instead of a copy of health data.
	writeMu   sync.Mutex
	writeRuns map[wire.MCPToolRequestID]healthWriteRun

	// Tests replace the worker bodies to observe generation joining without
	// constructing a full record store. Production leaves them nil.
	reminderWorker   func(context.Context, <-chan struct{})
	tellWorker       func(context.Context, <-chan struct{})
	beforeResumeWait func()
}

func newService(options Options) *service {
	svc := &service{
		options:  options,
		registry: options.Registry,
		access:   options.Access,
		clock:    options.Clock,
		intake:   options.Intake,
		strength: options.Strength,
		archive:  options.Archive,

		location:         time.UTC,
		accessProvided:   options.Access != nil,
		migrationMode:    legacyMigrationProcess(os.Args[1:]),
		background:       options.Background,
		qualify:          options.Qualify,
		tellPollInterval: options.TellPollInterval,
	}
	if svc.access == nil {
		svc.access = healthapi.NoAccess
	}
	if svc.clock == nil {
		svc.clock = healthapi.SystemClock{}
	}
	if svc.registry == nil {
		svc.registry = healthapi.NewRegistry()
	}
	svc.setDevices(options.Devices)
	return svc
}

// Program builds the standalone Health program with its home page, features,
// quick actions and generation-scoped background lifecycle.
func Program() ext.Program { return newService(Options{Background: true}).program() }

func (svc *service) program() ext.Program {
	program := ext.Program{
		ID:       about.ID,
		Version:  about.Version,
		Manifest: manifest,
		Init:     svc.initialize,
		Drain:    svc.handleDrain,
		UI: map[string]ext.Page{
			homeUI: {Render: svc.admitRender(svc.render), Action: svc.admitAction(svc.action)},
		},
		Shortcuts: svc.quickShortcuts(),
	}
	if !svc.migrationMode {
		// Offline converters run without an HTTP socket; only the ordinary claimed runtime exposes compat commands.
		program.HTTP = svc.compatHTTP()
		program.Namespaces = map[string]ext.Handler{
			ext.MCPToolsNamespace: svc.mcpNamespace(),
		}
	}
	if svc.migrationMode {
		program.Namespaces = map[string]ext.Handler{
			legacyMigrationNamespace: svc.handleMigration,
		}
		// A migration-only process exposes no ordinary contribution, shortcut,
		// page or feature registration and therefore receives no storage grant
		// or business hub calls from initialize.
		program.UI = nil
		program.Shortcuts = nil
	}
	return program
}

// initializeFeatures performs one declarative feature assembly. The wrapper
// below serializes assemblies and owns their background generation.
func (svc *service) initializeFeatures(_ context.Context, init *ext.Init, hub *ext.Hub) (map[string]any, error) {
	migration, hasMigrationContext := legacyMigrationContextFromInit(init)
	if svc.migrationMode {
		if !hasMigrationContext {
			return nil, errors.New("migration process requires a Manager migration context")
		}
		svc.migration = &migrationService{context: migration}
		return map[string]any{}, nil
	}
	if hasMigrationContext {
		return nil, errors.New("migration context requires the offline migration process mode")
	}
	locale := ""
	timezone := ""
	capabilities := []string(nil)
	var granted *wire.StoragePermission
	ownerRef, installationRef := "", ""
	if init != nil {
		locale = init.Hub.Locale
		timezone = init.Hub.Timezone
		capabilities = init.Hub.Capabilities
		granted = init.Granted.Storage
		ownerRef, installationRef = init.Hub.OwnerRef, init.Hub.InstallationRef
	}
	svc.setHostInstallation(installationRef)
	if hub != nil {
		svc.runtimeMu.Lock()
		svc.hostState = newHostStateClient(hub)
		svc.runtimeMu.Unlock()
	}
	location := healthLocation(timezone)
	recordsReady := hub != nil && ownerRef != "" && installationRef != "" &&
		slices.Contains(capabilities, wire.HubCapabilityStorageRecords) && granted != nil
	allowedWrites := make(map[healthapi.Capability]bool)
	if recordsReady && hasRecordCollections(granted, conversationPreferencesCollection) {
		allowedWrites[healthapi.CapabilityConversationPreferencesWrite] = true
	}

	notifier := svc.options.Notifier
	notifyGranted := init != nil && slices.Contains(init.Granted.Hub, "notify")
	if notifier == nil && notifyGranted {
		if client, err := init.HubHTTPClient(); err == nil {
			notifier = &hubReminderNotifier{client: client, locale: locale, offers: svc.offers}
		}
	}

	if recordsReady && hasRecordCollections(granted, "entries", "operations", "state") {
		if svc.assembly == 0 && svc.options.Intake != nil {
			current := svc.options.Intake
			svc.registry.Replace(current.Feature())
			svc.setIntake(current)
		} else if existing, registered := svc.registry.Feature(healthapi.AreaIntake); registered {
			if current, ok := existing.Status.(*intake.Intake); ok {
				svc.setIntake(current)
			}
		} else {
			store := intake.NewRecordStore(hub)
			current, err := intake.New(intake.Options{
				Store: store, Notifier: notifier, LegacyWater: svc.options.LegacyWater,
				DefaultItems: svc.options.DefaultItems, Clock: svc.clock, Location: location, Locale: locale,
				SendAllowed: svc.reminderSendAllowed,
			})
			if err != nil {
				return nil, err
			}
			svc.registry.Replace(current.Feature())
			svc.setIntake(current)
		}
		allowedWrites[healthapi.CapabilityIntakeWrite] = true
	}

	if recordsReady && hasRecordCollections(granted,
		"archive_samples", "archive_observations", "archive_progress", "archive_batches",
		"archive_settings", "archive_refs", "archive_parts", "archive_sweeps") {
		if svc.assembly == 0 && svc.options.Archive != nil {
			current := svc.options.Archive
			svc.registry.Replace(current.Feature())
			svc.setArchive(current)
		} else if existing, registered := svc.registry.Feature(healthapi.AreaArchive); registered {
			if current, ok := existing.Page.(*archive.Archive); ok {
				svc.setArchive(current)
			}
		} else {
			current, err := archive.New(archive.Options{
				Store: archive.NewRecordStore(hub), Clock: svc.clock, Locale: locale,
			})
			if err != nil {
				return nil, err
			}
			svc.registry.Replace(current.Feature())
			svc.setArchive(current)
		}
		allowedWrites[healthapi.CapabilityArchiveWrite] = true
	}

	if recordsReady && hasRecordCollections(granted,
		"strength_exercises", "strength_sets", "strength_workouts",
		"strength_plans", "strength_drafts", "strength_receipts") {
		if svc.assembly == 0 && svc.options.Strength != nil {
			current := svc.options.Strength
			svc.registry.Replace(current.Feature())
			svc.setStrength(current)
		} else if existing, registered := svc.registry.Feature(healthapi.AreaStrength); registered {
			if current, ok := existing.Page.(*strength.Strength); ok {
				svc.setStrength(current)
			}
		} else {
			catalog := svc.options.Catalog
			if catalog == nil {
				catalog = strength.NewStaticCatalog()
			}
			media := svc.options.Media
			if media == nil {
				// No separately licensed image pack ships in this package. The
				// boundary still verifies catalog membership and denies image bytes.
				media = strength.NewDiagramMedia(catalog, nil, nil)
			}
			current, err := strength.New(strength.Options{
				Store: strength.NewRecordStore(hub), Catalog: catalog,
				Media: media, Cards: svc.options.Cards,
				Clock: svc.clock, Location: location, Locale: locale,
			})
			if err != nil {
				return nil, err
			}
			svc.registry.Replace(current.Feature())
			svc.setStrength(current)
		}
		allowedWrites[healthapi.CapabilityStrengthWrite] = true
	}

	if recordsReady && hasRecordCollections(granted, "devices_tells", "devices_clients", "devices_workouts") {
		if svc.assembly == 0 && svc.options.Devices != nil {
			current := svc.options.Devices
			svc.registry.Replace(current.Feature())
			svc.setDevices(current)
		} else if existing, registered := svc.registry.Feature(healthapi.AreaDevices); registered {
			if current, ok := existing.Page.(*devices.Devices); ok {
				svc.setDevices(current)
			}
		} else {
			delivery := svc.options.TellDelivery
			tasks := svc.options.WorkoutTasks
			if hub != nil && delivery == nil {
				delivery = &hostTellDelivery{hub: hub}
			}
			if hub != nil && tasks == nil {
				tasks = &hostWorkoutTasks{hub: hub}
			}
			current, err := devices.New(devices.Options{
				Store: devices.NewRecordStore(hub), Transport: devices.NewRelayTransport(hub),
				Delivery: delivery, Tasks: tasks,
				DeviceID: svc.options.DeviceID, UserTimezone: deviceTimezone(timezone),
				Clock: svc.clock, Locale: locale, InstallationID: installationRef,
			})
			if err != nil {
				return nil, err
			}
			svc.registry.Replace(current.Feature())
			svc.setDevices(current)
		}
		allowedWrites[healthapi.CapabilityDeviceWrite] = true
	}

	if !svc.accessProvided {
		nextAccess := healthapi.NoAccess
		if len(allowedWrites) > 0 {
			nextAccess = healthapi.AccessFunc(func(capability healthapi.Capability) bool {
				return allowedWrites[capability]
			})
		}
		svc.runtimeMu.Lock()
		svc.access = nextAccess
		svc.runtimeMu.Unlock()
	}

	svc.mu.Lock()
	svc.hubLocale = locale
	svc.location = location
	svc.init = init
	svc.quickKnown = init != nil
	svc.quickSupported = quickCapabilitySupported(capabilities)
	svc.mu.Unlock()
	return nil, nil
}

func deviceTimezone(name string) string {
	name = strings.TrimSpace(name)
	if name == "" || strings.EqualFold(name, "Local") {
		return ""
	}
	if _, err := time.LoadLocation(name); err == nil {
		return name
	}
	if _, err := time.Parse("-07:00", name); err == nil {
		return name
	}
	return ""
}

func hasRecordCollections(grant *wire.StoragePermission, collections ...string) bool {
	if grant == nil {
		return false
	}
	for _, collection := range collections {
		if !slices.Contains(grant.Records, collection) {
			return false
		}
	}
	return true
}

// healthLocation accepts only an explicit IANA location or numeric offset.
// Empty, invalid and the Go-only "Local" placeholder fail closed to UTC. It is
// intentionally not copied into Devices.UserTimezone: an empty device zone has
// a distinct default_utc provenance.
func healthLocation(name string) *time.Location {
	name = strings.TrimSpace(name)
	if name == "" || strings.EqualFold(name, "Local") {
		return time.UTC
	}
	location, err := time.LoadLocation(name)
	if err == nil && location != time.Local {
		return location
	}
	if parsed, err := time.Parse("-07:00", name); err == nil {
		_, offset := parsed.Zone()
		return time.FixedZone(name, offset)
	}
	return time.UTC
}

func (svc *service) hubLanguage() string {
	svc.mu.RLock()
	defer svc.mu.RUnlock()
	return svc.hubLocale
}

func (svc *service) currentLocation() *time.Location {
	svc.mu.RLock()
	defer svc.mu.RUnlock()
	if svc.location == nil {
		return time.UTC
	}
	return svc.location
}
