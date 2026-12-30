package db

import (
	"crypto/sha256"
	"io/fs"
	"path"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestTurnExecutionConfigMigration checks the new nullable jsonb column is
// added expand-only and historical rows keep a NULL snapshot.
func TestTurnExecutionConfigMigration(t *testing.T) {
	files, err := fs.Glob(migrations, "migrations/manager/*_turn_execution_config.sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("turn execution config migration: %v %v", files, err)
	}
	version, err := migrationVersion(path.Base(files[0]))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	d, err := Attach(ctx, freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)

	if err := d.migrateFrom(ctx, buildOf(t, func(v int64) bool { return v < version }, nil)); err != nil {
		t.Fatal(err)
	}
	if err := d.AdoptConversation(ctx, "legacy-machine", "legacy-chat", "legacy-segment", "claude", "source"); err != nil {
		t.Fatal(err)
	}
	// Simulate a row written by the previous binary before the column existed.
	if _, err := d.pool.Exec(ctx, `INSERT INTO conversation_turn_executions(
		logical_machine,logical_session,client_msg_id,epoch,segment_id,segment_machine,segment_session,
		owner_generation,stop_generation,input_seq,config_fingerprint)
		VALUES($1,$2,$3,1,'legacy-segment','legacy-machine','legacy-chat',1,0,0,'')`,
		"legacy-machine", "legacy-chat", "legacy-input"); err != nil {
		t.Fatal(err)
	}

	if err := d.migrateFrom(ctx, buildOf(t, func(v int64) bool { return v <= version }, nil)); err != nil {
		t.Fatal(err)
	}
	var nullable, dataType string
	if err := d.pool.QueryRow(ctx, `SELECT is_nullable, data_type FROM information_schema.columns
		WHERE table_name='conversation_turn_executions' AND column_name='execution_config'`).
		Scan(&nullable, &dataType); err != nil {
		t.Fatalf("execution_config column: %v", err)
	}
	if nullable != "YES" || dataType != "jsonb" {
		t.Fatalf("execution_config = nullable %q type %q, want YES/jsonb", nullable, dataType)
	}
	var snapshot *TurnExecutionConfig
	if err := d.pool.QueryRow(ctx, `SELECT execution_config FROM conversation_turn_executions
		WHERE client_msg_id='legacy-input'`).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot != nil {
		t.Fatalf("historical row snapshot = %+v, want NULL", snapshot)
	}

	// Re-running the migration ledger is a no-op, as on every manager restart.
	if err := d.migrateFrom(ctx, buildOf(t, func(v int64) bool { return v <= version }, nil)); err != nil {
		t.Fatalf("repeat migration: %v", err)
	}
}

func testExecutionConfig() *TurnExecutionConfig {
	model, effort := "claude-opus", ""
	return &TurnExecutionConfig{
		Launcher:               "claude",
		Model:                  &model,
		Effort:                 &effort,
		PermissionModeExplicit: true,
		ModelFingerprint:       "model-fp",
		ProcFingerprint:        "proc-fp",
		Exec:                   &proto.ExecTurn{WireModel: "wire-model"},
		Orchestrator:           &proto.OrchestratorConfig{Planner: "planner"},
	}
}

func requireConfigRoundTrip(t *testing.T, got *TurnExecutionConfig, want *TurnExecutionConfig) {
	t.Helper()
	if got == nil {
		t.Fatal("execution config missing")
	}
	if got.Launcher != want.Launcher || got.PermissionMode != want.PermissionMode ||
		!got.PermissionModeExplicit || got.ModelFingerprint != want.ModelFingerprint ||
		got.ProcFingerprint != want.ProcFingerprint {
		t.Fatalf("scalar config mismatch: %+v", got)
	}
	if got.Model == nil || *got.Model != *want.Model || got.Effort == nil || *got.Effort != *want.Effort {
		t.Fatalf("model/effort pointers mismatch: %+v", got)
	}
	if got.Exec == nil || got.Exec.WireModel != want.Exec.WireModel ||
		got.Orchestrator == nil || got.Orchestrator.Planner != want.Orchestrator.Planner {
		t.Fatalf("nested config mismatch: %+v", got)
	}
}

func TestTurnExecutionConfigRoundTrip(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	if err := d.AdoptConversationAliases(ctx, "m", "chat", "seg", "claude", "claude", "h", nil); err != nil {
		t.Fatal(err)
	}
	want := testExecutionConfig()
	hash := sha256.Sum256([]byte("config"))
	if err := d.RecordOwnerTurnInput(ctx, "m", "chat", "input-1", 1, hash[:], hash[:], want); err != nil {
		t.Fatal(err)
	}

	rows, err := d.RecoverableTurns(ctx, "m", "chat", 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("RecoverableTurns: %d rows err=%v", len(rows), err)
	}
	requireConfigRoundTrip(t, rows[0].ExecutionConfig, want)

	interrupted, err := d.InterruptedTurns(ctx, time.Now().Add(time.Hour), TurnExecution{}, 10)
	if err != nil || len(interrupted) != 1 {
		t.Fatalf("InterruptedTurns: %d rows err=%v", len(interrupted), err)
	}
	requireConfigRoundTrip(t, interrupted[0].ExecutionConfig, want)

	reply, err := d.TurnExecutionForReply(ctx, "m", "chat", "input-1")
	if err != nil || reply == nil {
		t.Fatalf("TurnExecutionForReply: %v %v", reply, err)
	}
	requireConfigRoundTrip(t, reply.ExecutionConfig, want)

	// ClaimTurnResume scans the same columns; a fence mismatch declines and
	// still returns the scanned row for the caller.
	claim, err := d.ClaimTurnResume(ctx, TurnResumeFence{
		Machine: "m", Session: "chat", ClientMsgID: "input-1", Epoch: 999,
		SegmentID: "seg", OwnerGeneration: 1, StopGeneration: 0,
		CheckpointRef: "ref", CheckpointSeq: 1,
	}, "token", time.Minute)
	if err != nil || claim == nil || claim.Turn == nil {
		t.Fatalf("ClaimTurnResume claim=%+v err=%v", claim, err)
	}
	requireConfigRoundTrip(t, claim.Turn.ExecutionConfig, want)
}

func TestTurnExecutionConfigImmutableOnRetry(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	if err := d.AdoptConversationAliases(ctx, "m", "chat", "seg", "claude", "claude", "h", nil); err != nil {
		t.Fatal(err)
	}
	first := testExecutionConfig()
	hash := sha256.Sum256([]byte("first"))
	if err := d.RecordOwnerTurnInput(ctx, "m", "chat", "input-1", 1, hash[:], hash[:], first); err != nil {
		t.Fatal(err)
	}
	second := testExecutionConfig()
	second.Launcher = "codex"
	otherModel := "other-model"
	second.Model = &otherModel
	if err := d.RecordOwnerTurnInput(ctx, "m", "chat", "input-1", 1, hash[:], hash[:], second); err != nil {
		t.Fatal(err)
	}
	row, err := d.TurnExecutionForReply(ctx, "m", "chat", "input-1")
	if err != nil || row == nil || row.ExecutionConfig == nil {
		t.Fatalf("read row: %+v err=%v", row, err)
	}
	if row.ExecutionConfig.Launcher != "claude" || row.ExecutionConfig.Model == nil || *row.ExecutionConfig.Model != "claude-opus" {
		t.Fatalf("retry replaced the snapshot: %+v", row.ExecutionConfig)
	}
}

func TestTurnExecutionConfigSystemCannotReplaceOwner(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	if err := d.AdoptConversationAliases(ctx, "m", "chat", "seg", "claude", "claude", "h", nil); err != nil {
		t.Fatal(err)
	}
	owner := testExecutionConfig()
	hash := sha256.Sum256([]byte("owner"))
	if err := d.RecordOwnerTurnInput(ctx, "m", "chat", "owner-1", 1, hash[:], hash[:], owner); err != nil {
		t.Fatal(err)
	}
	sysCfg := testExecutionConfig()
	sysCfg.Launcher = "codex"
	if err := d.RecordSystemTurnInput(ctx, "m", "chat", "sys-turn:cron-1", 1, hash[:], hash[:], sysCfg); err != nil {
		t.Fatal(err)
	}
	rows, err := d.RecoverableTurns(ctx, "m", "chat", 10)
	if err != nil || len(rows) != 1 || rows[0].ClientMsgID != "owner-1" {
		t.Fatalf("system turn replaced owner: rows=%+v err=%v", rows, err)
	}
	requireConfigRoundTrip(t, rows[0].ExecutionConfig, owner)
}
