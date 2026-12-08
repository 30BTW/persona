package settings

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestOrchestrationPolicyHelpers(t *testing.T) {
	for _, valid := range []string{OrchestrationGuided, OrchestrationModelLed, OrchestrationAutonomous} {
		if !ValidOrchestrationPolicy(valid) {
			t.Fatalf("ValidOrchestrationPolicy(%q) = false, want true", valid)
		}
		if got := NormalizeOrchestrationPolicy(valid); got != valid {
			t.Fatalf("NormalizeOrchestrationPolicy(%q) = %q, want %q", valid, got, valid)
		}
	}
	for _, invalid := range []string{"", "unknown", "MODEL_LED", "AUTONOMOUS", "balanced"} {
		if ValidOrchestrationPolicy(invalid) {
			t.Fatalf("ValidOrchestrationPolicy(%q) = true, want false", invalid)
		}
		if got := NormalizeOrchestrationPolicy(invalid); got != OrchestrationGuided {
			t.Fatalf("NormalizeOrchestrationPolicy(%q) = %q, want guided", invalid, got)
		}
	}

	if UsesModelLedOrchestration("") || UsesModelLedOrchestration(OrchestrationGuided) || UsesModelLedOrchestration("unknown") {
		t.Fatal("guided/empty/unknown must not enable model_led orchestration")
	}
	if !UsesModelLedOrchestration(OrchestrationModelLed) || !UsesModelLedOrchestration(OrchestrationAutonomous) {
		t.Fatal("both model_led and autonomous must inherit Model-Led orchestration")
	}
	if IsAutonomousOrchestration(OrchestrationGuided) || IsAutonomousOrchestration(OrchestrationModelLed) || IsAutonomousOrchestration("") {
		t.Fatal("only autonomous should report IsAutonomousOrchestration=true")
	}
	if !IsAutonomousOrchestration(OrchestrationAutonomous) {
		t.Fatal("autonomous must report IsAutonomousOrchestration=true")
	}
}

func TestValidateOrchestrationPolicyHTTP(t *testing.T) {
	yes, no := true, false

	// Absent raw field is a no-op.
	var out string
	if code, err := ValidateOrchestrationPolicyHTTP(nil, nil, &out); code != "" || err != nil || out != "" {
		t.Fatalf("nil raw: code=%q err=%v out=%q", code, err, out)
	}

	// Invalid inputs fail with 400 and no special error code.
	for _, raw := range []string{`""`, `null`, `true`, `17`, `{}`, `"unknown"`, `"AUTONOMOUS"`} {
		out = ""
		code, err := ValidateOrchestrationPolicyHTTP(json.RawMessage(raw), &yes, &out)
		if err == nil || code != "" || out != "" {
			t.Fatalf("invalid %s: code=%q err=%v out=%q", raw, code, err, out)
		}
	}

	// guided and model_led succeed without confirm_autonomous (including explicit false or nil).
	for _, policy := range []string{OrchestrationGuided, OrchestrationModelLed} {
		for _, confirm := range []*bool{nil, &no, &yes} {
			out = ""
			code, err := ValidateOrchestrationPolicyHTTP(json.RawMessage(`"`+policy+`"`), confirm, &out)
			if err != nil || code != "" || out != policy {
				t.Fatalf("policy=%s confirm=%v: code=%q err=%v out=%q", policy, confirm, code, err, out)
			}
		}
	}

	// autonomous without confirm_autonomous=true fails with CodeAutonomousConfirmRequired.
	for _, confirm := range []*bool{nil, &no} {
		out = ""
		code, err := ValidateOrchestrationPolicyHTTP(json.RawMessage(`"autonomous"`), confirm, &out)
		if err == nil || code != CodeAutonomousConfirmRequired || out != "" {
			t.Fatalf("autonomous confirm=%v: code=%q err=%v out=%q", confirm, code, err, out)
		}
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			if msg := i18n.Localize(err, lang); strings.TrimSpace(msg) == "" {
				t.Fatalf("empty localized error for lang=%s", lang)
			}
		}
	}

	// autonomous with confirm_autonomous=true succeeds.
	out = ""
	if code, err := ValidateOrchestrationPolicyHTTP(json.RawMessage(`"autonomous"`), &yes, &out); err != nil || code != "" || out != OrchestrationAutonomous {
		t.Fatalf("autonomous confirm=true: code=%q err=%v out=%q", code, err, out)
	}
}

func TestValidateOrchestrationPolicyToolWriteBlocksAutonomous(t *testing.T) {
	for _, policy := range []string{OrchestrationGuided, OrchestrationModelLed} {
		got, err := ValidateOrchestrationPolicyToolWrite(json.RawMessage(`"` + policy + `"`))
		if err != nil || got != policy {
			t.Fatalf("tool write %s: got=%q err=%v", policy, got, err)
		}
	}

	if got, err := ValidateOrchestrationPolicyToolWrite(json.RawMessage(`"autonomous"`)); err == nil || got != "" {
		t.Fatalf("tool write autonomous must be refused: got=%q err=%v", got, err)
	} else {
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			if msg := i18n.Localize(err, lang); strings.TrimSpace(msg) == "" {
				t.Fatalf("empty localized autonomous_owner_settings_only for lang=%s", lang)
			}
		}
	}

	for _, bad := range []string{`""`, `null`, `true`, `123`, `"invalid"`} {
		if got, err := ValidateOrchestrationPolicyToolWrite(json.RawMessage(bad)); err == nil || got != "" {
			t.Fatalf("tool write invalid %s: got=%q err=%v", bad, got, err)
		}
	}
}

func TestBuildModelLedBundlePreviewPreservesAutonomousCurrentPolicy(t *testing.T) {
	snap := NewModelLedBundleSnapshot(
		assistantwire.ManagerID("assistant"),
		NewModelLedBundleValues(OrchestrationAutonomous, "supervised", true, "all", true, 15, false),
		nil,
		nil,
		nil,
	)
	preview := BuildModelLedBundlePreview(snap)
	if preview.CurrentPolicy != OrchestrationAutonomous {
		t.Fatalf("CurrentPolicy = %q, want %q", preview.CurrentPolicy, OrchestrationAutonomous)
	}
	if preview.TargetPolicy != ModelLedTargetPolicy || preview.PolicyAlreadyMet {
		t.Fatalf("expected TargetPolicy=model_led and PolicyAlreadyMet=false, got %+v", preview)
	}
	formatted, err := FormatModelLedBundleToolPreview(preview)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(formatted, "never escalates to autonomous") {
		t.Fatalf("expected autonomous safety guidance in tool preview, got: %s", formatted)
	}
}

func TestAutopullAppliedSummariesAlignWithAutonomous(t *testing.T) {
	idle := AutopullIdleAppliedSummary("assistant.autopull_idle_directions", true)
	if !strings.Contains(idle, "model_led or autonomous") || !strings.Contains(idle, "auto_supervision_mode is all or outcomes") {
		t.Fatalf("AutopullIdleAppliedSummary = %q, want model_led or autonomous and auto_supervision_mode is all or outcomes", idle)
	}
	rep := AutopullReplenishAppliedSummary("assistant.autopull_replenish_idle_directions", true, "all", "assistant.autopull_idle_directions")
	if !strings.Contains(rep, "model_led or autonomous") || !strings.Contains(rep, "auto_supervision_mode is all,") {
		t.Fatalf("AutopullReplenishAppliedSummary = %q, want model_led or autonomous and auto_supervision_mode is all", rep)
	}
	idleAbout := ManagerEntry("assistant.autopull_idle_directions", nil).About
	if !strings.Contains(idleAbout, "model_led or autonomous") || !strings.Contains(idleAbout, "auto_supervision_mode is all or outcomes") {
		t.Fatalf("catalog autopull_idle_directions.About = %q", idleAbout)
	}
	repAbout := ManagerEntry("assistant.autopull_replenish_idle_directions", nil).About
	if !strings.Contains(repAbout, "model_led or autonomous") || !strings.Contains(repAbout, "auto_supervision_mode is all,") {
		t.Fatalf("catalog autopull_replenish_idle_directions.About = %q", repAbout)
	}
}
