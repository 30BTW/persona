package turnresume

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTurnConfigFromParamsWhitelist(t *testing.T) {
	model, effort := "claude-opus", "high"
	exec := proto.ExecTurn{
		Spec:       proto.ExecutionSpec{Model: "canonical-model"},
		WireModel:  "wire-model",
		WireEffort: "wire-effort",
	}
	orchestrator := &proto.OrchestratorConfig{Planner: "planner", Executor: "executor"}
	params := map[string]any{
		"launcher":                               "claude",
		"model":                                  model,
		"effort":                                 effort,
		"permission_mode":                        "plan",
		assistantwire.DefaultPermissionModeParam: "default",
		assistantwire.PermissionModeExplicitParam: true,
		"model_fingerprint":                       "model-fp",
		"proc_fingerprint":                        "proc-fp",
		"exec":                                    exec,
		"orchestrator":                            orchestrator,
		"session_id":                              "session-id",
		"text":                                    "message body",
		"authorization":                           "secret-token",
		"config_dir":                              "/secret/path",
		"machine_id":                              "machine",
	}

	cfg := turnConfigFromParams(params)
	if cfg.Launcher != "claude" || cfg.Model == nil || *cfg.Model != model ||
		cfg.Effort == nil || *cfg.Effort != effort || cfg.PermissionMode != "plan" ||
		!cfg.PermissionModeExplicit ||
		cfg.ModelFingerprint != "model-fp" || cfg.ProcFingerprint != "proc-fp" {
		t.Fatalf("extracted config incomplete: %+v", cfg)
	}
	// The manager default-permission provenance param must never enter the
	// snapshot or the resume params (it is not a conversation choice).
	resumeParams := map[string]any{}
	putTurnConfig(resumeParams, cfg)
	if _, ok := resumeParams[assistantwire.DefaultPermissionModeParam]; ok {
		t.Fatalf("resume params carried default_permission_mode: %+v", resumeParams)
	}
	if cfg.Exec == nil || cfg.Exec.WireModel != "wire-model" || cfg.Exec.Spec.Model != "canonical-model" {
		t.Fatalf("exec not copied: %+v", cfg.Exec)
	}
	if cfg.Orchestrator == nil || cfg.Orchestrator.Planner != "planner" {
		t.Fatalf("orchestrator not copied: %+v", cfg.Orchestrator)
	}

	// The snapshot owns its values: mutating the caller's params must not change it.
	orchestrator.Planner = "changed"
	params["exec"] = proto.ExecTurn{WireModel: "changed"}
	if cfg.Orchestrator.Planner != "planner" || cfg.Exec.WireModel != "wire-model" {
		t.Fatalf("snapshot aliased caller values: %+v %+v", cfg.Orchestrator, cfg.Exec)
	}

	// A present but empty model is distinct from an absent one.
	empty := turnConfigFromParams(map[string]any{"model": ""})
	if empty.Model == nil || *empty.Model != "" {
		t.Fatalf("empty model pointer = %v, want non-nil empty", empty.Model)
	}
	if turnConfigFromParams(map[string]any{}).Model != nil {
		t.Fatal("absent model must stay nil")
	}
}

func TestCompleteTurnConfigFromActiveSegment(t *testing.T) {
	active := logwire.Segment{
		Launcher: "claude", Model: "segment-model", Effort: "segment-effort", PermissionMode: "plan",
	}
	for _, tc := range []struct {
		name    string
		segment logwire.Segment
		config  db.TurnExecutionConfig
		want    db.TurnExecutionConfig
	}{
		{
			name:   "no binding inherits launcher model effort and mode",
			config: db.TurnExecutionConfig{},
			want: db.TurnExecutionConfig{
				Launcher: "claude", Model: strPtr("segment-model"), Effort: strPtr("segment-effort"),
				PermissionMode: "plan",
			},
		},
		{
			name:   "existing launcher binding keeps missing model",
			config: db.TurnExecutionConfig{Launcher: "codex"},
			want: db.TurnExecutionConfig{
				Launcher: "codex", PermissionMode: "plan",
			},
		},
		{
			name:   "explicit mode is not overwritten",
			config: db.TurnExecutionConfig{Launcher: "claude", PermissionMode: "bypass"},
			want: db.TurnExecutionConfig{
				Launcher: "claude", PermissionMode: "bypass",
			},
		},
		{
			name:   "missing permission mode inherits segment plan mode",
			config: db.TurnExecutionConfig{Launcher: "claude"},
			want: db.TurnExecutionConfig{
				Launcher: "claude", PermissionMode: "plan",
			},
		},
		{
			name: "segment effort without model is not filled",
			segment: logwire.Segment{
				Launcher: "claude", Effort: "high", PermissionMode: "plan",
			},
			config: db.TurnExecutionConfig{},
			want: db.TurnExecutionConfig{
				Launcher: "claude", PermissionMode: "plan",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seg := active
			if tc.segment.Launcher != "" || tc.segment.Effort != "" {
				seg = tc.segment
			}
			got := completeTurnConfig(tc.config, seg)
			if !equalConfig(got, tc.want) {
				t.Fatalf("complete = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestPutTurnConfig(t *testing.T) {
	exec := proto.ExecTurn{WireModel: "wire"}
	orch := &proto.OrchestratorConfig{Planner: "p"}
	params := map[string]any{"session_id": "keep"}
	config := db.TurnExecutionConfig{
		Launcher: "claude", Model: strPtr(""), Effort: strPtr("high"),
		PermissionMode: "plan", PermissionModeExplicit: true,
		ModelFingerprint: "mf", ProcFingerprint: "pf", Exec: &exec, Orchestrator: orch,
	}
	putTurnConfig(params, config)

	if params["session_id"] != "keep" {
		t.Fatalf("put replaced unrelated params: %+v", params)
	}
	if params["model"] != "" {
		t.Fatalf("empty model pointer must emit empty string, got %v", params["model"])
	}
	if params["effort"] != "high" || params["launcher"] != "claude" ||
		params["permission_mode"] != "plan" ||
		params[assistantwire.PermissionModeExplicitParam] != true ||
		params["model_fingerprint"] != "mf" || params["proc_fingerprint"] != "pf" {
		t.Fatalf("put omitted fields: %+v", params)
	}
	if _, ok := params[assistantwire.DefaultPermissionModeParam]; ok {
		t.Fatalf("put emitted default_permission_mode: %+v", params)
	}
	if _, ok := params["exec"].(proto.ExecTurn); !ok {
		t.Fatalf("exec not restored as value: %T", params["exec"])
	}
	if _, ok := params["orchestrator"].(*proto.OrchestratorConfig); !ok {
		t.Fatalf("orchestrator not restored as pointer: %T", params["orchestrator"])
	}

	empty := map[string]any{}
	putTurnConfig(empty, db.TurnExecutionConfig{})
	if len(empty) != 0 {
		t.Fatalf("empty config wrote params: %+v", empty)
	}
}

func strPtr(s string) *string { return &s }

func equalConfig(a, b db.TurnExecutionConfig) bool {
	if a.Launcher != b.Launcher || a.PermissionMode != b.PermissionMode ||
		a.PermissionModeExplicit != b.PermissionModeExplicit ||
		a.ModelFingerprint != b.ModelFingerprint || a.ProcFingerprint != b.ProcFingerprint {
		return false
	}
	if (a.Model == nil) != (b.Model == nil) || (a.Model != nil && *a.Model != *b.Model) {
		return false
	}
	if (a.Effort == nil) != (b.Effort == nil) || (a.Effort != nil && *a.Effort != *b.Effort) {
		return false
	}
	return true
}
