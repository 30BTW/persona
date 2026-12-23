package views

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// rotationHost marks every third turn (u2, u5, …), each with a reason of its own, and keeps which turns the model was
// asked about and the events told.
type rotationHost struct {
	*timelineCacheHost
	most   int                                // the most turns one read reaches; 0: all it is asked for
	words  string                             // added to every reason: a model that words the same judgment anew
	asked  []proto.UserInputItemID            // a single judgment names no turn: ""
	prev   []string                           // the last single judgment's prev
	prevs  map[proto.UserInputItemID][]string // each batched turn's latest prev
	events chan struct{}
}

func (h *rotationHost) ConversationEvent(context.Context, string, any) { h.events <- struct{}{} }

func (h *rotationHost) ReadTimelineImportanceItems(ctx context.Context, machine, session, history string, turns int, live bool) (string, []proto.Item, bool) {
	if h.most > 0 {
		turns = min(turns, h.most)
	}
	return h.timelineCacheHost.ReadTimelineImportanceItems(ctx, machine, session, history, turns, live)
}

// say adds a turn n with its answer.
func (h *rotationHost) say(n int) {
	h.items = append(h.items, proto.Item{ID: fmt.Sprintf("u%d#0", n), Seq: 2*n + 1, Role: "user", Kind: proto.KindText, Text: fmt.Sprintf("question %d", n)},
		proto.Item{ID: fmt.Sprintf("a%d#0", n), Seq: 2*n + 2, Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("answer %d", n)})
}

func (h *rotationHost) TimelineImportancePurposeModel() *ai.Client {
	return ai.NewRun(ai.Config{}, func(_ context.Context, r ai.Request) (ai.Reply, error) {
		h.calls++
		var in struct {
			Turns []timelineBatchTurnInput
			Prev  []string
		}
		if err := json.Unmarshal([]byte(r.Messages[0].Content), &in); err != nil {
			return ai.Reply{}, err
		}
		if len(in.Turns) == 0 {
			h.asked, h.prev = append(h.asked, ""), in.Prev
			return ai.Reply{Text: `{"marks":[]}`}, nil
		}
		var out TimelineBatchOutput
		for _, v := range in.Turns {
			h.asked = append(h.asked, v.Turn)
			if h.prevs == nil {
				h.prevs = map[proto.UserInputItemID][]string{}
			}
			h.prevs[v.Turn] = v.Prev
			res := TimelineBatchItemOutput{Turn: v.Turn, Marks: []string{}}
			var n int
			if _, err := fmt.Sscanf(string(v.Turn), "u%d#0", &n); err != nil {
				return ai.Reply{}, err
			}
			if n%3 == 2 {
				res.Marks, res.Reason = []string{proto.MarkDecision}, fmt.Sprintf("chose %d%s", n, h.words)
			}
			out.Results = append(out.Results, res)
		}
		b, err := json.Marshal(out)
		return ai.Reply{Text: string(b)}, err
	})
}

// A conversation's history token changes with every wake notice its runtime sees and no turn changes: nothing is asked
// again and the marks stay. What does change a turn's input still asks again (#39845).
func TestTimelineHistoryRotationPG(t *testing.T) {
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx := t.Context()
	d, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	const turns = 12
	ids := func(from, to int) (out []proto.UserInputItemID) {
		for i := from; i < to; i++ {
			out = append(out, proto.UserInputItemID(fmt.Sprintf("u%d#0", i)))
		}
		return out
	}
	prefix := randomHex(8) + "-"
	start := func(t *testing.T) (*rotationHost, func(), func() map[proto.UserInputItemID]db.TimelineTurnJudgment, *timelineImportanceJob) {
		h := &rotationHost{timelineCacheHost: newTimelineCacheHost(turns), events: make(chan struct{}, 8)}
		h.Host = newComponent(t, newFakeHub().withMachine(), d).host
		h.history = "agy:branch:::wake:1"
		for i := range h.items { // every turn its own words, so a judgment can only be its own turn's
			h.items[i].Text = fmt.Sprintf("%s %d", h.items[i].Text, i/2)
		}
		job := &timelineImportanceJob{machine: "m", session: wireids.SessionID(prefix + t.Name()), backfill: true, first: "u0#0"}
		run := func() {
			h.asked, h.prev = nil, nil
			New(h).executeTimelineImportanceJob(ctx, *job)
		}
		stored := func() map[proto.UserInputItemID]db.TimelineTurnJudgment {
			rows, err := d.TimelineTurnJudgments(ctx, job.machine, job.session, h.history)
			if err != nil {
				t.Fatal(err)
			}
			return rows
		}
		run()
		if !slices.Equal(h.asked, ids(0, turns)) || len(stored()) != turns {
			t.Fatalf("cold backfill asked %v and stored %d", h.asked, len(stored()))
		}
		return h, run, stored, job
	}

	t.Run("only_the_token", func(t *testing.T) {
		h, run, stored, _ := start(t)
		first := stored()
		<-h.events
		for wake := 2; wake <= 4; wake++ {
			before := h.history
			h.history = fmt.Sprintf("agy:branch:::wake:%d", wake)
			run()
			if len(h.asked) != 0 {
				t.Errorf("wake %d asked the model about %v again", wake, h.asked)
			}
			now := stored()
			if len(now) != turns {
				t.Fatalf("wake %d: %d turns have a judgment, want %d", wake, len(now), turns)
			}
			for id, was := range first {
				if got := now[id]; !slices.Equal(got.Marks, was.Marks) || got.Reason != was.Reason || !got.JudgedAt.Equal(was.JudgedAt) || got.Seq != was.Seq {
					t.Errorf("wake %d: %s = %+v, want %+v", wake, id, got, was)
				}
			}
			left, err := d.TimelineTurnJudgments(ctx, "m", first["u0#0"].SessionID, before)
			if err != nil || len(left) != 0 {
				t.Errorf("wake %d left %d rows under the token before (err %v)", wake, len(left), err)
			}
			select { // the marks are back: whoever shows them reads again
			case <-h.events:
			case <-time.After(10 * time.Second):
				t.Fatalf("wake %d told nobody that the marks are there", wake)
			}
		}
	})
	t.Run("new_turn_after_it", func(t *testing.T) {
		h, run, stored, job := start(t)
		h.history = "agy:branch:::wake:2"
		h.say(turns)
		job.backfill = false
		run()
		if want := []string{"U: question 10 | A: answer 10", "U: question 11 | A: [decision] chose 11"}; len(h.asked) != 1 || !slices.Equal(h.prev, want) {
			t.Errorf("asked %d time(s) with prev %q, want once with %q", len(h.asked), h.prev, want)
		}
		job.backfill = true
		run()
		if len(h.asked) != 0 || len(stored()) != turns+1 {
			t.Errorf("the backfill after it asked %v and %d turns are judged", h.asked, len(stored()))
		}
	})
	t.Run("edited_turn", func(t *testing.T) {
		h, run, stored, _ := start(t)
		h.history = "agy:branch:::wake:2"
		h.items[2*5+1].Text = "another answer"
		run()
		if want := ids(5, turns); !slices.Equal(h.asked, want) { // the later ones read summaries that are written anew
			t.Errorf("asked %v, want %v", h.asked, want)
		}
		if got := slices.Sorted(maps.Keys(stored())); len(got) != turns {
			t.Errorf("judged turns %v", got)
		}
	})
	// A turn that settles first must not leave the turns around it looking judged: the backfill asks only for turns
	// without a judgment, as the reader does. It read the summaries of before, so it is asked again when they change.
	for _, words := range []string{"", ", in other words"} {
		t.Run("edited_turn_then_a_new_one"+words, func(t *testing.T) {
			h, run, stored, job := start(t)
			h.history = "agy:branch:::wake:2"
			h.items[2*8+1].Text = "another answer"
			h.say(turns)
			job.backfill = false
			run()
			if got := slices.Sorted(maps.Keys(stored())); len(h.asked) != 1 || !slices.Equal(got, []proto.UserInputItemID{"u12#0"}) {
				t.Fatalf("the settled turn asked %d time(s) and left judgments of %v", len(h.asked), got)
			}
			job.backfill, job.missingIDs, h.words = true, ids(0, turns), words
			run()
			want := ids(8, turns)
			if words != "" {
				want = ids(8, turns+1)
			}
			if !slices.Equal(h.asked, want) {
				t.Errorf("asked %v, want %v", h.asked, want)
			}
			job.missingIDs = nil
			run()
			if len(h.asked) != 0 || len(stored()) != turns+1 {
				t.Errorf("then asked %v with %d turns judged", h.asked, len(stored()))
			}
		})
	}
	// A read is bounded, so in a busy conversation it begins mid-way and moves on with every new turn.
	t.Run("a_window_that_moves", func(t *testing.T) {
		h := &rotationHost{timelineCacheHost: newTimelineCacheHost(0), events: make(chan struct{}, 8), most: 20}
		h.Host = newComponent(t, newFakeHub().withMachine(), d).host
		for n := range 30 {
			h.say(n)
		}
		job := timelineImportanceJob{machine: "m", session: wireids.SessionID(prefix + "moving"), first: "u0#0"}
		for wake := range 6 {
			h.history = fmt.Sprintf("agy:branch:::wake:%d", wake)
			last := 30 + wake
			if wake > 0 { // the wake's turn settles before anyone reads the marks
				h.say(last - 1)
				job.backfill, job.missingIDs, h.asked = false, nil, nil
				New(h).executeTimelineImportanceJob(ctx, job)
				if len(h.asked) != 1 {
					t.Errorf("wake %d: the new turn asked %d time(s)", wake, len(h.asked))
				}
			}
			rows, err := d.TimelineTurnJudgments(ctx, job.machine, job.session, h.history)
			if err != nil {
				t.Fatal(err)
			}
			job.backfill, job.missingIDs, h.asked = true, slices.DeleteFunc(ids(0, last), func(id proto.UserInputItemID) bool { _, ok := rows[id]; return ok }), nil
			New(h).executeTimelineImportanceJob(ctx, job)
			if want := ids(10, 30); wake == 0 && !slices.Equal(h.asked, want) || wake > 0 && len(h.asked) != 0 {
				t.Errorf("wake %d: the backfill asked %v", wake, h.asked)
			}
			if rows, err = d.TimelineTurnJudgments(ctx, job.machine, job.session, h.history); err != nil {
				t.Fatal(err)
			}
			for _, id := range ids(last-20, last) { // all the read reaches, its first two included
				if _, ok := rows[id]; !ok {
					t.Errorf("wake %d: %s has no judgment", wake, id)
				}
			}
		}
		// Words changed where the read begins: the turns there are judged again, not carried on.
		h.history, h.items[2*15+1].Text = "agy:branch:::wake:6", "another answer"
		job.backfill, job.missingIDs, h.asked = true, ids(0, 35), nil
		New(h).executeTimelineImportanceJob(ctx, job)
		if want := ids(15, 35); !slices.Equal(h.asked, want) {
			t.Errorf("after an edit where the read begins it asked %v, want %v", h.asked, want)
		}
	})
	// The turns a bounded read begins with lend no summary of words they no longer have, also when nothing but them
	// changed and the token is the same.
	t.Run("an_edit_where_the_read_begins", func(t *testing.T) {
		h := &rotationHost{timelineCacheHost: newTimelineCacheHost(0), events: make(chan struct{}, 8), most: 20}
		h.Host = newComponent(t, newFakeHub().withMachine(), d).host
		for n := range 30 {
			h.say(n)
		}
		h.history = "agy:branch:::wake:1"
		job := timelineImportanceJob{machine: "m", session: wireids.SessionID(prefix + "begins"), backfill: true, first: "u0#0"}
		New(h).executeTimelineImportanceJob(ctx, job)
		if want := []string{"U: question 10 | A: answer 10", "U: question 11 | A: answer 11"}; !slices.Equal(h.prevs["u12#0"], want) {
			t.Fatalf("the fixture judged u12 with prev %q, want %q", h.prevs["u12#0"], want)
		}
		for _, tc := range []struct{ answer, summary string }{{"answer 11", "[decision] chose 11"}, {"another answer", "another answer"}} {
			h.items[2*11+1].Text = tc.answer
			row := db.TimelineTurnJudgment{MachineID: "m", SessionID: job.session, History: h.history, ItemID: "u13#0", Seq: 27, ContentHash: "gone", PromptVersion: TimelineImportancePromptVer, ModelFP: h.fp}
			if err := d.UpsertTimelineTurnJudgments(ctx, []db.TimelineTurnJudgment{row}); err != nil {
				t.Fatal(err)
			}
			job.missingIDs, h.prevs = []proto.UserInputItemID{"u13#0"}, nil
			New(h).executeTimelineImportanceJob(ctx, job)
			if got := h.prevs["u13#0"]; len(got) != 2 || got[0] != "U: question 11 | A: "+tc.summary {
				t.Errorf("with %q, u13 was judged with prev %q, want the summary %q", tc.answer, got, tc.summary)
			}
		}
	})
	// A conversation whose first message has no words begins with it all the same: its first turn is judged like any.
	t.Run("a_first_message_without_words", func(t *testing.T) {
		h := &rotationHost{timelineCacheHost: newTimelineCacheHost(0), events: make(chan struct{}, 8)}
		h.Host = newComponent(t, newFakeHub().withMachine(), d).host
		h.items = []proto.Item{{ID: "u-1#0", Seq: -1, Role: "user", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png"}}, {ID: "a-1#0", Seq: 0, Role: "assistant", Kind: proto.KindThinking}}
		for n := range 4 {
			h.say(n)
		}
		job := timelineImportanceJob{machine: "m", session: wireids.SessionID(prefix + "image"), backfill: true, first: "u-1#0"}
		for wake, want := range [][]proto.UserInputItemID{ids(0, 4), nil, ids(0, 4)} {
			h.asked, h.history = nil, fmt.Sprintf("agy:branch:::wake:%d", wake)
			if wake == 2 {
				h.items[3].Text = "another answer"
			}
			New(h).executeTimelineImportanceJob(ctx, job)
			if !slices.Equal(h.asked, want) {
				t.Errorf("wake %d asked %v, want %v", wake, h.asked, want)
			}
		}
	})
	// Only the latest 40 turns are judged; the older ones the read brings along lend their summaries.
	t.Run("long_conversation", func(t *testing.T) {
		h := &rotationHost{timelineCacheHost: newTimelineCacheHost(60), events: make(chan struct{}, 8)}
		h.Host = newComponent(t, newFakeHub().withMachine(), d).host
		h.history = "agy:branch:::wake:1"
		for i := range h.items {
			h.items[i].Text = fmt.Sprintf("%s %d", h.items[i].Text, i/2)
		}
		job := timelineImportanceJob{machine: "m", session: wireids.SessionID(prefix + "long"), backfill: true, first: "u0#0"}
		for wake := 1; wake <= 3; wake++ {
			h.asked, h.history = nil, fmt.Sprintf("agy:branch:::wake:%d", wake)
			New(h).executeTimelineImportanceJob(ctx, job)
			if want := ids(20, 60); wake == 1 && !slices.Equal(h.asked, want) || wake > 1 && len(h.asked) != 0 {
				t.Errorf("wake %d asked %v", wake, h.asked)
			}
		}
	})
	t.Run("another_model", func(t *testing.T) {
		h, run, _, _ := start(t)
		h.history, h.fp = "agy:branch:::wake:2", "fp-2"
		run()
		if !slices.Equal(h.asked, ids(0, turns)) {
			t.Errorf("asked %v, want every turn", h.asked)
		}
	})
	t.Run("another_prompt", func(t *testing.T) {
		h, run, stored, _ := start(t)
		var rows []db.TimelineTurnJudgment
		for _, r := range stored() {
			r.PromptVersion--
			rows = append(rows, r)
		}
		if err := d.UpsertTimelineTurnJudgments(ctx, rows); err != nil {
			t.Fatal(err)
		}
		h.history = "agy:branch:::wake:2"
		run()
		if !slices.Equal(h.asked, ids(0, turns)) {
			t.Errorf("asked %v, want every turn", h.asked)
		}
	})
	t.Run("another_summary", func(t *testing.T) {
		h, run, stored, _ := start(t)
		r := stored()["u5#0"] // marked, so its reason is in the prev of the next two
		r.Reason = "another reason"
		if err := d.UpsertTimelineTurnJudgments(ctx, []db.TimelineTurnJudgment{r}); err != nil {
			t.Fatal(err)
		}
		h.history = "agy:branch:::wake:2"
		run()
		if want := ids(6, turns); !slices.Equal(h.asked, want) {
			t.Errorf("asked %v, want %v", h.asked, want)
		}
	})
}
