package upgrade

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type candidateRequest struct {
	Format   int             `json:"format"`
	Policy   hubPolicyWire   `json:"policy"`
	Snapshot hubSnapshotWire `json:"snapshot"`
}

type candidateResponse struct {
	Format                int                     `json:"format"`
	Checks                []proto.HubUpgradeCheck `json:"checks"`
	CheckedDatabaseWrites bool                    `json:"checked_database_writes,omitempty"`
}

// PreflightDatabaseLedgerArg opts in to the ledger snapshot. Older candidate CLIs reject the flag with exit 2.
const PreflightDatabaseLedgerArg = "--database-ledger"

// RunHubPreflight invokes a publisher-verified candidate with only the selected facts on stdin. Bound time and
// output even if that program hangs or violates the protocol. Candidate diagnostics never enter update status.
func RunHubPreflight(ctx context.Context, binary string, policy HubPolicy, snapshot HubSnapshot) ([]proto.HubUpgradeCheck, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	request := candidateRequest{preflightFormat, policy.rules, snapshot.data}
	var args []string
	if snapshot.data.DatabaseLedgers != nil {
		args = []string{PreflightDatabaseLedgerArg}
	}
	out, err := runCandidatePreflight(ctx, binary, request, args...)
	var exit *exec.ExitError
	if len(args) != 0 && errors.As(err, &exit) && exit.ExitCode() == 2 {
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
	if snapshot.data.DatabaseGenerations != nil && !response.CheckedDatabaseWrites {
		return nil, errors.New("candidate Hub preflight did not check database writes")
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
			return nil, exit // the old CLI rejected the argument; this is the only reason to retry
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
	return ServeHubPreflightWithRegistry(ctx, in, out, binaryBuild, HubMigrationRegistry(), db.CurrentCompatibility)
}

// ServeHubPreflightWithRegistry runs the read-only contract for the units wired into this candidate.
func ServeHubPreflightWithRegistry(ctx context.Context, in io.Reader, out io.Writer, binaryBuild int64, registry Registry,
	compatibility func(db.MigrationTrack) db.CompatibilityPolicy) error {
	return ServeHubPreflightWithChecks(ctx, in, out, binaryBuild, registry, compatibility, db.CheckTrackMigrations)
}

// ServeHubPreflightWithChecks runs the read-only contract including expand-only SQL migration verification.
func ServeHubPreflightWithChecks(ctx context.Context, in io.Reader, out io.Writer, binaryBuild int64, registry Registry,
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
	raw, err := json.Marshal(request.Policy)
	if err != nil {
		return err
	}
	policy, err := ParseHubPolicy(raw)
	if err != nil {
		return err
	}
	if err := policy.checkMigrations(registry); err != nil {
		return err
	}
	if len(request.Snapshot.References) != len(policy.rules.Retired) || len(request.Snapshot.Config) != len(policy.rules.Config) {
		return errors.New("candidate Hub preflight snapshot does not match its declaration")
	}
	request.Snapshot.Protocol = proto.Protocol
	checks := policy.Evaluate(HubSnapshot{request.Snapshot})
	generations := request.Snapshot.DatabaseGenerations
	ledgers := request.Snapshot.DatabaseLedgers
	checks = append(checks, generations.checkWrites(func(track db.MigrationTrack, generation int64) bool {
		p := compatibility(track)
		if ledgers == nil {
			// A generation-only caller cannot attest to milestones. Keep its original check.
			return p.SupportsWritesAt(generation)
		}
		ledger := ledgers.Hub
		if track == db.ManagerMigrationTrack() {
			ledger = ledgers.Manager
		}
		if ledger == nil {
			return false
		}
		result, err := ledger.ClassifyAt(p, generation)
		return err == nil && result.Writable
	})...)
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
		if len(violations) == 0 {
			continue
		}
		already := slices.ContainsFunc(checks, func(c proto.HubUpgradeCheck) bool {
			return c.Code == proto.HubUpgradeCodeDatabaseIncompatible && slices.Contains(c.Affected, spec.affected)
		})
		if !already {
			checks = append(checks, finding(DBCategory(), false, proto.HubUpgradeCodeDatabaseIncompatible,
				spec.affected, proto.HubUpgradeNextStepReviewUpdate))
		}
	}
	if checks == nil {
		checks = []proto.HubUpgradeCheck{}
	}
	return json.NewEncoder(out).Encode(candidateResponse{
		Format: preflightFormat, Checks: checks, CheckedDatabaseWrites: generations != nil,
	})
}
