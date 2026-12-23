package healthhost

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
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
	ErrMigrationPaused       = errors.New("health migration batch limit reached; call Import again to resume")
)

// MigrationInstallation is extmgr's verified view of the exact official local package and its stable space.
// MigrationInstallation and the report/confirmation records are aliases of adapter data shapes so this application
// seam adds no exported-field records to the ratchet.
type MigrationInstallation = db.HealthMigrationInstallation

// MigrationInstallationInspector is implemented by extmgr using its registry, market signature verification and
// stable-space lookup. It performs no writes.
type MigrationInstallationInspector interface {
	InspectHealthMigrationTarget(context.Context) (MigrationInstallation, error)
}

// MigrationWaterInspector is extmgr's view of whether the optional legacy water provider is installed and enabled.
// A nil extension means absent. It performs no migration writes.
type MigrationWaterInspector interface {
	WaterExtension(context.Context, bool) (*assistantwire.WaterExtension, error)
}

// MigrationConverter starts or reuses the dedicated offline conversion process. It has no hub, storage, network or
// contribution surface and returns only normalized records plus non-data summaries.
type MigrationConverter interface {
	ConvertHealthLegacy(ctx context.Context, domain string, input json.RawMessage) (MigrationDomainResult, error)
	Close() error
}

type MigrationDomainResult = db.HealthMigrationDomainResult
type MigrationRecordOp = db.HealthMigrationSeedOp

// MigrationDrain is the Manager's controlled stop/start window. Implementations stop new legacy admissions and
// background rounds, wait for already admitted work and reconcile uncertain outbound results before FROZEN.
type MigrationDrain interface {
	DrainLegacyHealth(context.Context) error
	ResumeLegacyHealth(context.Context) error
	StartClaimedHealth(context.Context) error
}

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
	if water, ok := installations.(MigrationWaterInspector); ok {
		// extmgr's installation inspector also owns the Water registry view, so future production composition cannot
		// silently drop pending-water evidence by forgetting a separate option.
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
	supported := installation.ConverterSupported
	for _, version := range installation.SupportedFormats {
		if version == MigrationFormatVersion {
			supported = true
		}
	}
	migrationReportCheck(&report, "source_and_converter_format", supported)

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
	facts, err := s.cfg.store.HealthLegacyPreflight(ctx, installation.Target.StorageKey)
	if err != nil {
		return report, err
	}
	report.SourceRelationBytes = facts.SourceRelationBytes
	report.DatabaseBytes = facts.DatabaseBytes
	report.UnknownTells = facts.UnknownTellStatuses
	report.HeldArchiveReconcile = facts.HeldArchiveReconcile
	report.ActiveTargetSpaces = facts.ActiveTargetSpaces
	migrationReportCheck(&report, "recoverable_protected_backup", in.Backup.ID != "" && in.Backup.Digest != "" &&
		in.Backup.Verified && in.Backup.Protected)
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
		ApprovedCollections: append([]string(nil), providerRequiredRecords...),
		ConfirmationDigest:  confirmationDigest, PreflightDigest: migrationReportDigest(report),
		BackupID: report.Backup.ID, BackupDigest: report.Backup.Digest,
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
	ReportedDigest string           `json:"reported_digest"`
	OpDigest       string           `json:"op_digest"`
	Ops            int              `json:"ops"`
	Counts         map[string]int64 `json:"counts,omitempty"`
	MaxSeq         int64            `json:"max_seq,omitempty"`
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

func (s *MigrationService) convertPlan(ctx context.Context, run *db.HealthMigrationRun) (
	[]plannedMigrationOp, [32]byte, json.RawMessage, error) {
	water, err := s.legacyWaterState(ctx)
	if err != nil {
		return nil, [32]byte{}, nil, err
	}
	source, err := s.cfg.store.ReadHealthLegacyDomains(ctx, run.Epoch, run.SnapshotDigest,
		run.Target.InstallationID, water)
	if err != nil {
		return nil, [32]byte{}, nil, err
	}
	if s.cfg.converter == nil {
		return nil, [32]byte{}, nil, errors.New("health migration converter is unavailable")
	}
	domains := []string{"archive", "devices", "intake", "strength"}
	manifest := migrationConversionManifest{Format: MigrationFormatVersion,
		Domains: map[string]migrationConversionEvidence{}}
	var all []plannedMigrationOp
	for _, domain := range domains {
		result, err := s.cfg.converter.ConvertHealthLegacy(ctx, domain, source.Domains[domain])
		if err != nil {
			return nil, [32]byte{}, nil, fmt.Errorf("convert %s: %w", domain, err)
		}
		if result.Version != MigrationFormatVersion {
			return nil, [32]byte{}, nil, fmt.Errorf("convert %s: unsupported version %d", domain, result.Version)
		}
		domainOps := make([]plannedMigrationOp, 0, len(result.Ops))
		for _, op := range result.Ops {
			domainOps = append(domainOps, plannedMigrationOp{domain: domain, op: db.HealthMigrationSeedOp{
				Collection: op.Collection, Key: op.Key, SortKey: op.SortKey, Value: op.Value, SourceSeq: op.SourceSeq,
			}})
		}
		digest := migrationOpDigest(domainOps)
		manifest.Domains[domain] = migrationConversionEvidence{
			ReportedDigest: result.Digest, OpDigest: hex.EncodeToString(digest[:]), Ops: len(domainOps),
			Counts: result.Counts, MaxSeq: result.MaxSeq,
		}
		all = append(all, domainOps...)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].op.Collection != all[j].op.Collection {
			return all[i].op.Collection < all[j].op.Collection
		}
		return all[i].op.Key < all[j].op.Key
	})
	for i := 1; i < len(all); i++ {
		if all[i-1].op.Collection == all[i].op.Collection && all[i-1].op.Key == all[i].op.Key {
			return nil, [32]byte{}, nil, fmt.Errorf("converter emitted duplicate target %s/%s",
				all[i].op.Collection, all[i].op.Key)
		}
	}
	conversionRaw := mustMigrationJSON(manifest)
	conversionDigest := sha256.Sum256(conversionRaw)
	if run.HasConversion() && run.ConversionDigest != conversionDigest {
		return nil, [32]byte{}, nil, fmt.Errorf("%w: deterministic conversion changed on resume", db.ErrHealthMigrationConflict)
	}
	return all, conversionDigest, conversionRaw, nil
}

// Import converts the frozen source and commits globally ordered bounded batches. Each batch is atomic with its head
// accounting and checkpoint; repeating an already committed batch is safe after a lost response.
func (s *MigrationService) Import(ctx context.Context, migrationID string) error {
	run, err := s.cfg.store.HealthMigrationRun(ctx, migrationID)
	if err != nil {
		return err
	}
	plan, digest, manifest, err := s.convertPlan(ctx, run)
	if err != nil {
		return err
	}
	if err := s.cfg.store.SaveHealthMigrationConversion(ctx, migrationID, run.Epoch, manifest, digest); err != nil {
		return err
	}
	batches := splitMigrationBatches(plan, s.batchMaxOps())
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
	"devices_tells": "tells", "devices_clients": "tells", "devices_workouts": "workouts",
}

// Verify independently reads the committed target and compares normalized facts with the frozen-source conversion.
func (s *MigrationService) Verify(ctx context.Context, migrationID string) (*db.HealthMigrationVerificationReadback, error) {
	run, err := s.cfg.store.HealthMigrationRun(ctx, migrationID)
	if err != nil {
		return nil, err
	}
	plan, _, _, err := s.convertPlan(ctx, run)
	if err != nil {
		return nil, err
	}
	expected := make([]db.HealthMigrationSeedOp, len(plan))
	for i, planned := range plan {
		expected[i] = planned.op
	}
	readback, err := s.cfg.store.VerifyHealthMigrationTarget(ctx, migrationID, expected,
		migrationVerificationDomains, run.SourceWatermarks)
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

// Claim atomically flips ownership and then starts the exact trusted runtime outside the database transaction. A
// startup failure after commit leaves CLAIMED intact; it never restores LEGACY or attempts reverse sync.
func (s *MigrationService) Claim(ctx context.Context, migrationID string, verificationDigest [32]byte) (db.HealthAuthority, error) {
	if err := s.requireTrigger(); err != nil {
		return db.HealthAuthority{}, err
	}
	run, err := s.cfg.store.HealthMigrationRun(ctx, migrationID)
	if err != nil {
		return db.HealthAuthority{}, err
	}
	claimed, err := s.cfg.store.ClaimHealthMigration(ctx, migrationID, run.Epoch, verificationDigest)
	if err != nil {
		return claimed, err
	}
	authority, err := s.cfg.store.HealthAuthoritySnapshot(ctx)
	if err != nil {
		return claimed, err
	}
	if authority.State != db.HealthAuthorityClaimed || authority.Epoch != run.Epoch+1 ||
		authority.Target.SpaceID != run.Target.SpaceID {
		return claimed, fmt.Errorf("health claim readback did not match committed target")
	}
	if s.cfg.drain != nil {
		startCtx, cancel := s.drainContext(ctx)
		defer cancel()
		if err := s.cfg.drain.StartClaimedHealth(startCtx); err != nil {
			return authority, fmt.Errorf("health claimed but runtime start needs repair: %w", err)
		}
	}
	return authority, nil
}

// Abort clears only the exact isolated migration space after a full target-digest proof and restores LEGACY atomically.
func (s *MigrationService) Abort(ctx context.Context, migrationID string) (db.HealthMigrationRecoveryManifest, error) {
	if err := s.requireTrigger(); err != nil {
		return db.HealthMigrationRecoveryManifest{}, err
	}
	run, err := s.cfg.store.HealthMigrationRun(ctx, migrationID)
	if err != nil {
		return db.HealthMigrationRecoveryManifest{}, err
	}
	manifest, err := s.cfg.store.AbortHealthMigration(ctx, migrationID, run.Epoch)
	if err != nil {
		return manifest, err
	}
	if s.cfg.drain != nil {
		if err := s.cfg.drain.ResumeLegacyHealth(context.WithoutCancel(ctx)); err != nil {
			return manifest, fmt.Errorf("health authority restored but legacy runtime resume failed: %w", err)
		}
	}
	return manifest, nil
}

func (s *MigrationService) Recovery(ctx context.Context, migrationID string) (db.HealthMigrationRecoveryManifest, error) {
	return s.cfg.store.HealthMigrationRecovery(ctx, migrationID)
}

func migrationErrorClass(err error) string {
	switch {
	case errors.Is(err, db.ErrHealthMigrationVerification):
		return "target_mismatch"
	case errors.Is(err, db.ErrHealthAuthorityConflict):
		return "authority_conflict"
	case errors.Is(err, db.ErrWriterLeaseLost):
		return "writer_lease_lost"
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
