package codexhome

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/screen"
	"pgregory.net/rapid"
)

func TestRapidDecideGoalRecoveryInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		preEmpty := rapid.Bool().Draw(t, "preEmpty")
		allowTabToQueue := rapid.Bool().Draw(t, "allowTabToQueue")
		rolloutConfirmed := rapid.Bool().Draw(t, "rolloutConfirmed")
		alreadyQueued := rapid.Bool().Draw(t, "alreadyQueued")
		tabToQueue := rapid.Bool().Draw(t, "tabToQueue")
		submitRecovered := rapid.Bool().Draw(t, "submitRecovered")
		clearAttempted := rapid.Bool().Draw(t, "clearAttempted")

		typedText := rapid.SampledFrom([]string{
			"",
			"   ",
			testGoalShort,
			testGoalLong,
			"/goal " + testGoalShort,
			"/goal " + testGoalLong,
			rapid.StringMatching(`[a-zA-Z0-9\p{Han}]{1,40}`).Draw(t, "genGoal"),
		}).Draw(t, "typedText")

		view := rapid.SampledFrom([]string{
			screen.CodexComposer,
			screen.CodexApproval,
			screen.CodexQuestion,
			screen.CodexAsyncPane,
			screen.CodexTranscript,
			screen.CodexDialog,
			screen.CodexUnknown,
		}).Draw(t, "view")

		draftKind := rapid.IntRange(0, 5).Draw(t, "draftKind")
		var draft string
		switch draftKind {
		case 0:
			draft = ""
		case 1:
			draft = typedText
		case 2:
			if strings.TrimSpace(typedText) != "" {
				draft = fmt.Sprintf("[Pasted Content %d chars]", len([]rune(typedText)))
			}
		case 3:
			draft = typedText + " user appended text"
		case 4:
			draft = "user wrote: " + typedText
		case 5:
			draft = rapid.StringMatching(`[a-zA-Z0-9\p{Han} ]{1,30}`).Draw(t, "unrelatedDraft")
		}

		initialKey := rapid.SampledFrom([]string{"", GoalActionSubmitEnter, GoalActionSubmitTab}).Draw(t, "initialKey")
		s := screen.CodexScreen{
			View:       view,
			Draft:      draft,
			Working:    tabToQueue,
			TabToQueue: tabToQueue,
		}

		action := DecideGoalRecovery(NewGoalRecoveryInput(
			preEmpty, allowTabToQueue, rolloutConfirmed, alreadyQueued,
			typedText, s, initialKey, submitRecovered, clearAttempted,
		))

		// Invariant 1: rollout confirmation or screen queue proof always forbids any key press.
		if (rolloutConfirmed || alreadyQueued) && action != GoalActionNone {
			t.Fatalf("already-confirmed/queued state returned action %q", action)
		}

		// Invariant 2: unverified pre-empty, empty typedText, non-composer view, or empty box fails closed.
		if (!preEmpty || strings.TrimSpace(typedText) == "" || view != screen.CodexComposer || draft == "") && action != GoalActionNone {
			t.Fatalf("fail-closed precondition violated: action=%q preEmpty=%v view=%q draft=%q", action, preEmpty, view, draft)
		}

		// Invariant 3 (absolute red line): any draft that does not strictly match typedText is never touched.
		owned := strings.TrimSpace(typedText) != "" && draft != "" && codexstart.BoxShows(draft, typedText)
		if !owned && action != GoalActionNone {
			t.Fatalf("non-owned/user draft touched with action %q (draft=%q typed=%q)", action, draft, typedText)
		}

		// Invariant 4: slash commands or !allowTabToQueue never use Tab.
		if (!allowTabToQueue || !TextGoalAllowed(typedText)) && action == GoalActionSubmitTab {
			t.Fatalf("slash command or non-queueable text chose tab: typed=%q allowTab=%v", typedText, allowTabToQueue)
		}
		if (!allowTabToQueue || !TextGoalAllowed(typedText)) && StartGoalSubmitKey(allowTabToQueue, typedText, s) == GoalActionSubmitTab {
			t.Fatalf("StartGoalSubmitKey chose tab for slash command: typed=%q", typedText)
		}

		// Invariant 5: recovery submit never repeats after submitRecovered; clear never repeats after clearAttempted.
		if submitRecovered && (action == GoalActionSubmitEnter || action == GoalActionSubmitTab) {
			t.Fatalf("repeated submit recovery action %q after submitRecovered=true", action)
		}
		if !submitRecovered && action == GoalActionClearOwned {
			t.Fatalf("attempted clear before submit recovery")
		}
		if submitRecovered && clearAttempted && action != GoalActionNone {
			t.Fatalf("boundedness violated after both recovery and clear: action=%q", action)
		}

		// Invariant 6 (liveness): eligible plain-text goal under active tab-to-queue footer selects Tab when Enter failed.
		if preEmpty && !rolloutConfirmed && !alreadyQueued && allowTabToQueue && TextGoalAllowed(typedText) &&
			view == screen.CodexComposer && owned && tabToQueue && initialKey != GoalActionSubmitTab && !submitRecovered {
			if action != GoalActionSubmitTab {
				t.Fatalf("expected GoalActionSubmitTab for active tab-to-queue text goal, got %q", action)
			}
		}

		// Invariant 7: monotonic trace executes at most 1 submit and at most 1 clear.
		if preEmpty && !rolloutConfirmed && !alreadyQueued && view == screen.CodexComposer && owned {
			submits, clears := 0, 0
			subDone, clrDone := false, false
			for range 5 {
				a := DecideGoalRecovery(NewGoalRecoveryInput(
					preEmpty, allowTabToQueue, false, false,
					typedText, s, initialKey, subDone, clrDone,
				))
				switch a {
				case GoalActionSubmitEnter, GoalActionSubmitTab:
					submits++
					subDone = true
				case GoalActionClearOwned:
					clears++
					clrDone = true
				case GoalActionNone:
				default:
					t.Fatalf("unknown action %q", a)
				}
			}
			if submits != 1 || clears != 1 {
				t.Fatalf("bounded trace produced submits=%d clears=%d, want 1 and 1", submits, clears)
			}
		}
	})
}

func TestRapidGoalQueuedOnScreenInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		goal := rapid.StringMatching(`[a-zA-Z0-9\p{Han}]{14,60}`).Draw(t, "goal")
		preCount := rapid.IntRange(0, 3).Draw(t, "preCount")
		existing := make([]string, preCount)
		for i := range existing {
			existing[i] = goal // even an identical older queued item must not count
		}

		// Invariant 1: no new queued item beyond preCount never matches.
		if GoalQueuedOnScreen(existing, preCount, goal) {
			t.Fatalf("pre-existing queued items falsely matched: preCount=%d", preCount)
		}

		// Invariant 2: exact newly queued item always matches.
		withExact := append(append([]string(nil), existing...), goal)
		if !GoalQueuedOnScreen(withExact, preCount, goal) {
			t.Fatalf("exact newly queued goal did not match")
		}

		// Invariant 3: truncated preview of >= 12 runes + ellipsis always matches.
		runes := []rune(goal)
		cut := rapid.IntRange(12, len(runes)).Draw(t, "cut")
		suffix := rapid.SampledFrom([]string{"…", "..."}).Draw(t, "suffix")
		withTrunc := append(append([]string(nil), existing...), string(runes[:cut])+suffix)
		if !GoalQueuedOnScreen(withTrunc, preCount, goal) {
			t.Fatalf("truncated newly queued goal did not match: cut=%d", cut)
		}

		// Invariant 4: a mismatched newly queued item does not match.
		other := "!" + goal
		withOther := append(append([]string(nil), existing...), other)
		if GoalQueuedOnScreen(withOther, preCount, goal) {
			t.Fatalf("unrelated newly queued item %q falsely matched %q", other, goal)
		}
	})
}
