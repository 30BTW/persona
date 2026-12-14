package upgrade

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

type candidateRequest struct {
	Format       int             `json:"format"`
	Policy       hubPolicyWire   `json:"policy"`
	Snapshot     hubSnapshotWire `json:"snapshot"`
	RequireChain bool            `json:"require_chain,omitempty"`
}

type candidateResponse struct {
	Format                int                     `json:"format"`
	Checks                []proto.HubUpgradeCheck `json:"checks"`
	CheckedDatabaseWrites bool                    `json:"checked_database_writes,omitempty"`
	CheckedChain          bool                    `json:"checked_chain,omitempty"`
	BridgeVersion         string                  `json:"bridge_version,omitempty"`
}

// Set only after a stable bridge has been published and verified. Never
// advertise a new field in the declaration decoded by legacy launchers.
const recommendedBridgeVersion = ""

var stableBridge = lazyre.New(`^v?[0-9]+\.[0-9]+\.[0-9]+$`)

type bridgeRequired struct{ version string }

func (bridgeRequired) Error() string { return "candidate did not prove the required migration chain" }

// BridgeRecommendation distinguishes an unsupported upgrade path from a
// transient check failure. An empty recommendation calls for generic advice.
func BridgeRecommendation(err error) *string {
	var bridge bridgeRequired
	if !errors.As(err, &bridge) {
		return nil
	}
	return PublicBridgeVersion(bridge.version)
}

func validBridgeVersion(version string) bool {
	return len(version) <= 32 && stableBridge.MatchString(version)
}

// PublicBridgeVersion keeps a bridge recommendation present even when its
// version must be omitted from the message.
func PublicBridgeVersion(version string) *string {
	if !validBridgeVersion(version) {
		version = ""
	}
	return &version
}

// BridgeMessage keeps candidate diagnostics out of localized status and history.
func BridgeMessage(version string) error {
	if !validBridgeVersion(version) {
		return i18n.Err("hub-selfupdate.upgrade_bridge")
	}
	return i18n.Err("hub-selfupdate.upgrade_bridge_version", i18n.Args{"version": version})
}

// A release declares the last predecessor. The ledger reports the live
// generation, while database_generations describes the projected startup.
func (r candidateRequest) needsChain() bool {
	l := r.Snapshot.DatabaseLedgers
	return l != nil && (l.Hub.needsChain(r.Policy.HubFrom) || l.Manager.needsChain(r.Policy.ManagerFrom))
}

func (l *candidateLedger) needsChain(from int64) bool {
	return l != nil && !l.Fresh && from > l.Generation
}

// PreflightDatabaseLedgerArg opts in to the ledger snapshot. Older candidate CLIs reject the flag with exit 2.
const PreflightDatabaseLedgerArg = "--database-ledger"

// RunHubPreflight invokes a publisher-verified candidate with only the selected facts on stdin. Bound time and
// output even if that program hangs or violates the protocol. Candidate diagnostics never enter update status.
func RunHubPreflight(ctx context.Context, binary string, policy HubPolicy, snapshot HubSnapshot) ([]proto.HubUpgradeCheck, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	request := candidateRequest{Format: preflightFormat, Policy: policy.rules, Snapshot: snapshot.data}
	request.RequireChain = request.needsChain()
	var args []string
	if snapshot.data.DatabaseLedgers != nil {
		args = []string{PreflightDatabaseLedgerArg}
	}
	out, err := runCandidatePreflight(ctx, binary, request, args...)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 2 && len(args) != 0 {
		if request.RequireChain {
			return nil, bridgeRequired{recommendedBridgeVersion}
		}
		// The legacy command accepts only generations and rejects unknown JSON fields.
		request.Snapshot.DatabaseLedgers = nil
		out, err = runCandidatePreflight(ctx, binary, request)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	var response candidateResponse
	if err := decodePreflight(out, &response); err != nil || response.Format != preflightFormat || response.Checks == nil {
		return nil, errors.New("candidate Hub preflight returned an invalid response")
	}
	if response.BridgeVersion != "" || request.RequireChain && !response.CheckedChain {
		return nil, bridgeRequired{response.BridgeVersion}
	}
	if snapshot.data.DatabaseGenerations != nil && !response.CheckedDatabaseWrites {
		return nil, errors.New("candidate Hub preflight did not check database writes")
	}
	if !request.RequireChain && response.CheckedChain {
		return nil, errors.New("candidate Hub preflight returned an unsolicited chain response")
	}
	for _, check := range response.Checks {
		if !check.Category.Valid() || !check.Severity.Valid() || !check.Code.Valid() || !check.NextStep.Valid() {
			return nil, errors.New("candidate Hub preflight returned an unknown finding")
		}
		for _, kind := range check.Affected {
			if !kind.Valid() {
				return nil, errors.New("candidate Hub preflight returned an unknown affected object")
			}
		}
	}
	return response.Checks, nil
}

func runCandidatePreflight(ctx context.Context, binary string, request candidateRequest, args ...string) ([]byte, error) {
	payload, err := json.Marshal(request)
	if err != nil || len(payload) > preflightLimit {
		return nil, errors.New("Hub preflight snapshot exceeds the protocol budget")
	}
	cmd := exec.CommandContext(ctx, binary, append([]string{"hub", "preflight"}, args...)...)
	cmd.Env = []string{}
	cmd.Dir = filepath.Dir(binary)
	cmd.Stdin = bytes.NewReader(payload)
	var out candidateOutput
	cmd.Stdout, cmd.WaitDelay = &out, 200*time.Millisecond
	if err := cmd.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok && len(args) != 0 && exit.ExitCode() == 2 {
			return nil, exit // Only a generation-only retry can handle this legacy CLI.
		}
		return nil, errors.New("candidate Hub preflight did not complete")
	}
	return out.buffer.Bytes(), nil
}

type candidateOutput struct{ buffer bytes.Buffer }

func (b *candidateOutput) Write(p []byte) (int, error) {
	if len(p) > preflightLimit-b.buffer.Len() {
		return 0, errors.New("candidate Hub preflight output is too large")
	}
	return b.buffer.Write(p)
}

// ServeHubPreflight is the candidate's read-only command. It opens neither configuration nor PostgreSQL.
func ServeHubPreflight(ctx context.Context, in io.Reader, out io.Writer, binaryBuild int64) error {
	return ServeHubPreflightWithChecks(ctx, in, out, binaryBuild, HubMigrationRegistry(), db.CurrentCompatibility, db.CheckTrackMigrations)
}

// ServeHubPreflightWithRegistry pairs an alternate migration registry with its non-client declaration.
func ServeHubPreflightWithRegistry(ctx context.Context, in io.Reader, out io.Writer, binaryBuild int64, source []byte, registry Registry,
	compatibility func(db.MigrationTrack) db.CompatibilityPolicy) error {
	return serveHubPreflight(in, out, binaryBuild, source, registry, compatibility, db.CheckTrackMigrations)
}

// ServeHubPreflightWithChecks runs the read-only contract including expand-only SQL migration verification.
func ServeHubPreflightWithChecks(ctx context.Context, in io.Reader, out io.Writer, binaryBuild int64, registry Registry,
	compatibility func(db.MigrationTrack) db.CompatibilityPolicy,
	contractCheck func(db.MigrationTrack) ([]db.MigrationContractViolation, error)) error {
	return serveHubPreflight(in, out, binaryBuild, publishedHubPolicy, registry, compatibility, contractCheck)
}

func serveHubPreflight(in io.Reader, out io.Writer, binaryBuild int64, source []byte, registry Registry,
	compatibility func(db.MigrationTrack) db.CompatibilityPolicy,
	contractCheck func(db.MigrationTrack) ([]db.MigrationContractViolation, error)) error {
	if contractCheck == nil {
		contractCheck = db.CheckTrackMigrations
	}
	payload, err := io.ReadAll(io.LimitReader(in, preflightLimit+1))
	if err != nil {
		return err
	}
	var request candidateRequest
	if err := decodePreflight(payload, &request); err != nil || request.Format != preflightFormat || request.Snapshot.Build != binaryBuild {
		return errors.New("invalid candidate Hub preflight request")
	}
	if request.Snapshot.Protocol == 0 {
		request.Snapshot.Protocol = proto.Protocol
	}
	if request.Snapshot.Protocol != proto.Protocol {
		return errors.New("candidate Hub protocol does not match this build")
	}
	if err := request.Policy.verifyCompiled(source, registry); err != nil {
		return err
	}
	policy := HubPolicy{request.Policy}
	if len(request.Snapshot.References) != len(policy.rules.Retired) || len(request.Snapshot.Config) != len(policy.rules.Config) {
		return errors.New("candidate Hub preflight snapshot does not match its declaration")
	}
	if request.RequireChain != request.needsChain() {
		return errors.New("candidate Hub preflight chain requirement does not match the ledger")
	}
	checks := policy.Evaluate(HubSnapshot{request.Snapshot})
	generations := request.Snapshot.DatabaseGenerations
	ledgers := request.Snapshot.DatabaseLedgers
	if request.RequireChain && (generations == nil || generations.Hub == 0 || ledgers.Manager != nil && generations.Manager == 0) {
		return errors.New("missing database generation for candidate Hub preflight")
	}
	writes := generations.checkWrites(func(track db.MigrationTrack, generation int64) bool {
		p := compatibility(track)
		if ledgers == nil {
			// A generation-only caller cannot attest to milestones. Keep its original check.
			return p.SupportsWritesAt(generation)
		}
		ledger := ledgers.forTrack(track)
		if ledger == nil {
			return false
		}
		from := request.Policy.HubFrom
		if track == db.ManagerMigrationTrack() {
			from = request.Policy.ManagerFrom
		}
		if !ledger.Fresh && generation != max(ledger.Generation, from+1) {
			return false
		}
		if ledger.needsChain(from) {
			receipts := make([]db.MigrationReceipt, len(ledger.Receipts))
			for i, receipt := range ledger.Receipts {
				receipts[i] = db.MigrationReceipt{Track: track, Generation: receipt.Generation, UnitID: receipt.Unit}
			}
			_, err := registry.resolveMigrationRange(p, from, ledger.Generation, ledger.Fresh, receipts, ledger.ClassifyAt)
			return err == nil && ledger.LatestMigration > 0
		}
		result, err := ledger.ClassifyAt(p, generation)
		return err == nil && result.Writable
	})
	checks = append(checks, writes...)
	for _, spec := range []struct {
		track    db.MigrationTrack
		affected proto.HubUpgradeAffected
	}{
		{db.HubMigrationTrack(), proto.HubUpgradeAffectedHubDatabase},
		{db.ManagerMigrationTrack(), proto.HubUpgradeAffectedManagerDatabase},
	} {
		violations, err := contractCheck(spec.track)
		if err != nil {
			return err
		}
		if len(violations) != 0 {
			checks = appendDatabaseBlock(checks, spec.affected)
		}
	}
	if checks == nil {
		checks = []proto.HubUpgradeCheck{}
	}
	response := candidateResponse{Format: preflightFormat, Checks: checks, CheckedDatabaseWrites: generations != nil}
	if request.RequireChain {
		response.CheckedChain = len(writes) == 0
		if !response.CheckedChain {
			response.BridgeVersion = recommendedBridgeVersion
		}
	}
	return json.NewEncoder(out).Encode(response)
}
