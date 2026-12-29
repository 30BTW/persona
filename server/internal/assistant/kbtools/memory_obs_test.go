package kbtools

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRefreshLabelsStayWithinClosedSets(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"event", "event"},
		{"fallback_ttl", "fallback_ttl"},
		{"", "unknown"},
		{"provider-specific detail that must not become a label", "other"},
	} {
		if got := ReasonLabel(tc.raw); got != tc.want {
			t.Errorf("ReasonLabel(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
	for _, tc := range []struct{ raw, want string }{
		{"work_space", "work_space"},
		{"", "unknown"},
		{"qa-space-slug", "other"},
	} {
		if got := SceneLabel(tc.raw); got != tc.want {
			t.Errorf("SceneLabel(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestStandingOverThresholdLogHasOnlyBoundedFields(t *testing.T) {
	t.Setenv(memoryapp.EnvStandingWarnBytes, "")
	t.Setenv(memoryapp.EnvStandingWarnMainBytes, "10")
	var line string
	logf := func(format string, args ...any) { line = fmt.Sprintf(format, args...) }
	entries := []proto.AssistantEntry{{ID: memoryapp.ExtensionEntryIDPrefix + "secret-entry-id", Text: "qa: a standing rule"}}
	ObserveStanding(logf, "leader", "work_space", entries, "heading and a rendered row with the secret-entry-id")
	for _, want := range []string{"role=leader", "scene=work_space", "entries=1", "sent=all", "warn_bytes=10"} {
		if !strings.Contains(line, want) {
			t.Errorf("log %q missing %q", line, want)
		}
	}
	if strings.Contains(line, "secret-entry-id") {
		t.Fatalf("over-threshold log leaked an entry id: %q", line)
	}
}

func TestHandoffRulesOverThresholdLogCountsOnlyRules(t *testing.T) {
	t.Setenv(memoryapp.EnvStandingWarnBytes, "")
	t.Setenv(memoryapp.EnvStandingWarnMainBytes, "")
	t.Setenv(memoryapp.EnvStandingWarnOtherBytes, "10")
	var line string
	logf := func(format string, args ...any) { line = fmt.Sprintf(format, args...) }
	ruleIDs := []string{memoryapp.ExtensionEntryIDPrefix + "rule-a", memoryapp.ExtensionEntryIDPrefix + "rule-b"}
	selected := []proto.AssistantEntry{
		{ID: proto.AssistantEntryID(ruleIDs[0]), Text: strings.Repeat("r", 32)},
		{ID: proto.AssistantEntryID(ruleIDs[1]), Text: strings.Repeat("r", 32)},
		{ID: "fact-big", Text: strings.Repeat("f", 4096)},
	}
	ObserveHandoffRules(logf, "worker", "dev_agent_handoff", selected, ruleIDs)
	for _, want := range []string{"[handoff_rules]", "role=worker", "scene=dev_agent_handoff", "entries=2", "text_bytes=64", "warn_bytes=10", "sent=all"} {
		if !strings.Contains(line, want) {
			t.Errorf("log %q missing %q", line, want)
		}
	}
	if strings.Contains(line, "rule-a") || strings.Contains(line, "rule-b") {
		t.Fatalf("handoff log leaked an entry id: %q", line)
	}
	line = ""
	t.Setenv(memoryapp.EnvStandingWarnOtherBytes, "100000")
	ObserveHandoffRules(logf, "worker", "dev_agent_handoff", selected, ruleIDs)
	if line != "" {
		t.Fatalf("below-threshold handoff log = %q", line)
	}
}
