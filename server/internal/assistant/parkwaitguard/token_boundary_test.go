package parkwaitguard

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestExternalJobTextRespectsLatinTokenBoundaries(t *testing.T) {
	internalProse := []struct {
		name string
		text string
	}{
		{"archive contains hive", "Wait until Monday to archive old workspace notes"},
		{"archived contains hive", "We archived the old threads; resume tomorrow morning"},
		{"sparked contains spark", "Follow up on the discussion sparked during standup tomorrow"},
		{"prefecture contains prefect", "Check the prefecture holiday calendar next week"},
		{"depending contains pending", "Review the build plan depending on tomorrow morning"},
		{"spending contains pending", "Revisit deployment spending next week"},
		{"bypass contains pass", "We can bypass the deploy tomorrow morning and revisit later"},
		{"password contains pass", "Rotate the release password tomorrow morning"},
	}
	for _, tc := range internalProse {
		t.Run(tc.name, func(t *testing.T) {
			if ExternalJobText(tc.text) {
				t.Fatalf("ExternalJobText(%q) = true, want false", tc.text)
			}
			if got := MisrouteRefusal("date", "date", "internal", tc.text, "internal follow-up", "supervisor resumes", false); got != "" {
				t.Fatalf("MisrouteRefusal(%q) = %q, want empty for internal delay", tc.text, got)
			}
		})
	}

	// Genuine external system mentions—including adjacent CJK or hyphen/dot punctuation—still match.
	genuineExternal := []string{
		"等Hive任务跑完再继续",
		"Wait for JIRA-7 to close",
		"Waiting for hive-job-42 to finish",
		"Blocked on github actions",
	}
	for _, text := range genuineExternal {
		if !ExternalJobText(text) {
			t.Fatalf("ExternalJobText(%q) = false, want true", text)
		}
	}
}

func TestAgentSupervisorWaitRefusalDoesNotMatchExternalMarkerSubstrings(t *testing.T) {
	// "discard" contains "card", "inaccessible" contains "access", "tissue" contains "issue",
	// and "emerge" contains "merge"; none are external workflow bindings.
	cases := []string{
		"Waiting for approval to discard old drafts",
		"Waiting for decision on wildcard naming",
		"Waiting for approval because the room is inaccessible",
	}
	for _, reason := range cases {
		if got := AgentSupervisorWaitRefusal(reason, "", ""); got == "" {
			t.Fatalf("AgentSupervisorWaitRefusal(%q) = empty, want refusal", reason)
		}
	}

	// Genuine external markers with punctuation/domain separators still exempt external workflows.
	if got := AgentSupervisorWaitRefusal("Waiting for approval on the owner confirmation card", "", ""); got != "" {
		t.Fatalf("owner card approval unexpectedly refused: %q", got)
	}
	if got := AgentSupervisorWaitRefusal("Waiting for approval on github.com/acme/widgets/pull/9", "", ""); got != "" {
		t.Fatalf("github.com PR approval unexpectedly refused: %q", got)
	}
}

func TestInflectedMarkersAndHTTPSPreserved(t *testing.T) {
	// Inflected supervisor and bare decision markers must still be refused.
	refused := []struct {
		name   string
		reason string
		target string
		wake   string
	}{
		{"plural approvals", "Waiting for approvals before proceeding", "", ""},
		{"plural decisions", "Waiting for decisions on the next step", "", ""},
		{"plural rulings", "Blocked on rulings before editing", "", ""},
		{"plural signoffs", "Waiting for sign-offs before continuing", "", ""},
		{"plural supervisors merge", "Waiting for supervisors to merge the change", "https://example.invalid/pr/9", "merged"},
		{"supervisor approves", "Wait until the supervisor approves the rollout", "https://example.invalid/rollout/9", "approved"},
		{"supervisor decides", "Wait until the supervisor decides the path", "", "decided"},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			if got := AgentSupervisorWaitRefusal(tc.reason, tc.target, tc.wake); got == "" {
				t.Fatalf("AgentSupervisorWaitRefusal(%q, %q, %q) = empty, want refusal", tc.reason, tc.target, tc.wake)
			}
		})
	}

	// Plural external objects and HTTPS URLs must still exempt bare approvals/decisions.
	exempt := []struct {
		name   string
		reason string
		target string
		wake   string
	}{
		{"plural tickets", "Waiting for approval on the tickets", "", ""},
		{"plural issues", "Waiting for decisions on the open issues", "", ""},
		{"plural cards", "Waiting for approvals on the confirmation cards", "", ""},
		{"https url in reason", "Waiting for approval on https://approvals.example.invalid/req/42", "", ""},
		{"https url in target", "Waiting for approval before continuing", "https://approvals.example.invalid/req/42", "approved"},
		{"https word", "Waiting for approval on the HTTPS portal", "", ""},
		{"plural reviewers", "Waiting for approvals from reviewers", "", ""},
		{"plural permissions", "Waiting for approval on the requested permissions", "", ""},
		{"accessing database", "Waiting for approval for accessing the database", "", ""},
		{"accessed resource", "Waiting for approval before the secret is accessed", "", ""},
		{"ticketing system", "Waiting for approval in the ticketing queue", "", ""},
		{"externally managed", "Waiting for approval from an externally managed flow", "", ""},
		{"permissioning workflow", "Waiting for approval in the permissioning queue", "", ""},
	}
	for _, tc := range exempt {
		t.Run(tc.name, func(t *testing.T) {
			if got := AgentSupervisorWaitRefusal(tc.reason, tc.target, tc.wake); got != "" {
				t.Fatalf("AgentSupervisorWaitRefusal(%q, %q, %q) = %q, want empty", tc.reason, tc.target, tc.wake, got)
			}
		})
	}

	// Inflected terminal job markers alongside time markers must still classify as external job waits.
	externalJobs := []string{
		"Wait until tomorrow when the build finishes",
		"Wait until tomorrow for the CI results",
		"Waiting until tonight when the deploy completes",
		"Wait until next week when the release passes",
		"Wait until tomorrow when the pipeline succeeds",
		"Waiting for external jobs to finish",
		"Waiting for argo workflows to complete",
		"Waiting for cloud builds",
		"Waiting for cloud builds to finish",
		"Waiting for codebuilds to settle",
		"Waiting for codepipelines to settle",
	}
	for _, text := range externalJobs {
		if !ExternalJobText(text) {
			t.Fatalf("ExternalJobText(%q) = false, want true", text)
		}
	}
}

func TestLatinTokenBoundaryProperty(t *testing.T) {
	latinStrong := []string{"hive", "spark", "flink", "yarn", "prefect", "jira", "oozie", "cicd"}
	inflectedDecisions := []string{"approvals", "decisions", "rulings", "sign-offs", "signoffs"}
	pluralExternals := []string{
		"tickets", "issues", "cards", "https://approvals.example.invalid/1",
		"permissions", "reviewers", "accessing the database", "ticketing queue", "externally managed flow",
	}
	inflectedTerminals := []string{"finishes", "results", "completes", "passes", "succeeds"}
	rapid.Check(t, func(rt *rapid.T) {
		tok := rapid.SampledFrom(latinStrong).Draw(rt, "tok")
		prefix := rapid.StringMatching(`[a-z]{1,4}`).Draw(rt, "prefix")
		suffix := rapid.StringMatching(`[a-z]{0,4}`).Draw(rt, "suffix")
		embedded := prefix + tok + suffix
		// Avoid accidentally creating a multi-word strong system or job wait.
		sentence := "Revisit " + embedded + " tomorrow morning"
		if ExternalJobText(sentence) {
			rt.Fatalf("embedded Latin substring %q inside %q falsely matched ExternalJobText", tok, embedded)
		}
		standalone := "Check " + tok + "-123 tomorrow"
		if !ExternalJobText(standalone) {
			rt.Fatalf("standalone punctuated token %q inside %q failed to match ExternalJobText", tok, standalone)
		}

		// Inflected terminal markers keep time-anchored build waits classified as external.
		term := rapid.SampledFrom(inflectedTerminals).Draw(rt, "term")
		if !ExternalJobText("Wait until tomorrow when the build " + term) {
			rt.Fatalf("inflected terminal marker %q failed to classify time-anchored build wait as external", term)
		}

		// Bare inflected approval/decision with an embedded external marker substring must still be refused,
		// while an explicit plural external object or HTTPS URL must exempt it.
		dec := rapid.SampledFrom(inflectedDecisions).Draw(rt, "dec")
		marker := rapid.SampledFrom([]string{"card", "issue", "grant", "access", "build", "batch", "ticket", "http"}).Draw(rt, "marker")
		word := prefix + marker + suffix
		if strings.Contains(word, " ") {
			return
		}
		bare := "Waiting for " + dec + " about " + word
		if AgentSupervisorWaitRefusal(bare, "", "") == "" {
			rt.Fatalf("embedded external marker %q inside %q falsely suppressed bare-decision refusal for %q", marker, word, dec)
		}
		ext := rapid.SampledFrom(pluralExternals).Draw(rt, "ext")
		framed := "Waiting for " + dec + " on " + ext
		if got := AgentSupervisorWaitRefusal(framed, "", ""); got != "" {
			rt.Fatalf("plural/URL external marker %q failed to exempt %q: %q", ext, dec, got)
		}
	})
}
