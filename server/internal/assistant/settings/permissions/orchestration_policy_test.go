package permissions

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

func TestOrchestrationPolicyHelpers(t *testing.T) {
	for _, valid := range []string{OrchestrationGuided, OrchestrationAutonomous} {
		if !ValidOrchestrationPolicy(valid) || NormalizeOrchestrationPolicy(valid) != valid {
			t.Fatalf("%q: valid %v, normalized %q", valid, ValidOrchestrationPolicy(valid), NormalizeOrchestrationPolicy(valid))
		}
	}
	// The retired model_led, in any case or spacing, is still accepted on write and is guided.
	for _, legacy := range []string{"model_led", "MODEL_LED", " model_led ", "Model_Led", "\tmodel_led\n"} {
		if !ValidOrchestrationPolicy(legacy) || !IsLegacyModelLed(legacy) || NormalizeOrchestrationPolicy(legacy) != OrchestrationGuided || IsAutonomousOrchestration(legacy) {
			t.Fatalf("legacy %q is not accepted as guided", legacy)
		}
	}
	for _, invalid := range []string{"", "unknown", "AUTONOMOUS", " autonomous", "balanced", "model-led", "modelled"} {
		if ValidOrchestrationPolicy(invalid) || IsLegacyModelLed(invalid) {
			t.Fatalf("ValidOrchestrationPolicy(%q) = true, want false", invalid)
		}
		if got := NormalizeOrchestrationPolicy(invalid); got != OrchestrationGuided {
			t.Fatalf("NormalizeOrchestrationPolicy(%q) = %q, want guided", invalid, got)
		}
	}
	if !IsAutonomousOrchestration(OrchestrationAutonomous) || IsAutonomousOrchestration(OrchestrationGuided) || IsAutonomousOrchestration("") {
		t.Fatal("only autonomous should report IsAutonomousOrchestration=true")
	}
}

// The one-time migration's matrix: only a stored model_led (any variant) becomes guided, every other field keeps its
// bytes, and a second run changes nothing.
func TestRetireModelLedPolicyMatrix(t *testing.T) {
	const others = `"wake_on":"whatsapp","autopull_idle_directions":true,"autopull_replenish_idle_directions":true,` +
		`"prompt_runtime_slim":false,"prompt_context_dedup":null,"prompt_worker_slim":true,"notes":"x \u003c y","unknown_future":{"a":[1,2]}`
	for _, tc := range []struct {
		name, policy string // policy is the stored JSON value; "" is no key
		changed      bool
	}{
		{"model_led", `"model_led"`, true},
		{"upper", `"MODEL_LED"`, true},
		{"spaced", `" Model_Led "`, true},
		{"guided", `"guided"`, false},
		{"autonomous", `"autonomous"`, false},
		{"empty string", `""`, false},
		{"absent", "", false},
		{"null", `null`, false},
		{"unknown", `"balanced"`, false},
		{"not a string", `7`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := "{" + others
			if tc.policy != "" {
				doc += `,"orchestration_policy":` + tc.policy
			}
			doc += "}"
			var stored map[string]json.RawMessage
			if err := json.Unmarshal([]byte(doc), &stored); err != nil {
				t.Fatal(err)
			}
			before := map[string]string{}
			for k, v := range stored {
				before[k] = string(v)
			}
			if got := RetireModelLedPolicy(stored); got != tc.changed {
				t.Fatalf("changed = %v, want %v", got, tc.changed)
			}
			for k, v := range before {
				want := v
				if k == "orchestration_policy" && tc.changed {
					want = `"guided"`
				}
				if string(stored[k]) != want {
					t.Fatalf("%s = %s, want %s", k, stored[k], want)
				}
			}
			if len(stored) != len(before) {
				t.Fatalf("keys changed: %d -> %d", len(before), len(stored))
			}
			if RetireModelLedPolicy(stored) {
				t.Fatal("a second run changed the settings again")
			}
		})
	}
	if RetireModelLedPolicy(nil) {
		t.Fatal("no settings changed")
	}
}

func TestOrchestrationPolicyNotice(t *testing.T) {
	for raw, want := range map[string]string{`"model_led"`: NoticeModelLedRetired, `" MODEL_LED "`: NoticeModelLedRetired,
		`"guided"`: "", `"autonomous"`: "", `null`: "", `7`: "", ``: ""} {
		var in json.RawMessage
		if raw != "" {
			in = json.RawMessage(raw)
		}
		if got := OrchestrationPolicyNotice(in); got != want {
			t.Fatalf("OrchestrationPolicyNotice(%s) = %q, want %q", raw, got, want)
		}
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
	for _, raw := range []string{`""`, `null`, `true`, `17`, `{}`, `"unknown"`, `"AUTONOMOUS"`, `"model-led"`} {
		out = ""
		code, err := ValidateOrchestrationPolicyHTTP(json.RawMessage(raw), &yes, &out)
		if err == nil || code != "" || out != "" {
			t.Fatalf("invalid %s: code=%q err=%v out=%q", raw, code, err, out)
		}
	}

	// guided and the retired model_led (saved as guided) succeed without confirm_autonomous (including explicit false or nil).
	for _, policy := range []string{OrchestrationGuided, "model_led", "MODEL_LED", " model_led "} {
		for _, confirm := range []*bool{nil, &no, &yes} {
			out = ""
			code, err := ValidateOrchestrationPolicyHTTP(json.RawMessage(`"`+policy+`"`), confirm, &out)
			if err != nil || code != "" || out != OrchestrationGuided {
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

func TestValidateOrchestrationPolicyToolWrite(t *testing.T) {
	for _, policy := range []string{OrchestrationGuided, "model_led", "MODEL_LED", " model_led "} {
		got, err := ValidateOrchestrationPolicyToolWrite(json.RawMessage(`"` + policy + `"`))
		if err != nil || got != OrchestrationGuided {
			t.Fatalf("tool write %s: got=%q err=%v", policy, got, err)
		}
	}

	if got, err := ValidateOrchestrationPolicyToolWrite(json.RawMessage(`"autonomous"`)); err != nil || got != OrchestrationAutonomous {
		t.Fatalf("tool write autonomous must be accepted for owner confirmation card: got=%q err=%v", got, err)
	}

	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		card := OrchestrationPolicyCardText(lang, OrchestrationGuided, OrchestrationAutonomous)
		if !strings.Contains(card, OrchestrationGuided+" -> "+OrchestrationAutonomous) {
			t.Fatalf("card text missing transition for lang=%s: %q", lang, card)
		}
	}

	for _, bad := range []string{`""`, `null`, `true`, `123`, `"invalid"`, `"AUTONOMOUS"`, `" autonomous"`} {
		if got, err := ValidateOrchestrationPolicyToolWrite(json.RawMessage(bad)); err == nil || got != "" {
			t.Fatalf("tool write invalid %s: got=%q err=%v", bad, got, err)
		}
	}
}
