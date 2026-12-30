package curate

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestFastHotSurvivesPrimaryDrainForWorkflowAndJudgement(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	c := &Curator{St: st, Cfg: Defaults(), Loc: time.UTC, Now: func() time.Time { return now }, Live: &Live{}}
	const day = "2026-12-29"
	var events []store.LiveDeltaEvent
	ids := map[entry.Facet]string{}
	for _, facet := range []entry.Facet{entry.Workflow, entry.Judgement} {
		e := &entry.Entry{
			Facet: facet, Grain: entry.Action, Type: "procedure",
			Text: "Synthetic " + string(facet) + " requirement", Status: entry.Candidate, Origin: entry.Behavior,
			First: day, Last: day, Count: 1,
			Impact: entry.Impact{Moment: "task_start", Action: "check the source"},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/synthetic-" + string(facet), Day: day,
				Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
				Quote: "Check the source before starting",
			}},
		}
		e.ID = EntryID(e.Facet, e.Grain, e.Text, e.Person)
		ids[facet] = e.ID
		events = append(events, store.LiveDeltaEvent{
			Kind: store.LiveDeltaFastObserve, At: now.Format(time.RFC3339), Day: day,
			RunID: "fast-drain-test", Entry: e, FastHot: true,
		})
	}
	if _, _, err := st.LiveDelta().AppendBatch(events); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ReplayLiveDelta(context.Background()); err != nil {
		t.Fatalf("ReplayLiveDelta: %v", err)
	}
	st.Lock()
	defer st.Unlock()
	for _, facet := range []entry.Facet{entry.Workflow, entry.Judgement} {
		id := ids[facet]
		got := st.S.Entries[id]
		if got == nil {
			t.Fatalf("%s entry %s missing after drain", facet, id)
		}
		if hot := entry.FastHotDay(got); hot != day {
			t.Fatalf("%s entry %s fast_hot = %q, want %q (kind=%s)", facet, id, hot, day, entry.KindOf(got))
		}
	}
}
