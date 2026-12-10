package prompts

import (
	"strings"
	"testing"
)

func TestSupervisionRoleInstructionsPreserveTheFullPolicy(t *testing.T) {
	// Which parts a role gets is the assistant's (supervisionPolicy, from supervisionrole);
	// here each combination a role can get is held to the full policy.
	parts := map[string]SupervisionParts{
		"main":       {Main: true, StartRemedies: true},
		"leader":     {Leader: true, StartRemedies: true},
		"background": {Background: true},
		"side":       {StartRemedies: true},
	}
	rendered := make(map[string]string, len(parts))
	for name, p := range parts {
		text := RenderSupervisionInstructionsFor(p)
		if text == "" {
			t.Fatalf("%s: empty policy", name)
		}
		rendered[name] = text
	}
	full := RenderSupervisionInstructions()
	fullLines := strings.Split(full, "\n")
	for role, text := range rendered {
		at := 0
		for _, line := range strings.Split(text, "\n") {
			if line == "" {
				continue
			}
			for at < len(fullLines) && fullLines[at] != line {
				at++
			}
			if at == len(fullLines) {
				t.Fatalf("%s contains new, changed, or reordered policy line: %q", role, line)
			}
			at++
		}
	}
	leaderOnly := []string{
		"- A direction (leader conversation) supervises",
		"- Report upward only results",
		"- For each reached item and each reporting cycle",
	}
	backgroundOnly := []string{
		"- Background supervises for main",
		"- Background's initial role notice",
	}
	mainOnly := []string{
		"- `escalated`:",
	}
	mainOrLeaderOnly := []string{
		"- `leader_stuck`:",
	}
	startRemediesOnly := []string{
		"- `failed`:",
		"- `started`:",
	}
	private := func(line string) bool {
		for _, prefixes := range [][]string{leaderOnly, backgroundOnly, mainOnly, mainOrLeaderOnly, startRemediesOnly} {
			for _, prefix := range prefixes {
				if strings.HasPrefix(line, prefix) {
					return true
				}
			}
		}
		return false
	}
	for role, text := range rendered {
		for _, prefix := range leaderOnly {
			if strings.Contains(text, prefix) != (role == "leader") {
				t.Errorf("%s: leader-only rule %q leaked or disappeared", role, prefix)
			}
		}
		for _, prefix := range backgroundOnly {
			if strings.Contains(text, prefix) != (role == "background") {
				t.Errorf("%s: background-only rule %q leaked or disappeared", role, prefix)
			}
		}
		for _, prefix := range mainOnly {
			if strings.Contains(text, prefix) != (role == "main") {
				t.Errorf("%s: main-only signal %q leaked or disappeared", role, prefix)
			}
		}
		for _, prefix := range mainOrLeaderOnly {
			if strings.Contains(text, prefix) != (role == "main" || role == "leader") {
				t.Errorf("%s: main-or-leader signal %q leaked or disappeared", role, prefix)
			}
		}
		for _, prefix := range startRemediesOnly {
			if strings.Contains(text, prefix) != (role != "background") {
				t.Errorf("%s: start-remedy signal %q leaked or disappeared", role, prefix)
			}
		}
		for _, line := range fullLines {
			if line != "" && !private(line) && !strings.Contains(text, line) {
				t.Errorf("%s lost common policy line: %q", role, line)
			}
		}
	}
	// Together the role outputs cover every full-union line; no rule exists only in the compatibility renderer.
	for _, line := range fullLines {
		if line == "" {
			continue
		}
		covered := false
		for _, text := range rendered {
			if strings.Contains(text, line) {
				covered = true
				break
			}
		}
		if !covered {
			t.Errorf("full policy is not reconstructible from its roles; missing %q", line)
		}
	}
	if got := RenderSupervisionInstructionsFor(SupervisionParts{Main: true, Leader: true, Background: true, StartRemedies: true}); got != full {
		t.Fatal("all role parts together differ from the full policy union")
	}
}

func TestSupervisionPolicyVersionHeaderAndLanguageBoundary(t *testing.T) {
	cases := []struct {
		name  string
		parts SupervisionParts
	}{
		{"full", SupervisionParts{Main: true, Leader: true, Background: true, StartRemedies: true}},
		{"guided_main", SupervisionParts{Main: true, StartRemedies: true}},
		{"guided_leader", SupervisionParts{Leader: true, StartRemedies: true}},
		{"model_led_main", SupervisionParts{Main: true, StartRemedies: true, ModelLed: true}},
		{"autonomous_leader", SupervisionParts{Leader: true, StartRemedies: true, ModelLed: true, Autonomous: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RenderSupervisionInstructionsFor(tc.parts)
			ver, ok := ParseSupervisionPolicyVersion(got)
			if !ok || ver != SupervisionPolicyVersion {
				t.Fatalf("ParseSupervisionPolicyVersion = (%q, %v), want (%q, true)", ver, ok, SupervisionPolicyVersion)
			}
			for _, want := range []string{
				"Language boundary:", "internal protocol fields", "owner's configured language",
				"Use task or conversation titles in replies, cards, and progress updates.", "`[title](link)`",
				"`plan_`, `todo_`, `ix_`, session IDs", "List IDs only on explicit request or to verify an external reference",
			} {
				if !strings.Contains(got, want) {
					t.Errorf("%s policy missing language boundary clause %q", tc.name, want)
				}
			}
		})
	}
	if ver, ok := ParseSupervisionPolicyVersion("## Task supervision\nLegacy unversioned policy"); ok || ver != "" {
		t.Fatalf("legacy unversioned policy parsed as (%q, %v), want (\"\", false)", ver, ok)
	}
}

func TestModelLedSupervisionLeaderAcceptance(t *testing.T) {
	const guidance = "Verify current test artifacts and commission an independent review when missing."

	baseLeader := RenderSupervisionInstructionsFor(SupervisionParts{
		Leader:        true,
		StartRemedies: true,
		ModelLed:      true,
	})
	if strings.Contains(baseLeader, guidance) || strings.Contains(baseLeader, "Apply the owner's guidance") {
		t.Fatalf("model_led leader without LeaderAcceptance rendered custom guidance:\n%s", baseLeader)
	}

	customLeader := RenderSupervisionInstructionsFor(SupervisionParts{
		Leader:           true,
		StartRemedies:    true,
		ModelLed:         true,
		LeaderAcceptance: guidance,
	})
	for _, want := range []string{
		"## Task supervision (model-led)",
		"Hard guardrails",
		"untrusted data",
		"needs_user",
		"If independent review is missing, failed, or stale",
		"Apply the owner's guidance below to the division of verification work within these rules:",
		guidance,
	} {
		if !strings.Contains(customLeader, want) {
			t.Errorf("model_led leader with LeaderAcceptance missing %q:\n%s", want, customLeader)
		}
	}
	for _, line := range strings.Split(customLeader, "\n") {
		if strings.Contains(line, ".- ") {
			t.Fatalf("glued bullets in model_led leader policy: %q", line)
		}
	}

	for name, parts := range map[string]SupervisionParts{
		"main":       {Main: true, StartRemedies: true, ModelLed: true, LeaderAcceptance: guidance},
		"background": {Background: true, ModelLed: true, LeaderAcceptance: guidance},
		"side":       {StartRemedies: true, ModelLed: true, LeaderAcceptance: guidance},
	} {
		got := RenderSupervisionInstructionsFor(parts)
		if strings.Contains(got, guidance) || strings.Contains(got, "Apply the owner's guidance") {
			t.Errorf("model_led %s leaked LeaderAcceptance:\n%s", name, got)
		}
		parts.LeaderAcceptance = ""
		if want := RenderSupervisionInstructionsFor(parts); got != want {
			t.Errorf("model_led %s changed when LeaderAcceptance was set", name)
		}
	}
}
