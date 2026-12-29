package syncrun

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/internal/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncalgo"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"pgregory.net/rapid"
)

const (
	testSheetsRefusal  = "unreadable: list sheets (missing sheets:spreadsheet:read, code 99991679)"
	testBitableRefusal = "unreadable: list tables (missing base:table:read, code 99991679)"
)

func TestFinishModeIMPreservesAndMergesFullRunSkippedScopes(t *testing.T) {
	now := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	acct := Account{
		Key:  "primary~a1",
		Tier: wire.TierFull,
		Hour: 9,
	}
	var st State

	// Full run records a sheets scope gap while staying healthy.
	Finish(&st, acct, syncread.ModeFull, now, Outcome{
		Result: syncread.Result{
			Errors: []syncread.ResourceError{{
				Resource: syncread.ScopeGapResource + "sheet",
				Kind:     syncread.ErrKindScope,
				Detail:   testSheetsRefusal,
			}},
		},
	})
	if st.Health != wire.HealthOK {
		t.Fatalf("after full run health = %q, want %q", st.Health, wire.HealthOK)
	}
	if want := []string{"sheets:spreadsheet:read"}; !slices.Equal(st.SkippedScopes, want) {
		t.Fatalf("after full run SkippedScopes = %v, want %v", st.SkippedScopes, want)
	}

	// Subsequent 15-minute ModeIM run reads only chats (no Drive/Wiki walk, no scope gap):
	// it must preserve the full run's SkippedScopes instead of wiping them.
	Finish(&st, acct, syncread.ModeIM, now.Add(IMEvery), Outcome{
		Result: syncread.Result{
			Messages: []syncread.Message{{ID: "om_1"}},
		},
	})
	if want := []string{"sheets:spreadsheet:read"}; !slices.Equal(st.SkippedScopes, want) {
		t.Fatalf("after clean ModeIM run SkippedScopes = %v, want %v", st.SkippedScopes, want)
	}

	// A ModeIM run that encounters a linked bitable scope gap merges it in canonical tier order
	// without dropping the earlier sheets scope gap.
	Finish(&st, acct, syncread.ModeIM, now.Add(2*IMEvery), Outcome{
		Result: syncread.Result{
			Errors: []syncread.ResourceError{{
				Resource: syncread.ScopeGapResource + "bitable",
				Kind:     syncread.ErrKindScope,
				Detail:   testBitableRefusal,
			}},
		},
	})
	if want := []string{"sheets:spreadsheet:read", "base:table:read"}; !slices.Equal(st.SkippedScopes, want) {
		t.Fatalf("after ModeIM gap run SkippedScopes = %v, want %v", st.SkippedScopes, want)
	}

	// A subsequent clean full run clears SkippedScopes.
	Finish(&st, acct, syncread.ModeFull, now.Add(24*time.Hour), Outcome{
		Result: syncread.Result{},
	})
	if len(st.SkippedScopes) != 0 {
		t.Fatalf("after clean full run SkippedScopes = %v, want empty", st.SkippedScopes)
	}
}

func TestFinishSkippedScopesStateMachineRapid(t *testing.T) {
	scopePool := []struct {
		resource string
		scope    string
	}{
		{resource: syncread.ScopeGapResource + "sheet", scope: "sheets:spreadsheet:read"},
		{resource: syncread.ScopeGapResource + "bitable", scope: "base:table:read"},
		{resource: syncread.ScopeGapResource + "docx", scope: "docx:document:readonly"},
		{resource: syncread.ScopeGapResource + "minutes", scope: "minutes:minutes.basic:read"},
	}
	tierOrder := syncalgo.ScopesFor(wire.TierFull)
	orderIndex := map[string]int{}
	for i, sc := range tierOrder {
		orderIndex[sc] = i
	}

	rapid.Check(t, func(rt *rapid.T) {
		acct := Account{Key: "primary~rapid", Tier: wire.TierFull, Hour: 8}
		var st State
		now := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)

		// Reference model: set of skipped scopes that should be active.
		wantSet := map[string]bool{}

		steps := rapid.IntRange(1, 25).Draw(rt, "steps")
		for i := range steps {
			now = now.Add(IMEvery)
			action := rapid.IntRange(0, 3).Draw(rt, "action")
			switch action {
			case 0: // Reauthorized
				Reauthorized(&st, now)
				clear(wantSet)
			case 1: // Failed run (ModeFull or ModeIM)
				mode := syncread.ModeFull
				if rapid.Bool().Draw(rt, "failedIM") {
					mode = syncread.ModeIM
				}
				Finish(&st, acct, mode, now, Outcome{Err: errSyncTemp})
				// Failed runs never modify SkippedScopes.
			case 2, 3: // Succeeded run (2 = ModeFull, 3 = ModeIM)
				mode := syncread.ModeFull
				if action == 3 {
					mode = syncread.ModeIM
				}
				var resErrs []syncread.ResourceError
				runSet := map[string]bool{}
				for _, item := range scopePool {
					if rapid.Bool().Draw(rt, "gap_"+item.scope) {
						resErrs = append(resErrs, syncread.ResourceError{
							Resource: item.resource,
							Kind:     syncread.ErrKindScope,
							Detail:   "missing " + item.scope,
						})
						runSet[item.scope] = true
					}
				}
				Finish(&st, acct, mode, now, Outcome{Result: syncread.Result{Errors: resErrs}})
				if mode == syncread.ModeFull {
					wantSet = runSet
				} else {
					for sc := range runSet {
						wantSet[sc] = true
					}
				}
			}

			// Verify exact set equality, canonical tier ordering, and no duplicates.
			var want []string
			for _, sc := range tierOrder {
				if wantSet[sc] {
					want = append(want, sc)
				}
			}
			if !slices.Equal(st.SkippedScopes, want) {
				rt.Fatalf("step %d: SkippedScopes = %v, want %v", i, st.SkippedScopes, want)
			}
			for j := 1; j < len(st.SkippedScopes); j++ {
				if orderIndex[st.SkippedScopes[j-1]] >= orderIndex[st.SkippedScopes[j]] {
					rt.Fatalf("step %d: SkippedScopes not strictly in tier order: %v", i, st.SkippedScopes)
				}
			}
		}
	})
}

var errSyncTemp = tempErr("transient network error")

type tempErr string

func (e tempErr) Error() string { return string(e) }
