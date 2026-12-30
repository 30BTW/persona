package managerhost

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type healthMigrationManager interface {
	healthMigrationInspectionSource
	healthMigrationDrainSource
	StartOfflineMigrationConverter(context.Context, db.HealthMigrationTarget, string, string) (*extmgr.OfflineMigrationProcess, error)
}

type healthMigrationInspectionSource interface {
	InspectClaimedMigrationTarget(context.Context, modapi.ClaimedModuleContract) (db.HealthMigrationInstallation, error)
	ExtensionDataSnapshot(ctx context.Context, id, stateFile string, readState bool) (*extwire.ExtensionDataSnapshot, error)
	DisableExtensionData(w http.ResponseWriter, r *http.Request, id, storageKey, actor string) bool
}

type healthMigrationDrainSource interface {
	DrainExtensions(context.Context, extmgr.ExtensionDrainRequest) extmgr.ExtensionDrainReport
	ResumeExtensions(context.Context, []string) extmgr.ExtensionDrainReport
	StartExtension(ctx context.Context, id, who string) error
}

type healthMigrationProcess interface {
	ConvertMigrationPage(context.Context, string, json.RawMessage) ([]db.HealthMigrationSeedOp, error)
	Close() error
}

// healthMigrationManagerForwarder bridges the service construction, which happens before extmgr.New returns the live
// Manager, to the manager created later. It keeps Health orchestration outside extmgr and keeps the composition
// dependency limited to the narrow migration seams above.
type healthMigrationManagerForwarder struct {
	current **extmgr.Manager
}

func (f *healthMigrationManagerForwarder) manager() (*extmgr.Manager, error) {
	if f == nil || f.current == nil || *f.current == nil {
		return nil, errors.New("extension manager is unavailable")
	}
	return *f.current, nil
}

func (f *healthMigrationManagerForwarder) InspectClaimedMigrationTarget(
	ctx context.Context, contract modapi.ClaimedModuleContract) (db.HealthMigrationInstallation, error) {
	manager, err := f.manager()
	if err != nil {
		return db.HealthMigrationInstallation{}, err
	}
	return manager.InspectClaimedMigrationTarget(ctx, contract)
}

func (f *healthMigrationManagerForwarder) ExtensionDataSnapshot(
	ctx context.Context, id, stateFile string, readState bool) (*extwire.ExtensionDataSnapshot, error) {
	manager, err := f.manager()
	if err != nil {
		return nil, err
	}
	return manager.ExtensionDataSnapshot(ctx, id, stateFile, readState)
}

func (f *healthMigrationManagerForwarder) DisableExtensionData(
	w http.ResponseWriter, r *http.Request, id, storageKey, actor string) bool {
	manager, err := f.manager()
	if err != nil {
		return false
	}
	return manager.DisableExtensionData(w, r, id, storageKey, actor)
}

func (f *healthMigrationManagerForwarder) DrainExtensions(
	ctx context.Context, req extmgr.ExtensionDrainRequest) extmgr.ExtensionDrainReport {
	manager, err := f.manager()
	if err != nil {
		return extmgr.ExtensionDrainReport{AllSafe: false, Extensions: []extmgr.ExtensionDrainItem{{
			ID: healthhost.ProviderID, Error: err.Error(),
		}}}
	}
	return manager.DrainExtensions(ctx, req)
}

func (f *healthMigrationManagerForwarder) ResumeExtensions(
	ctx context.Context, ids []string) extmgr.ExtensionDrainReport {
	manager, err := f.manager()
	if err != nil {
		return extmgr.ExtensionDrainReport{AllSafe: false, Extensions: []extmgr.ExtensionDrainItem{{
			ID: healthhost.ProviderID, Error: err.Error(),
		}}}
	}
	return manager.ResumeExtensions(ctx, ids)
}

func (f *healthMigrationManagerForwarder) StartExtension(ctx context.Context, id, who string) error {
	manager, err := f.manager()
	if err != nil {
		return err
	}
	return manager.StartExtension(ctx, id, who)
}

func (f *healthMigrationManagerForwarder) StartOfflineMigrationConverter(
	ctx context.Context, target db.HealthMigrationTarget, commandOverride, dirOverride string) (
	*extmgr.OfflineMigrationProcess, error) {
	manager, err := f.manager()
	if err != nil {
		return nil, err
	}
	return manager.StartOfflineMigrationConverter(ctx, target, commandOverride, dirOverride)
}

type healthMigrationInspector struct {
	source healthMigrationInspectionSource
}

func (i healthMigrationInspector) InspectHealthMigrationTarget(ctx context.Context) (healthhost.MigrationInstallation, error) {
	if i.source == nil {
		return healthhost.MigrationInstallation{}, errors.New("extension manager is unavailable")
	}
	return i.source.InspectClaimedMigrationTarget(ctx, healthhost.ClaimedModule(nil).Contract())
}

func (i healthMigrationInspector) ExtensionDataSnapshot(
	ctx context.Context, id, stateFile string, readState bool) (*extwire.ExtensionDataSnapshot, error) {
	if i.source == nil {
		return nil, errors.New("extension manager is unavailable")
	}
	return i.source.ExtensionDataSnapshot(ctx, id, stateFile, readState)
}

func (i healthMigrationInspector) DisableExtensionData(
	w http.ResponseWriter, r *http.Request, id, storageKey, actor string) bool {
	if i.source == nil {
		return false
	}
	return i.source.DisableExtensionData(w, r, id, storageKey, actor)
}

type healthMigrationDrain struct {
	source healthMigrationDrainSource
}

func (d healthMigrationDrain) DrainLegacyHealth(ctx context.Context) error {
	if d.source == nil {
		return errors.New("extension manager is unavailable")
	}
	report := d.source.DrainExtensions(ctx, extmgr.ExtensionDrainRequest{
		Action:       "drain",
		Reason:       "health_claim",
		ExtensionIDs: []wireids.ExtensionID{wireids.ExtensionID(healthhost.ProviderID)},
	})
	if !report.AllSafe || !report.Drained {
		for _, item := range report.Extensions {
			if item.Error != "" {
				return errors.New(item.Error)
			}
		}
		return errors.New("health extension did not drain safely")
	}
	return nil
}

// ResumeLegacyHealth reads the Health item, not report.Drained: the report can be AllSafe with Drained=false when the
// program already runs. A report without the item is one of a program that does not run: nothing is left to resume.
func (d healthMigrationDrain) ResumeLegacyHealth(ctx context.Context) error {
	if d.source == nil {
		return errors.New("extension manager is unavailable")
	}
	for _, item := range d.source.ResumeExtensions(ctx, []string{healthhost.ProviderID}).Extensions {
		switch {
		case item.ID != wireids.ExtensionID(healthhost.ProviderID):
		case item.Error != "":
			return errors.New(item.Error)
		case !item.Result.Resumed:
			return errors.New("health extension resume did not complete")
		}
	}
	return nil
}

func (d healthMigrationDrain) StartClaimedHealth(ctx context.Context, who string) error {
	if d.source == nil {
		return errors.New("extension manager is unavailable")
	}
	err := d.source.StartExtension(ctx, healthhost.ProviderID, who)
	if errors.Is(err, extmgr.ErrExtensionOff) {
		return healthhost.ErrMigrationProgramOff
	}
	return err
}

type healthMigrationConverter struct {
	start   func(context.Context, db.HealthMigrationTarget) (healthMigrationProcess, error)
	logf    func(string, ...any)
	mu      sync.Mutex
	process healthMigrationProcess
}

// refusedReport is the report the converter says is too large, when that is a workout of the page it was given.
func refusedReport(page db.HealthLegacyPage, detail json.RawMessage) (workoutID string, size, limit int64, ok bool) {
	var report struct {
		WorkoutID string `json:"workout_id"`
		Bytes     int64  `json:"bytes"`
		Limit     int64  `json:"limit"`
	}
	var sent struct {
		Workouts []struct {
			WorkoutID string `json:"workout_id"`
		} `json:"workouts"`
	}
	if json.Unmarshal(detail, &report) != nil || json.Unmarshal(page.Rows, &sent) != nil {
		return "", 0, 0, false
	}
	for _, workout := range sent.Workouts {
		if workout.WorkoutID == report.WorkoutID && report.Limit > 0 && report.Bytes > report.Limit && report.Bytes <= int64(len(page.Rows)) {
			return report.WorkoutID, report.Bytes, report.Limit, true
		}
	}
	return "", 0, 0, false
}

// failure tells the owner's next step apart: update the package, look at the data, or try again. The cause is logged.
func (c *healthMigrationConverter) failure(page db.HealthLegacyPage, err error) error {
	if c.logf != nil {
		c.logf("health claim: converting %s: %v", page.Domain, err)
	}
	var refused *rpc.Error
	switch errors.As(err, &refused); {
	case refused != nil && (refused.Code == wire.ErrorCodeUnknownMethod || refused.Code == "invalid_params"):
		return healthhost.ErrMigrationConverter
	case refused != nil && refused.Code == "invalid_source":
		if workoutID, size, limit, ok := refusedReport(page, refused.Data); ok {
			return healthhost.MigrationReportTooLarge(workoutID, size, limit, err)
		}
		return healthhost.MigrationSourceRefused(err)
	default:
		return healthhost.MigrationConverterStopped(err)
	}
}

func (c *healthMigrationConverter) ConvertHealthLegacy(ctx context.Context, target db.HealthMigrationTarget,
	page db.HealthLegacyPage) ([]healthhost.MigrationRecordOp, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.start == nil {
		return nil, errors.New("extension manager is unavailable")
	}
	if c.process == nil {
		// The converter process is owned by the Manager/migration lifetime, not by the first HTTP request that starts
		// it. WithoutCancel prevents that request's deadline or cancellation from killing the shared process.
		process, err := c.start(context.WithoutCancel(ctx), target)
		if err != nil {
			return nil, c.failure(page, err)
		}
		c.process = process
	}
	result, err := c.process.ConvertMigrationPage(ctx, page.Domain, page.Rows)
	if err != nil {
		// A canceled request or dead RPC process must never be reused. Close and rebuild on the next call.
		_ = c.process.Close()
		c.process = nil
		return nil, c.failure(page, err)
	}
	return result, nil
}

func (c *healthMigrationConverter) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.process == nil {
		return nil
	}
	err := c.process.Close()
	c.process = nil
	return err
}

func newHealthClaimMigrationService(managerID string, store extmgr.Store,
	source healthMigrationManager, logf func(string, ...any)) extmgr.ClaimMigrationService {
	database, ok := store.(*db.DB)
	if !ok || database == nil || managerID == "" || source == nil {
		return nil
	}
	service, err := healthhost.NewMigrationService(
		managerID,
		database,
		healthMigrationInspector{source: source},
		&healthMigrationConverter{logf: logf,
			start: func(ctx context.Context, target db.HealthMigrationTarget) (healthMigrationProcess, error) {
				process, err := source.StartOfflineMigrationConverter(ctx, target, "", "")
				if err != nil {
					return nil, err
				}
				return process, nil
			},
		},
		healthMigrationDrain{source: source},
		healthhost.WithMigrationTriggerEnabled(),
	)
	if err != nil {
		return nil
	}
	return service
}
