package main

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/activity"
	"github.com/nwverse/persona-extensions/extensions/health/internal/archive"
	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
	"github.com/nwverse/persona-extensions/extensions/health/internal/intake"
	"github.com/nwverse/persona-extensions/extensions/health/internal/strength"
)

var healthRequiredRecords = []string{
	"entries", "operations", "state",
	"archive_samples", "archive_observations", "archive_progress", "archive_batches",
	"archive_settings", "archive_refs", "archive_parts", "archive_sweeps",
	"strength_exercises", "strength_sets", "strength_workouts",
	"strength_plans", "strength_drafts", "strength_receipts",
	"devices_tells", "devices_clients", "devices_workouts", "devices_workout_parts",
}

func (svc *service) initialize(ctx context.Context, init *ext.Init, hub *ext.Hub) (map[string]any, error) {
	svc.lifecycleMu.Lock()
	defer svc.lifecycleMu.Unlock()

	previousAssembly := svc.assembly
	previousIntake := svc.currentIntake()
	if _, err := svc.initializeFeatures(ctx, init, hub); err != nil {
		return nil, err
	}
	if svc.migrationMode {
		return map[string]any{}, nil
	}

	// A new assembly never starts its workers until the previous generation has
	// fully exited. The old loop may finish the durable operation in flight.
	if generation := svc.haltLoops(); generation != nil && !generation.wait(ctx) {
		return nil, ctx.Err()
	}
	if previousAssembly > 0 {
		if current := svc.currentIntake(); current != nil && current == previousIntake {
			fresh := current.FreshRunInstance()
			svc.setIntake(fresh)
			svc.registry.Replace(fresh.Feature())
		}
		svc.removeUnauthorizedAreas(init, hub)
	}

	eligible := healthRuntimeEligible(init, hub)
	grant := healthRecordsGrant(init, hub)
	var offlineCache *offlineCacheStore
	if hasRecordCollections(grant, offlineCacheCollection) {
		offlineCache = &offlineCacheStore{hub: hub}
	}
	var conversationPrefs *conversationPreferencesStore
	if hasRecordCollections(grant, conversationPreferencesCollection) {
		conversationPrefs = &conversationPreferencesStore{hub: hub, state: svc.stateGate()}
	}
	drainSupported := init != nil && slices.Contains(init.Hub.Capabilities, wire.HubCapabilityExtensionDrain)
	svc.drainMu.Lock()
	svc.runtimeMu.Lock()
	svc.runContext = ctx
	svc.hub = hub
	svc.offlineCache = offlineCache
	svc.conversationPrefs = conversationPrefs
	svc.httpClient = nil
	svc.assembly++
	svc.drainEpoch++
	svc.runtimeEligible = eligible
	svc.runtimeQualified = false
	svc.drainSupported = drainSupported
	assembly := svc.assembly
	svc.runtimeMu.Unlock()
	svc.business.Enable(drainSupported)
	svc.drainMu.Unlock()

	svc.registry.Replace(activity.New(svc.currentDevices(), offlineCache.activitySummary, svc.clock, svc.currentLocation()).Feature())

	if eligible && svc.background {
		go svc.qualifyAndStart(ctx, assembly, hub)
	}
	return nil, nil
}

func (svc *service) removeUnauthorizedAreas(init *ext.Init, hub *ext.Hub) {
	var granted *wire.StoragePermission
	var capabilities []string
	owner, installation := "", ""
	if init != nil {
		granted = init.Granted.Storage
		capabilities = init.Hub.Capabilities
		owner, installation = init.Hub.OwnerRef, init.Hub.InstallationRef
	}
	ready := hub != nil && owner != "" && installation != "" &&
		slices.Contains(capabilities, wire.HubCapabilityStorageRecords) && granted != nil
	checks := []struct {
		area healthapi.AreaID
		ok   bool
	}{
		{healthapi.AreaIntake, ready && hasRecordCollections(granted, "entries", "operations", "state")},
		{healthapi.AreaArchive, ready && hasRecordCollections(granted,
			"archive_samples", "archive_observations", "archive_progress", "archive_batches",
			"archive_settings", "archive_refs", "archive_parts", "archive_sweeps")},
		{healthapi.AreaStrength, ready && hasRecordCollections(granted,
			"strength_exercises", "strength_sets", "strength_workouts",
			"strength_plans", "strength_drafts", "strength_receipts")},
		{healthapi.AreaDevices, ready && hasRecordCollections(granted, "devices_tells", "devices_clients", "devices_workouts")},
	}
	for _, check := range checks {
		if check.ok {
			continue
		}
		svc.registry.Remove(check.area)
		switch check.area {
		case healthapi.AreaIntake:
			svc.setIntake(nil)
		case healthapi.AreaArchive:
			svc.setArchive(nil)
		case healthapi.AreaStrength:
			svc.setStrength(nil)
		case healthapi.AreaDevices:
			svc.setDevices(nil)
		}
	}
}

func healthRuntimeEligible(init *ext.Init, hub *ext.Hub) bool {
	return hasRecordCollections(healthRecordsGrant(init, hub), healthRequiredRecords...)
}

func healthRecordsGrant(init *ext.Init, hub *ext.Hub) *wire.StoragePermission {
	if init == nil || hub == nil || init.Hub.OwnerRef == "" || init.Hub.InstallationRef == "" ||
		!slices.Contains(init.Hub.Capabilities, wire.HubCapabilityStorageRecords) {
		return nil
	}
	return init.Granted.Storage
}

// offers reports whether the owner left this one contribution on. The hub refuses its own entry when it is off; the
// older entries that do the same ask here.
func (svc *service) offers(point, id string) bool {
	svc.mu.RLock()
	defer svc.mu.RUnlock()
	return svc.init.On(point, id)
}

// qualifyAndStart waits until the host's write-admission gate recognizes this
// live runtime. A check-only record operation does not mutate business data.
// Record reads are not gated by X1, so they cannot prove admission.
func (svc *service) qualifyAndStart(ctx context.Context, assembly uint64, hub *ext.Hub) {
	delays := []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond, 1600 * time.Millisecond}
	for attempt := 0; ; attempt++ {
		err := svc.checkRuntimeAdmission(ctx, hub)
		if err == nil {
			break
		}
		if attempt >= len(delays)-1 || ctx.Err() != nil {
			return
		}
		timer := time.NewTimer(delays[attempt])
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}

	svc.lifecycleMu.Lock()
	defer svc.lifecycleMu.Unlock()
	svc.runtimeMu.Lock()
	if svc.assembly != assembly || ctx.Err() != nil {
		svc.runtimeMu.Unlock()
		return
	}
	svc.runtimeQualified = true
	svc.runtimeMu.Unlock()
	svc.startLoops(ctx)
}

func (svc *service) checkRuntimeAdmission(ctx context.Context, hub *ext.Hub) error {
	if qualify := svc.qualify; qualify != nil {
		return qualify(ctx)
	}
	if hub == nil {
		return context.Canceled
	}
	request, err := hub.StorageRequest(ctx)
	if err != nil {
		return err
	}
	_, err = hub.RecordsCommit(ctx, ext.RecordBatch{
		RequestID: request.RequestID,
		Ops: []wire.RecordOperation{
			ext.RecordCheck("state", "__health_runtime_admission__", 0),
		},
	})
	// An existing reserved key conflicts only after the host admitted the
	// commit; the check still proves that this runtime passed the write gate.
	if isRecordConflict(err) {
		return nil
	}
	return err
}

func isRecordConflict(err error) bool {
	var coded *ext.Error
	return err != nil && errors.As(err, &coded) && coded.Code == "storage_conflict"
}

func (svc *service) currentIntake() *intake.Intake {
	svc.runtimeMu.RLock()
	defer svc.runtimeMu.RUnlock()
	return svc.intake
}

func (svc *service) setIntake(current *intake.Intake) {
	svc.runtimeMu.Lock()
	svc.intake = current
	svc.runtimeMu.Unlock()
}

func (svc *service) currentDevices() *devices.Devices {
	svc.runtimeMu.RLock()
	defer svc.runtimeMu.RUnlock()
	return svc.devices
}

func (svc *service) setDevices(current *devices.Devices) {
	if current != nil {
		current.SetHomeInvalidator(svc.invalidateHome)
	}
	svc.runtimeMu.Lock()
	svc.devices = current
	svc.runtimeMu.Unlock()
}

func (svc *service) currentStrength() *strength.Strength {
	svc.runtimeMu.RLock()
	defer svc.runtimeMu.RUnlock()
	return svc.strength
}

func (svc *service) setStrength(current *strength.Strength) {
	svc.runtimeMu.Lock()
	svc.strength = current
	svc.runtimeMu.Unlock()
}

func (svc *service) currentArchive() *archive.Archive {
	svc.runtimeMu.RLock()
	defer svc.runtimeMu.RUnlock()
	return svc.archive
}

func (svc *service) setArchive(current *archive.Archive) {
	svc.runtimeMu.Lock()
	svc.archive = current
	svc.runtimeMu.Unlock()
}

func (svc *service) allows(capability healthapi.Capability) bool {
	svc.runtimeMu.RLock()
	access := svc.access
	svc.runtimeMu.RUnlock()
	return access != nil && access.Allows(capability)
}

func (svc *service) accessHandle() healthapi.Access {
	return healthapi.AccessFunc(svc.allows)
}

func (svc *service) currentHub() *ext.Hub {
	svc.runtimeMu.RLock()
	defer svc.runtimeMu.RUnlock()
	return svc.hub
}

// invalidateHome is a best-effort projection refresh only after the feature
// committed its durable business result. It can never create or replay a write.
func (svc *service) invalidateHome() {
	if hub := svc.currentHub(); hub != nil {
		_ = hub.Invalidate(homeUI)
	}
}
