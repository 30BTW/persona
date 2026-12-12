package launchadapt

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestReadonlyRefusalCopyIsEntrySpecificAndStable(t *testing.T) {
	d := assistantwire.LaunchFailureDetail{
		Runtime: "agy",
		Alternatives: []assistantwire.LaunchAlternative{
			{Runtime: "codex"}, {Runtime: "claude"}, {Runtime: "codex"},
		},
	}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		ro := formatReadonlyFailure(d, assistantwire.LaunchFailureContext{
			Lang: lang, Asked: "agy", AgentLabel: "Antigravity", EntryPoint: "a2a_send",
		})
		if strings.Contains(ro.Message, "readonly=false") || strings.Contains(ro.Message, "readonly false") {
			t.Fatalf("%s dispatch refusal advises a nonexistent writable flag: %s", lang, ro.Message)
		}
		if !strings.Contains(ro.Message, "capability=workspace") {
			t.Fatalf("%s dispatch refusal lacks the real workspace alternative: %s", lang, ro.Message)
		}
		if ro.Launchers != "claude, codex" {
			t.Fatalf("%s alternatives = %q, want stable claude, codex", lang, ro.Launchers)
		}
	}

	task := formatReadonlyFailure(d, assistantwire.LaunchFailureContext{Lang: "en", Asked: "agy", EntryPoint: "task_plan"})
	if !strings.Contains(task.Message, "read-only task") {
		t.Fatalf("task_plan wording lost its task context: %s", task.Message)
	}
}
