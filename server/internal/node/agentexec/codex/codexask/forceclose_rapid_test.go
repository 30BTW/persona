package codexask

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"pgregory.net/rapid"
)

func TestForceCloseRestingCodexExamples(t *testing.T) {
	draftScreen := screen.CodexScreen{View: screen.CodexComposer, Draft: "half typed command"}
	emptyScreen := screen.CodexScreen{View: screen.CodexComposer, Draft: ""}

	if !ForceCloseRestingCodex(NewForceCloseCodexInput("codex", proto.StatusIdle, false, false, false, false, true, draftScreen, true)) {
		t.Fatal("resting codex with composer draft and cxq_ reference must allow force close")
	}
	if !ForceCloseRestingCodex(NewForceCloseCodexInput("codex", proto.StatusDone, false, false, false, false, true, draftScreen, true)) {
		t.Fatal("done codex with composer draft and cxq_ reference must allow force close")
	}
	if ForceCloseRestingCodex(NewForceCloseCodexInput("codex", proto.StatusIdle, false, false, false, false, true, emptyScreen, true)) {
		t.Fatal("unobstructed empty composer must refuse force close even with cxq_ reference")
	}
	if ForceCloseRestingCodex(NewForceCloseCodexInput("codex", proto.StatusIdle, false, false, false, false, true, draftScreen, false)) {
		t.Fatal("composer draft without cxq_ reference must refuse force close")
	}
	if ForceCloseRestingCodex(NewForceCloseCodexInput("codex", proto.StatusWorking, false, false, false, false, true, draftScreen, true)) {
		t.Fatal("working codex must refuse force close")
	}
	if ForceCloseRestingCodex(NewForceCloseCodexInput("claude", proto.StatusIdle, false, false, false, false, true, draftScreen, true)) {
		t.Fatal("non-codex agent must refuse force close")
	}
	if ForceCloseRestingCodex(ForceCloseCodexInput{}) {
		t.Fatal("zero ForceCloseCodexInput must fail closed")
	}
}

func TestHasCodexQuestionIDExamples(t *testing.T) {
	if !HasCodexQuestionID("cxq_abc", nil) {
		t.Fatal("single cxq_ ID not detected")
	}
	if !HasCodexQuestionID("", []string{"ix_perm", "cxq_def_m0123456789abcdef"}) {
		t.Fatal("cxq_ ID in slice not detected")
	}
	if HasCodexQuestionID("ix_perm", []string{"clq_1", "waiting-question"}) {
		t.Fatal("non-cxq IDs matched")
	}
	if HasCodexQuestionID("  ", []string{"", "  "}) {
		t.Fatal("blank IDs matched")
	}
}

func TestForceCloseRestingCodexRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		agent := rapid.SampledFrom([]string{"codex", "claude", "agy", ""}).Draw(rt, "agent")
		status := rapid.SampledFrom([]string{
			proto.StatusIdle, proto.StatusDone, proto.StatusWorking,
			proto.StatusBlocked, proto.StatusOffline, proto.StatusUnknown, proto.StatusInterrupted, "",
		}).Draw(rt, "status")
		onAgentsList := rapid.Bool().Draw(rt, "onAgentsList")
		driving := rapid.Bool().Draw(rt, "driving")
		rolloutWorking := rapid.Bool().Draw(rt, "rolloutWorking")
		appWorking := rapid.Bool().Draw(rt, "appWorking")
		readable := rapid.Bool().Draw(rt, "readable")
		view := rapid.SampledFrom([]string{
			screen.CodexComposer, screen.CodexApproval, screen.CodexQuestion,
			screen.CodexDialog, screen.CodexAsyncPane, screen.CodexTranscript, screen.CodexUnknown,
		}).Draw(rt, "view")
		draft := rapid.SampledFrom([]string{"", "   ", "\t\n", "fix tests", "/exit"}).Draw(rt, "draft")
		screenWorking := rapid.Bool().Draw(rt, "screenWorking")
		compacting := rapid.Bool().Draw(rt, "compacting")
		hasQueued := rapid.Bool().Draw(rt, "hasQueued")
		hasCodexQRef := rapid.Bool().Draw(rt, "hasCodexQRef")

		sc := screen.CodexScreen{
			View:       view,
			Draft:      draft,
			Working:    screenWorking,
			Compacting: compacting,
		}
		if hasQueued {
			sc.Queued = []string{"queued follow-up"}
		}

		in := NewForceCloseCodexInput(agent, status, onAgentsList, driving, rolloutWorking, appWorking, readable, sc, hasCodexQRef)
		got := ForceCloseRestingCodex(in)

		// Compute the exact fail-closed specification independently.
		resting := agent == "codex" &&
			(status == proto.StatusIdle || status == proto.StatusDone) &&
			!onAgentsList && !driving && !rolloutWorking && !appWorking &&
			readable && !screenWorking && !compacting && !hasQueued
		var stuckView bool
		switch view {
		case screen.CodexApproval, screen.CodexQuestion, screen.CodexDialog, screen.CodexAsyncPane:
			stuckView = true
		case screen.CodexComposer:
			stuckView = strings.TrimSpace(draft) != "" && hasCodexQRef
		}
		want := resting && stuckView
		if got != want {
			rt.Fatalf("ForceCloseRestingCodex(%+v) = %v, want %v", in, got, want)
		}
	})
}

func TestHasCodexQuestionIDRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		single := rapid.SampledFrom([]string{"", " ", "cxq_1", " cxq_2 ", "ix_1", "clq_1", "cxa_1"}).Draw(rt, "single")
		many := rapid.SliceOfN(rapid.SampledFrom([]string{"", " ", "cxq_a", "cxq_b_m1234", "ix_2", "waiting"}), 0, 5).Draw(rt, "many")

		got := HasCodexQuestionID(single, many)
		want := strings.HasPrefix(strings.TrimSpace(single), "cxq_")
		for _, id := range many {
			if strings.HasPrefix(strings.TrimSpace(id), "cxq_") {
				want = true
			}
		}
		if got != want {
			rt.Fatalf("HasCodexQuestionID(%q, %v) = %v, want %v", single, many, got, want)
		}
	})
}

func TestDeliveryWaitReasonRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		allowNative := rapid.Bool().Draw(rt, "allowNative")
		compacting := rapid.Bool().Draw(rt, "compacting")
		openCount := rapid.IntRange(0, 3).Draw(rt, "openCount")
		draft := rapid.SampledFrom([]string{"", "unsent"}).Draw(rt, "draft")

		got := DeliveryWaitReason(allowNative, compacting, openCount, draft)
		switch {
		case !allowNative:
			if got != "older_peer" {
				rt.Fatalf("got %q, want older_peer", got)
			}
		case compacting:
			if got != "compacting" {
				rt.Fatalf("got %q, want compacting", got)
			}
		case openCount != 1:
			if got != "multiple_questions" {
				rt.Fatalf("got %q, want multiple_questions", got)
			}
		case draft != "":
			if got != "draft" {
				rt.Fatalf("got %q, want draft", got)
			}
		default:
			if got != "native_unavailable" {
				rt.Fatalf("got %q, want native_unavailable", got)
			}
		}
	})
}
