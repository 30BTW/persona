package healthhost

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	// MigrationFormatVersion is the Manager source/conversion envelope version understood by M4.
	MigrationFormatVersion = 1
	// MigrationProductionTriggerEnabled stays false until X5 exposes the explicit owner action. Read-only preflight and
	// test-only orchestration may run, but no production entry point can freeze or claim through this service.
	MigrationProductionTriggerEnabled = false
)

var (
	ErrMigrationDisabled     = errors.New("health migration production trigger is disabled until X5")
	ErrMigrationPreflight    = errors.New("health migration preflight failed")
	ErrMigrationConfirmation = errors.New("health migration owner confirmation is missing or stale")
	// ErrMigrationConverter is a package from before pages. It is shown to the owner of a frozen takeover.
	ErrMigrationConverter = i18n.ErrEnglish("hub-health.claim_package_too_old")
	ErrMigrationPaused    = errors.New("health migration batch limit reached; call Import again to resume")
)

// migrationAdvice is a failure in the owner's words, with what to do next. The cause stays for the program and its log: it
// may name files of this computer.
type migrationAdvice struct {
	i18n.Message
	cause error
}

func (e *migrationAdvice) Unwrap() []error { return []error{&e.Message, e.cause} }

func adviseMigration(key string, args i18n.Args, cause error) error {
	return &migrationAdvice{Message: *i18n.ErrEnglish(key, args).(*i18n.Message), cause: cause}
}

// MigrationConverterStopped is a converter that did not start or stopped halfway. Trying again can help.
func MigrationConverterStopped(cause error) error {
	return adviseMigration("hub-health.claim_converter_stopped", nil, cause)
}

// MigrationSourceRefused is old data the converter cannot hand over.
func MigrationSourceRefused(cause error) error {
	return adviseMigration("hub-health.claim_source_refused", nil, cause)
}

// MigrationReportTooLarge is the workout whose report has size bytes, more than the extension reads back.
func MigrationReportTooLarge(workoutID string, size, limit int64, cause error) error {
	return adviseMigration("hub-health.claim_report_too_large", i18n.Args{"workout": workoutID, "size": (size + 1023) >> 10, "limit": limit >> 10}, cause)
}

// MigrationInstallation is extmgr's verified view of the exact official local package and its stable space.
// MigrationInstallation and the report/confirmation records are aliases of adapter data shapes so this application
// seam adds no exported-field records to the ratchet.
type MigrationInstallation = db.HealthMigrationInstallation

// MigrationInstallationInspector is implemented by extmgr using its registry, market signature verification and
// stable-space lookup. It performs no writes.
type MigrationInstallationInspector interface {
	InspectHealthMigrationTarget(context.Context) (MigrationInstallation, error)
}

// MigrationWaterInspector is the optional read-only Water provider view used by migration reports. A nil extension
// means absent. It performs no migration writes.
type MigrationWaterInspector interface {
	WaterExtension(context.Context, bool) (*assistantwire.WaterExtension, error)
}

// MigrationConverter starts or reuses the dedicated offline conversion process of exactly the target's package. It has
// no hub, storage, network or contribution surface and returns only normalized records.
type MigrationConverter interface {
	ConvertHealthLegacy(ctx context.Context, target db.HealthMigrationTarget, page db.HealthLegacyPage) ([]MigrationRecordOp, error)
	Close() error
}

type MigrationRecordOp = db.HealthMigrationSeedOp

// MigrationDrain is the Manager's controlled stop/start window. Implementations stop new legacy admissions and
// background rounds, wait for already admitted work and reconcile uncertain outbound results before FROZEN.
type MigrationDrain interface {
	DrainLegacyHealth(context.Context) error
	// ResumeLegacyHealth lets a drained program work again. None that runs is no failure.
	ResumeLegacyHealth(context.Context) error
	// StartClaimedHealth starts the program anew, once and for who, and waits until ctx ends for it to be up.
	StartClaimedHealth(ctx context.Context, who string) error
}

// What the owner reads about the program after a claim or an undo that is committed, as guidance codes.
const (
	guidanceStarting      = "extension_starting"
	guidanceStartFailed   = "extension_start_failed"
	guidanceOff           = "extension_off"
	guidanceNeedsTakeover = "restore_legacy_module"
)

// ErrMigrationProgramOff is a program that was not started because the owner has it switched off.
var ErrMigrationProgramOff = errors.New("the health extension is switched off")

type migrationConfig struct {
	managerID     string
	store         *db.DB
	installations MigrationInstallationInspector
	water         MigrationWaterInspector
	converter     MigrationConverter
	drain         MigrationDrain
	enableTrigger bool
	drainTimeout  time.Duration
	batchLimit    int
	batchMaxOps   int
}

// MigrationOption configures bounded drain/import behavior. Production construction leaves the trigger disabled.
type MigrationOption func(*migrationConfig)

func WithMigrationTriggerEnabled() MigrationOption {
	return func(cfg *migrationConfig) { cfg.enableTrigger = true }
}

// WithMigrationWaterInspector supplies the host's extension registry view without making db depend on a vertical
// extension identity. When omitted, the source is treated as having no water extension.
func WithMigrationWaterInspector(inspector MigrationWaterInspector) MigrationOption {
	return func(cfg *migrationConfig) { cfg.water = inspector }
}

func WithMigrationDrainTimeout(timeout time.Duration) MigrationOption {
	return func(cfg *migrationConfig) {
		if timeout > 0 {
			cfg.drainTimeout = timeout
		}
	}
}

func WithMigrationBatchLimit(limit int) MigrationOption {
	return func(cfg *migrationConfig) { cfg.batchLimit = limit }
}

// WithMigrationBatchMaxOps lowers the batch ceiling for deterministic pause/resume tests. Resume must use the same
// value because batch indices are part of the checkpoint identity.
func WithMigrationBatchMaxOps(limit int) MigrationOption {
	return func(cfg *migrationConfig) { cfg.batchMaxOps = limit }
}

// MigrationService orchestrates one owner-confirmed migration. It contains no Health business encoding: source rows
// and target DTO semantics stay in the official plugin converter, while the host owns identity, transactions,
// checkpoints and independent readback.
type MigrationService struct {
	cfg migrationConfig
}

func NewMigrationService(managerID string, store *db.DB, installations MigrationInstallationInspector,
	converter MigrationConverter, drain MigrationDrain, opts ...MigrationOption) (*MigrationService, error) {
	if store == nil {
		return nil, errors.New("health migration requires manager database")
	}
	if managerID == "" {
		return nil, errors.New("health migration requires manager identity")
	}
	cfg := migrationConfig{managerID: managerID, store: store, installations: installations,
		converter: converter, drain: drain, drainTimeout: 45 * time.Second}
	// Prefer an explicit Water read model, then adapt the generic extension data seam, so production composition
	// cannot silently drop pending-water evidence by forgetting a separate option.
	if water, ok := installations.(MigrationWaterInspector); ok {
		cfg.water = water
	} else if water := NewWaterExtensions(installations); water != nil {
		cfg.water = water
	}
	for _, option := range opts {
		option(&cfg)
	}
	return &MigrationService{cfg: cfg}, nil
}

func (s *MigrationService) requireTrigger() error {
	if !s.cfg.enableTrigger {
		return ErrMigrationDisabled
	}
	return nil
}

func (s *MigrationService) legacyWaterState(ctx context.Context) (db.HealthLegacyWaterState, error) {
	if s.cfg.water == nil {
		return db.HealthLegacyWaterState{}, nil
	}
	extension, err := s.cfg.water.WaterExtension(ctx, false)
	if err != nil {
		return db.HealthLegacyWaterState{}, fmt.Errorf("inspect legacy water extension: %w", err)
	}
	if extension == nil {
		return db.HealthLegacyWaterState{}, nil
	}
	return db.HealthLegacyWaterState{Installed: true, Enabled: extension.Enabled}, nil
}

type MigrationBackupEvidence = db.HealthMigrationBackupEvidence
type MigrationPreflightInput = db.HealthMigrationPreflightInput
type MigrationCheck = db.HealthMigrationCheck
type MigrationPreflightReport = db.HealthMigrationPreflightReport
type MigrationConfirmation = db.HealthMigrationConfirmation

func migrationReportCanonical(r MigrationPreflightReport) []byte {
	copy := r
	copy.Digest = ""
	// Disk free space is a live operational measurement, not owner-confirmed source identity. Keep the capacity
	// boolean/check and required bytes in the digest, but omit the exact measured number so ordinary block-level
	// changes between GET preflight and POST execute do not invalidate the same confirmation.
	copy.AvailableBytes = 0
	raw, _ := json.Marshal(copy)
	return raw
}

func migrationReportDigest(r MigrationPreflightReport) [32]byte {
	return sha256.Sum256(migrationReportCanonical(r))
}

func migrationDigestHex(digest [32]byte) string { return hex.EncodeToString(digest[:]) }

func migrationReportVerifies(r MigrationPreflightReport) bool {
	return r.Digest != "" && subtleEqualHex(r.Digest, migrationReportDigest(r))
}

func subtleEqualHex(text string, digest [32]byte) bool {
	raw, err := hex.DecodeString(text)
	if err != nil || len(raw) != sha256.Size {
		return false
	}
	var expected [32]byte
	copy(expected[:], raw)
	return expected == digest
}

func healthSourceManifestEmpty(manifest db.HealthMigrationSourceManifest) bool {
	if manifest.TotalRows != 0 || manifest.Settings.Rows != 0 || manifest.Settings.WaterPending {
		return false
	}
	// Assistant task and run records are source data even though they live outside Health's own tables. A nonempty
	// host pointer means the legacy dataset has workout evidence that must be migrated and backed up.
	for _, key := range []string{"assistant.tasks", "assistant.runs"} {
		if strings.TrimSpace(manifest.HostPointers[key]) != "" {
			return false
		}
	}
	return true
}

func migrationReportCheck(r *MigrationPreflightReport, id string, passed bool) {
	r.Checks = append(r.Checks, MigrationCheck{ID: id, Passed: passed})
	if !passed {
		r.OK = false
		r.FailedChecks = append(r.FailedChecks, id)
	}
}

// Preflight performs the eleven checks without changing ownership or writing migration state. The source manifest is
// read at a repeatable-read snapshot and later rebinding after FROZEN invalidates confirmation if any row changed.
func (s *MigrationService) Preflight(ctx context.Context, in MigrationPreflightInput) (MigrationPreflightReport, error) {
	report := MigrationPreflightReport{
		OK: true, FormatVersion: MigrationFormatVersion, ManagerID: s.cfg.managerID, Epoch: in.Epoch,
		AvailableBytes: in.AvailableBytes, Backup: in.Backup,
	}
	authority, err := s.cfg.store.HealthAuthoritySnapshot(ctx)
	if err != nil {
		return report, err
	}
	migrationReportCheck(&report, "authority_legacy", authority.State == db.HealthAuthorityLegacy && authority.Epoch == in.Epoch)
	if !report.Checks[0].Passed {
		report.Digest = migrationDigestHex(migrationReportDigest(report))
		return report, fmt.Errorf("%w: authority_legacy", ErrMigrationPreflight)
	}
	if err := s.cfg.store.CheckHealthMigrationLease(ctx); err != nil {
		migrationReportCheck(&report, "writer_lease", false)
	} else {
		migrationReportCheck(&report, "writer_lease", true)
	}
	if s.cfg.installations == nil {
		return report, errors.New("health migration installation inspector is unavailable")
	}
	installation, err := s.cfg.installations.InspectHealthMigrationTarget(ctx)
	if err != nil {
		return report, err
	}
	report.Target = installation.Target
	report.GrantsDigest = hex.EncodeToString(installation.Target.GrantDigest[:])
	migrationReportCheck(&report, "official_signed_local_package", installation.Official && installation.Signed && installation.Problem == "")
	migrationReportCheck(&report, "record_remote_nil", !installation.Remote)
	pinned := installation.Target.Extension == ProviderID && installation.Target.StorageKey != "" &&
		installation.Target.SpaceID != "" && installation.Target.PluginID != "" &&
		installation.Target.PublicID != "" && installation.Target.InstallationGeneration > 0 &&
		installation.Target.PackageDigest != "" && installation.Target.InstalledAt.UnixMicro() == installation.Target.InstallationGeneration
	migrationReportCheck(&report, "pinned_installation_space_grants", pinned && installation.GrantsComplete)
	pristine, err := s.cfg.store.HealthMigrationTargetPristine(ctx, installation.Target.SpaceID)
	if err != nil {
		return report, err
	}
	migrationReportCheck(&report, "empty_target", pristine)
	migrationReportCheck(&report, "recordstore_grants", installation.GrantsComplete && installation.ContributionsComplete)
	// Ask the pinned package itself, while refusing still costs nothing: after the freeze it can no longer be replaced.
	// Its program runs only once everything about the installation has passed.
	formatCheck, convertible := "source_and_converter_format", installation.ConverterSupported
	if healthInstallationReady(installation) {
		err := s.checkConverter(ctx, installation.Target)
		s.closeConverter()
		if ctx.Err() != nil {
			return report, ctx.Err()
		}
		if convertible = err == nil; err != nil && !errors.Is(err, ErrMigrationConverter) {
			formatCheck = "converter_started" // it may support the format: checking again can help, updating need not
		}
	}
	migrationReportCheck(&report, formatCheck, convertible)

	water, err := s.legacyWaterState(ctx)
	if err != nil {
		return report, err
	}
	source, err := s.cfg.store.PreflightHealthLegacyManifest(ctx, in.Epoch, water)
	if err != nil {
		return report, err
	}
	report.SourceDigest = hex.EncodeToString(source.Digest[:])
	report.SourceRows = source.Manifest.TotalRows
	// A new user can legitimately own no legacy Health records or settings. There is no source dataset to restore,
	// so the protected-backup gate must not force a fabricated backup or fake twelve-table history. Any row, setting
	// or pending watermark keeps the recoverable-backup requirement.
	report.EmptySource = healthSourceManifestEmpty(source.Manifest)
	facts, err := s.cfg.store.HealthLegacyPreflight(ctx, installation.Target.StorageKey)
	if err != nil {
		return report, err
	}
	report.SourceRelationBytes = facts.SourceRelationBytes
	report.DatabaseBytes = facts.DatabaseBytes
	report.UnknownTells = facts.UnknownTellStatuses
	report.HeldArchiveReconcile = facts.HeldArchiveReconcile
	report.ActiveTargetSpaces = facts.ActiveTargetSpaces
	backupReady := report.EmptySource || (in.Backup.ID != "" && in.Backup.Digest != "" &&
		in.Backup.Verified && in.Backup.Protected)
	migrationReportCheck(&report, "recoverable_protected_backup", backupReady)
	required := facts.SourceRelationBytes*3 + 64<<20
	if required < facts.SourceRelationBytes { // overflow
		required = 1<<62 - 1
	}
	report.RequiredFreeBytes = required
	migrationReportCheck(&report, "capacity", in.AvailableBytes >= required)
	migrationReportCheck(&report, "no_unexplained_outbound_or_duplicate_dataset", facts.UnknownTellStatuses == 0 &&
		facts.HeldArchiveReconcile == 0 && facts.ActiveTargetSpaces <= 1)
	report.Digest = migrationDigestHex(migrationReportDigest(report))
	if !report.OK {
		return report, fmt.Errorf("%w: %s", ErrMigrationPreflight, strings.Join(report.FailedChecks, ","))
	}
	return report, nil
}

// checkConverter converts an empty page. Only a package that takes pages answers it.
func (s *MigrationService) checkConverter(ctx context.Context, target db.HealthMigrationTarget) error {
	if s.cfg.converter == nil {
		return errors.New("health migration converter is unavailable")
	}
	_, err := s.cfg.converter.ConvertHealthLegacy(ctx, target, db.HealthLegacyPage{Domain: "intake", Rows: json.RawMessage(`{"partial":true}`)})
	return err
}

func migrationConfirmationDigest(c MigrationConfirmation, report MigrationPreflightReport,
	managerID string) ([32]byte, error) {
	if len(c.Token) < 32 || len(c.Token) > 256 || strings.TrimSpace(c.Token) != c.Token ||
		len(c.OwnerAssurance) < 8 || len(c.OwnerAssurance) > 512 {
		return [32]byte{}, fmt.Errorf("%w: missing owner act", ErrMigrationConfirmation)
	}
	if c.ManagerID != managerID || c.Epoch != report.Epoch || c.SpaceID != report.Target.SpaceID ||
		c.InstallationGeneration != report.Target.InstallationGeneration ||
		c.PackageDigest != report.Target.PackageDigest || c.GrantsDigest != report.GrantsDigest ||
		c.FormatVersion != MigrationFormatVersion || c.PreflightDigest != report.Digest {
		return [32]byte{}, fmt.Errorf("%w: binding changed", ErrMigrationConfirmation)
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return [32]byte{}, err
	}
	h := sha256.New()
	_, _ = h.Write([]byte("health.migration.owner-confirmation.v1\x00"))
	_, _ = h.Write(raw)
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out, nil
}

// NewMigrationID returns an opaque random migration id. It carries no installation or owner data.
func NewMigrationID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return "hm4_" + hex.EncodeToString(raw[:]), nil
}

func (s *MigrationService) drainContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, s.cfg.drainTimeout)
}

// FreezeAndBegin drains legacy work, commits FROZEN, proves the frozen source still matches the confirmed preflight,
// and creates the resumable migration run. Production remains disabled until X5.
func (s *MigrationService) FreezeAndBegin(ctx context.Context, report MigrationPreflightReport,
	confirmation MigrationConfirmation, migrationID string) (*db.HealthMigrationRun, error) {
	if err := s.requireTrigger(); err != nil {
		return nil, err
	}
	if !report.OK || !migrationReportVerifies(report) {
		return nil, fmt.Errorf("%w: stale or failed preflight", ErrMigrationConfirmation)
	}
	confirmationDigest, err := migrationConfirmationDigest(confirmation, report, s.cfg.managerID)
	if err != nil {
		return nil, err
	}
	if err := db.ValidateHealthMigrationIDForHost(migrationID); err != nil {
		return nil, err
	}
	drainCtx, cancel := s.drainContext(ctx)
	defer cancel()
	if s.cfg.drain == nil {
		return nil, errors.New("health migration drain hooks are unavailable")
	}
	if err := s.cfg.drain.DrainLegacyHealth(drainCtx); err != nil {
		_ = s.cfg.drain.ResumeLegacyHealth(context.WithoutCancel(ctx))
		return nil, fmt.Errorf("health drain did not quiesce: %w", err)
	}
	frozen, freezeCreated, err := s.cfg.store.FreezeHealthMigration(ctx, report.Epoch, report.Target)
	if err != nil {
		_ = s.cfg.drain.ResumeLegacyHealth(context.WithoutCancel(ctx))
		return nil, err
	}
	frozenEpoch := frozen.Epoch
	rollbackBegin := func() {
		// The authority row decides ownership: a non-creator cannot roll back an unbound concurrent freeze, and no
		// attempt can abort once a different migration has checkpointed its run. Resume only after LEGACY is restored.
		if _, err := s.cfg.store.AbortHealthMigrationBegin(context.WithoutCancel(ctx), frozenEpoch,
			migrationID, freezeCreated); err != nil {
			return
		}
		_ = s.cfg.drain.ResumeLegacyHealth(context.WithoutCancel(ctx))
	}
	water, err := s.legacyWaterState(ctx)
	if err != nil {
		rollbackBegin()
		return nil, err
	}
	source, err := s.cfg.store.SnapshotHealthLegacySource(ctx, frozenEpoch, water)
	if err != nil {
		rollbackBegin()
		return nil, err
	}
	if hex.EncodeToString(source.Digest[:]) != report.SourceDigest {
		// No target writes exist yet. Restore LEGACY and require a new owner-confirmed preflight rather than silently
		// migrating a source snapshot different from the one confirmed.
		rollbackBegin()
		return nil, fmt.Errorf("%w: source changed between confirmation and freeze", ErrMigrationConfirmation)
	}
	run, err := s.cfg.store.BeginHealthMigration(ctx, db.HealthMigrationBegin{
		MigrationID: migrationID, ManagerID: s.cfg.managerID, Epoch: frozenEpoch, Target: report.Target,
		ApprovedCollections: append(append([]string(nil), providerRequiredRecords...), providerImportRecords...),
		ConfirmationDigest:  confirmationDigest, PreflightDigest: migrationReportDigest(report),
		SourceDigest: source.Digest,
		BackupID:     report.Backup.ID, BackupDigest: report.Backup.Digest,
	})
	if err != nil {
		rollbackBegin()
		return nil, err
	}
	if err := s.cfg.store.SaveHealthMigrationSnapshot(ctx, migrationID, frozenEpoch,
		mustMigrationJSON(source.Manifest), source.Digest, source.Manifest.Watermarks); err != nil {
		return nil, err
	}
	return run, nil
}

func mustMigrationJSON(value any) []byte {
	raw, _ := json.Marshal(value)
	return raw
}

type plannedMigrationOp struct {
	domain string
	op     db.HealthMigrationSeedOp
}

type migrationConversionManifest struct {
	Format  int                                    `json:"format"`
	Domains map[string]migrationConversionEvidence `json:"domains"`
}

type migrationConversionEvidence struct {
	OpDigest string `json:"op_digest"`
	Ops      int    `json:"ops"`
}

func migrationOpDigest(ops []plannedMigrationOp) [32]byte {
	h := sha256.New()
	for _, planned := range ops {
		raw, _ := json.Marshal(struct {
			Domain, Collection, Key string
			Sort, Value             []byte
			Seq                     int64
		}{planned.domain, planned.op.Collection, planned.op.Key, planned.op.SortKey, planned.op.Value, planned.op.SourceSeq})
		_, _ = h.Write(raw)
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

type migrationPlan struct {
	ops      []plannedMigrationOp
	reports  map[string][32]byte
	digest   [32]byte
	manifest json.RawMessage
}

// convertPlan reads the frozen source and then, with no transaction open, converts it page by page and orders the result.
// Pages repeat the rows their own rows refer to, so the same record can come more than once; two different values for one
// key are an error.
func (s *MigrationService) convertPlan(ctx context.Context, run *db.HealthMigrationRun) (migrationPlan, error) {
	var plan migrationPlan
	water, err := s.legacyWaterState(ctx)
	if err != nil {
		return plan, err
	}
	if s.cfg.converter == nil {
		return plan, errors.New("health migration converter is unavailable")
	}
	source, pages, err := s.cfg.store.ReadHealthLegacyPages(ctx, run.Epoch, run.SnapshotDigest, run.Target.InstallationID, water)
	if err != nil {
		return plan, err
	}
	var all []plannedMigrationOp
	for i, page := range pages {
		if err := ctx.Err(); err != nil {
			return plan, err
		}
		pages[i] = db.HealthLegacyPage{} // a converted page is not kept
		ops, err := s.cfg.converter.ConvertHealthLegacy(ctx, run.Target, page)
		if err != nil {
			return plan, err
		}
		for _, op := range ops {
			all = append(all, plannedMigrationOp{domain: page.Domain, op: op})
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].op.Collection != all[j].op.Collection {
			return all[i].op.Collection < all[j].op.Collection
		}
		return all[i].op.Key < all[j].op.Key
	})
	for _, next := range all {
		if last := len(plan.ops) - 1; last >= 0 && plan.ops[last].op.Collection == next.op.Collection && plan.ops[last].op.Key == next.op.Key {
			if !sameMigrationOp(plan.ops[last].op, next.op) {
				return plan, fmt.Errorf("converter emitted two values for target %s/%s", next.op.Collection, next.op.Key)
			}
			continue
		}
		plan.ops = append(plan.ops, next)
	}
	manifest := migrationConversionManifest{Format: MigrationFormatVersion, Domains: map[string]migrationConversionEvidence{}}
	for _, domain := range []string{"archive", "devices", "intake", "strength"} {
		var ops []plannedMigrationOp
		for _, planned := range plan.ops {
			if planned.domain == domain {
				ops = append(ops, planned)
			}
		}
		digest := migrationOpDigest(ops)
		manifest.Domains[domain] = migrationConversionEvidence{OpDigest: hex.EncodeToString(digest[:]), Ops: len(ops)}
	}
	plan.manifest, plan.reports = mustMigrationJSON(manifest), source.Reports
	plan.digest = sha256.Sum256(plan.manifest)
	if run.HasConversion() && run.ConversionDigest != plan.digest {
		return plan, fmt.Errorf("%w: deterministic conversion changed on resume", db.ErrHealthMigrationConflict)
	}
	return plan, nil
}

func sameMigrationOp(a, b MigrationRecordOp) bool {
	return bytes.Equal(a.SortKey, b.SortKey) && bytes.Equal(a.Value, b.Value) && a.SourceSeq == b.SourceSeq
}

// checkMigrationSpace refuses records that would outgrow the extension's space once all are in, by the same count as the
// budget of every record write.
func checkMigrationSpace(ops []plannedMigrationOp) error {
	var total int64
	for _, planned := range ops {
		total += db.HealthMigrationRecordBytes(planned.op)
	}
	if total <= extension.RecordSpaceBytes {
		return nil
	}
	return adviseMigration("hub-health.claim_too_much_data", i18n.Args{"size": total >> 20, "limit": extension.RecordSpaceBytes >> 20}, extension.ErrStorageQuota)
}

// Import converts the frozen source and commits globally ordered bounded batches. Each batch is atomic with its head
// accounting and checkpoint; repeating an already committed batch is safe after a lost response.
func (s *MigrationService) Import(ctx context.Context, migrationID string) (err error) {
	run, err := s.cfg.store.HealthMigrationRun(ctx, migrationID)
	if err != nil {
		return err
	}
	defer func() {
		// A batch pause intentionally keeps the converter warm for the next Import. Every failure and completed import
		// releases the process; the composition adapter also clears a process after a canceled/failed RPC.
		if !errors.Is(err, ErrMigrationPaused) {
			s.closeConverter()
		}
	}()
	plan, err := s.convertPlan(ctx, run)
	if err != nil {
		return err
	}
	if err := checkMigrationSpace(plan.ops); err != nil {
		_ = s.cfg.store.RecordHealthMigrationFailure(context.WithoutCancel(ctx), migrationID, run.Epoch, "import", migrationErrorClass(err))
		return err
	}
	if err := s.cfg.store.SaveHealthMigrationConversion(ctx, migrationID, run.Epoch, plan.manifest, plan.digest); err != nil {
		return err
	}
	batches := splitMigrationBatches(plan.ops, s.batchMaxOps())
	committedNew := 0
	for index, batch := range batches {
		ops := make([]db.HealthMigrationSeedOp, len(batch))
		for i, planned := range batch {
			ops[i] = planned.op
		}
		result, err := s.cfg.store.SeedHealthMigrationBatch(ctx, db.HealthMigrationSeedBatch{
			MigrationID: migrationID, Epoch: run.Epoch, Index: index, Domain: batch[0].domain,
			SourceRows: len(ops), Ops: ops,
		})
		if err != nil {
			_ = s.cfg.store.RecordHealthMigrationFailure(context.WithoutCancel(ctx), migrationID, run.Epoch,
				"import", migrationErrorClass(err))
			return err
		}
		if !result.Replayed {
			committedNew++
		}
		if s.cfg.batchLimit > 0 && committedNew >= s.cfg.batchLimit && index < len(batches)-1 {
			return ErrMigrationPaused
		}
	}
	return nil
}

func (s *MigrationService) batchMaxOps() int {
	if s.cfg.batchMaxOps > 0 && s.cfg.batchMaxOps <= db.HealthMigrationBatchMaxOps {
		return s.cfg.batchMaxOps
	}
	return db.HealthMigrationBatchMaxOps
}

func splitMigrationBatches(plan []plannedMigrationOp, maxOps int) [][]plannedMigrationOp {
	var batches [][]plannedMigrationOp
	for start := 0; start < len(plan); {
		end := start
		domain := plan[start].domain
		for end < len(plan) && plan[end].domain == domain && end-start < maxOps {
			candidate := make([]db.HealthMigrationSeedOp, end-start+1)
			for i := start; i <= end; i++ {
				candidate[i-start] = plan[i].op
			}
			if end > start && db.HealthMigrationEncodedBatchBytes(candidate) > db.HealthMigrationBatchMaxWireBytes {
				break
			}
			end++
		}
		if end == start { // a single normalized record is always below the 4 MiB batch cap
			end++
		}
		batches = append(batches, plan[start:end])
		start = end
	}
	return batches
}

var migrationVerificationDomains = map[string]string{
	"entries": "intake", "operations": "intake", "state": "settings",
	"strength_exercises": "strength_exercises",
	"strength_sets":      "strength_sets", "strength_workouts": "strength_sets",
	"strength_plans": "drafts", "strength_drafts": "drafts", "strength_receipts": "drafts",
	"archive_samples": "archive_samples", "archive_observations": "archive_samples",
	"archive_progress": "archive_samples", "archive_batches": "archive_samples",
	"archive_refs": "archive_samples", "archive_sweeps": "archive_samples",
	"archive_parts": "archive_content", "archive_settings": "settings",
	"devices_tells": "tells", "devices_clients": "tells", "devices_workouts": "workouts", "devices_workout_parts": "workouts",
}

// Verify reads the committed target back and compares it with the conversion, and with the frozen tables themselves.
func (s *MigrationService) Verify(ctx context.Context, migrationID string) (*db.HealthMigrationVerificationReadback, error) {
	defer s.closeConverter()
	run, err := s.cfg.store.HealthMigrationRun(ctx, migrationID)
	if err != nil {
		return nil, err
	}
	plan, err := s.convertPlan(ctx, run)
	if err != nil {
		return nil, err
	}
	expected := make([]db.HealthMigrationSeedOp, len(plan.ops))
	for i, planned := range plan.ops {
		expected[i] = planned.op
	}
	readback, err := s.cfg.store.VerifyHealthMigrationTarget(ctx, migrationID, expected,
		migrationVerificationDomains, run.SourceWatermarks, plan.reports)
	if err != nil {
		_ = s.cfg.store.RecordHealthMigrationFailure(context.WithoutCancel(ctx), migrationID, run.Epoch,
			"verification", migrationErrorClass(err))
		return nil, err
	}
	for _, domain := range readback.Domains {
		if !domain.Match {
			_ = s.cfg.store.RecordHealthMigrationFailure(context.WithoutCancel(ctx), migrationID, run.Epoch,
				"verification", "domain_mismatch")
			return readback, fmt.Errorf("%w: domain %s", db.ErrHealthMigrationVerification, domain.Domain)
		}
	}
	raw := mustMigrationJSON(readback)
	digest := MigrationVerificationDigest(readback)
	if err := s.cfg.store.SaveHealthMigrationVerification(ctx, migrationID, run.Epoch, raw, digest,
		readback.Heads, true); err != nil {
		return nil, err
	}
	return readback, nil
}

// Claim atomically flips ownership. first says that this call did: another request may have finished the same migration
// before it, and then only that one starts the program (StartClaimed). An error means that the claim is not known to be
// committed for this target. A committed one is read back even when the caller has gone, and stands when it cannot be read.
func (s *MigrationService) Claim(ctx context.Context, migrationID string, verificationDigest [32]byte) (_ db.HealthAuthority, first bool, _ error) {
	defer s.closeConverter()
	if err := s.requireTrigger(); err != nil {
		return db.HealthAuthority{}, false, err
	}
	run, err := s.cfg.store.HealthMigrationRun(ctx, migrationID)
	if err != nil {
		return db.HealthAuthority{}, false, err
	}
	claimed, first, err := s.cfg.store.ClaimHealthMigration(ctx, migrationID, run.Epoch, verificationDigest)
	if err != nil {
		return claimed, false, err
	}
	readCtx, cancel := s.drainContext(context.WithoutCancel(ctx))
	defer cancel()
	authority, err := s.cfg.store.HealthAuthoritySnapshot(readCtx)
	if err != nil {
		return claimed, first, nil
	}
	if authority.State != db.HealthAuthorityClaimed || authority.Epoch != run.Epoch+1 ||
		authority.Target.SpaceID != run.Target.SpaceID {
		return claimed, false, fmt.Errorf("health claim readback did not match committed target")
	}
	return authority, first, nil
}

// StartClaimed starts the program of a committed claim once, for who. One that ran is still drained. One that was started
// again during the freeze, or after an earlier takeover was undone, failed: its space takes no write until the claim, not
// even that of a start, and it may have been given up on. The answer says what is left when the program is not up: the
// claim stands whatever becomes of it.
func (s *MigrationService) StartClaimed(ctx context.Context, who string) (guidance []string) {
	if s.cfg.drain == nil {
		return nil
	}
	startCtx, cancel := s.drainContext(ctx)
	defer cancel()
	switch err := s.cfg.drain.StartClaimedHealth(startCtx, who); {
	case err == nil:
		return nil
	case errors.Is(err, ErrMigrationProgramOff):
		return []string{guidanceOff}
	case errors.Is(err, context.DeadlineExceeded):
		return []string{guidanceStarting}
	default:
		return []string{guidanceStartFailed}
	}
}

// Resume validates the durable interrupted attempt against the current authority and installation before the owner
// API continues Import -> Verify -> Claim. It never accepts a different epoch, target, manager or installation.
func (s *MigrationService) Resume(ctx context.Context, migrationID string) (*db.HealthMigrationRun, error) {
	if err := s.requireTrigger(); err != nil {
		return nil, err
	}
	authority, err := s.cfg.store.HealthAuthoritySnapshot(ctx)
	if err != nil {
		return nil, err
	}
	if authority.State != db.HealthAuthorityFrozen {
		return nil, fmt.Errorf("%w: authority is %s", ErrMigrationConfirmation, authority.State)
	}
	run, err := s.CurrentRun(ctx)
	if err != nil {
		return nil, err
	}
	if run == nil {
		return nil, fmt.Errorf("%w: no durable migration run exists", ErrMigrationConfirmation)
	}
	if migrationID != "" && migrationID != run.MigrationID {
		return nil, fmt.Errorf("%w: migration id mismatch", db.ErrHealthMigrationConflict)
	}
	if run.ManagerID != s.cfg.managerID || run.Epoch != authority.Epoch {
		return nil, fmt.Errorf("%w: manager or epoch changed", db.ErrHealthMigrationConflict)
	}
	switch run.Phase {
	case db.HealthMigrationFrozen, db.HealthMigrationImporting, db.HealthMigrationVerified:
	default:
		return nil, fmt.Errorf("%w: phase %s cannot resume", db.ErrHealthMigrationConflict, run.Phase)
	}
	if err := s.validateResumeInstallation(ctx, authority, run); err != nil {
		return nil, err
	}
	if run.HasSnapshot() {
		if run.SourceDigest != [32]byte{} && run.SnapshotDigest != run.SourceDigest {
			return nil, fmt.Errorf("%w: bound source digest does not match the frozen snapshot", db.ErrHealthMigrationConflict)
		}
	} else {
		run, err = s.repairMissingSnapshot(ctx, run)
		if err != nil {
			return nil, err
		}
	}
	// A takeover frozen by an older release is pinned to a package that may not take pages. It cannot be swapped here.
	if err := s.checkConverter(ctx, run.Target); err != nil {
		s.closeConverter()
		return nil, err
	}
	return run, nil
}

func (s *MigrationService) repairMissingSnapshot(ctx context.Context, run *db.HealthMigrationRun) (*db.HealthMigrationRun, error) {
	if run.Phase != db.HealthMigrationFrozen {
		return nil, fmt.Errorf("%w: missing snapshot in phase %s", db.ErrHealthMigrationConflict, run.Phase)
	}
	if run.SourceDigest == [32]byte{} {
		return nil, fmt.Errorf("%w: frozen source digest was not bound", db.ErrHealthMigrationConflict)
	}
	water, err := s.legacyWaterState(ctx)
	if err != nil {
		return nil, err
	}
	source, err := s.cfg.store.SnapshotHealthLegacySource(ctx, run.Epoch, water)
	if err != nil {
		return nil, err
	}
	if source.Digest != run.SourceDigest {
		return nil, fmt.Errorf("%w: frozen source manifest changed before snapshot recovery", db.ErrHealthMigrationConflict)
	}
	if err := s.cfg.store.SaveHealthMigrationSnapshot(ctx, run.MigrationID, run.Epoch,
		mustMigrationJSON(source.Manifest), source.Digest, source.Manifest.Watermarks); err != nil {
		return nil, err
	}
	return s.cfg.store.HealthMigrationRun(ctx, run.MigrationID)
}

func (s *MigrationService) validateResumeInstallation(ctx context.Context, authority db.HealthAuthority,
	run *db.HealthMigrationRun) error {
	if s.cfg.installations == nil {
		return errors.New("health migration installation inspector is unavailable")
	}
	installation, err := s.cfg.installations.InspectHealthMigrationTarget(ctx)
	if err != nil {
		return err
	}
	if !healthInstallationReady(installation) {
		return fmt.Errorf("%w: installation is not ready", db.ErrHealthMigrationConflict)
	}
	target := run.Target
	current := installation.Target
	if target.Extension != current.Extension || target.StorageKey != current.StorageKey ||
		target.SpaceID != current.SpaceID || target.PluginID != current.PluginID ||
		target.PublicID != current.PublicID || target.InstallationID != current.InstallationID ||
		target.InstallationGeneration != current.InstallationGeneration ||
		target.PackageDigest != current.PackageDigest || target.PackageVersion != current.PackageVersion ||
		target.GrantDigest != current.GrantDigest ||
		authority.Target.Extension != target.Extension || authority.Target.StorageKey != target.StorageKey ||
		authority.Target.SpaceID != target.SpaceID ||
		authority.Target.InstallationGeneration != target.InstallationGeneration ||
		authority.Evidence.PackageDigest != target.PackageDigest {
		return fmt.Errorf("%w: target or installation changed", db.ErrHealthMigrationConflict)
	}
	return nil
}

func healthInstallationReady(in db.HealthMigrationInstallation) bool {
	target := in.Target
	return in.Official && in.Signed && !in.Remote && in.Problem == "" &&
		in.GrantsComplete && in.ContributionsComplete && in.ConverterSupported &&
		target.Extension == ProviderID && target.StorageKey != "" && target.SpaceID != "" &&
		target.InstallationGeneration > 0 && target.PackageDigest != ""
}

func (s *MigrationService) closeConverter() {
	if s.cfg.converter != nil {
		_ = s.cfg.converter.Close()
	}
}

// Abort clears only the exact isolated migration space after a full target-digest proof and restores LEGACY atomically.
// An empty migration id is the process-crash recovery path for a freeze that committed before BeginHealthMigration:
// there is deliberately no run to prove or clear, so the authority row itself is rolled back after checking that no
// checkpoint or active run owns it.
func (s *MigrationService) Abort(ctx context.Context, migrationID string) (db.HealthMigrationRecoveryManifest, error) {
	if err := s.requireTrigger(); err != nil {
		return db.HealthMigrationRecoveryManifest{}, err
	}
	defer s.closeConverter()
	if migrationID == "" {
		return s.abortFrozenWithoutRun(ctx)
	}
	run, err := s.cfg.store.HealthMigrationRun(ctx, migrationID)
	if err != nil {
		return db.HealthMigrationRecoveryManifest{}, err
	}
	manifest, err := s.cfg.store.AbortHealthMigration(ctx, migrationID, run.Epoch)
	if err != nil {
		return manifest, err
	}
	s.resumeUndone(ctx, &manifest)
	return manifest, nil
}

// resumeUndone lets a program that runs work again after a committed undo and says in manifest what is left to know. The
// official package commits no record without a claim, so Health stays off with it, running or not.
func (s *MigrationService) resumeUndone(ctx context.Context, manifest *db.HealthMigrationRecoveryManifest) {
	if s.cfg.drain == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	directions := slices.DeleteFunc(manifest.AllowedDirections, func(code string) bool { return code == guidanceNeedsTakeover })
	if !s.developmentPackage(ctx) {
		directions = append([]string{guidanceNeedsTakeover}, directions...)
	}
	if err := s.cfg.drain.ResumeLegacyHealth(ctx); err != nil {
		directions = append(directions, guidanceStartFailed)
	}
	manifest.AllowedDirections = directions
}

// developmentPackage reports an installed package that works without a claim.
func (s *MigrationService) developmentPackage(ctx context.Context) bool {
	if s.cfg.installations == nil {
		return false
	}
	installation, _ := s.cfg.installations.InspectHealthMigrationTarget(ctx) // known even when the rest cannot be read
	return installation.Development
}

func (s *MigrationService) abortFrozenWithoutRun(ctx context.Context) (db.HealthMigrationRecoveryManifest, error) {
	before, err := s.cfg.store.HealthAuthoritySnapshot(ctx)
	if err != nil {
		return db.HealthMigrationRecoveryManifest{}, err
	}
	if before.State != db.HealthAuthorityFrozen {
		return db.HealthMigrationRecoveryManifest{}, fmt.Errorf("%w: authority is %s", ErrMigrationConfirmation, before.State)
	}
	run, err := s.CurrentRun(ctx)
	if err != nil {
		return db.HealthMigrationRecoveryManifest{}, err
	}
	if run != nil {
		return db.HealthMigrationRecoveryManifest{}, fmt.Errorf("%w: migration run %s owns this freeze",
			db.ErrHealthMigrationConflict, run.MigrationID)
	}
	authority, err := s.cfg.store.AbortHealthAuthority(ctx, before.Epoch)
	if err != nil {
		return db.HealthMigrationRecoveryManifest{}, err
	}
	manifest := db.HealthMigrationRecoveryManifest{
		Epoch: authority.Epoch, AuthorityState: authority.State, Phase: db.HealthMigrationAborted,
		SpaceID: before.Target.SpaceID, InstallationGeneration: before.Target.InstallationGeneration,
		PackageVersion: before.Evidence.PackageVersion, PackageDigest: before.Evidence.PackageDigest,
		Cleaned: true, AllowedDirections: []string{"legacy_authority_restored", "retry_preflight_after_fix"},
	}
	s.resumeUndone(ctx, &manifest)
	return manifest, nil
}

func (s *MigrationService) Recovery(ctx context.Context, migrationID string) (db.HealthMigrationRecoveryManifest, error) {
	return s.cfg.store.HealthMigrationRecovery(ctx, migrationID)
}

// CurrentRun exposes the durable active or interrupted run for owner diagnostics and recovery.
func (s *MigrationService) CurrentRun(ctx context.Context) (*db.HealthMigrationRun, error) {
	return s.cfg.store.CurrentHealthMigrationRun(ctx)
}

func migrationErrorClass(err error) string {
	switch {
	case errors.Is(err, db.ErrHealthMigrationVerification):
		return "target_mismatch"
	case errors.Is(err, db.ErrHealthAuthorityConflict):
		return "authority_conflict"
	case errors.Is(err, db.ErrWriterLeaseLost):
		return "writer_lease_lost"
	case errors.Is(err, extension.ErrStorageQuota):
		return "storage_quota"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	default:
		return "dependency_error"
	}
}

// MigrationVerificationDigest is the exact digest bound by SaveHealthMigrationVerification and required by Claim.
func MigrationVerificationDigest(readback *db.HealthMigrationVerificationReadback) [32]byte {
	return sha256.Sum256(mustMigrationJSON(readback))
}

// ParsePreflightDigest decodes the hex digest carried by owner confirmation.
func ParsePreflightDigest(text string) ([32]byte, error) {
	var out [32]byte
	raw, err := hex.DecodeString(text)
	if err != nil || len(raw) != sha256.Size {
		return out, errors.New("invalid preflight digest")
	}
	copy(out[:], raw)
	return out, nil
}

// FormatMigrationEpoch keeps diagnostics decimal and free of record content.
func FormatMigrationEpoch(epoch int64) string { return strconv.FormatInt(epoch, 10) }
