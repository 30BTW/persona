package modruntime

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

type briefingFeed struct {
	modapi.FeedPort
	bodies []modapi.BriefBody
}

func (f *briefingFeed) AppendOnce(_ context.Context, _, _, _, _ string, body any) error {
	f.bodies = append(f.bodies, body.(modapi.BriefBody))
	return nil
}

type briefingPrompts struct{ modapi.PromptPort }

func (briefingPrompts) StripContext(text string) string                  { return text }
func (briefingPrompts) Translate(_, key string, _ map[string]any) string { return key }

func TestHotBriefingFinishesAdmittedRunsAndKeepsItsRunner(t *testing.T) {
	const id, other = "briefing", "other-hot"
	mods := kernel.Builtin()
	i := slices.IndexFunc(mods, func(m modapi.Module) bool { return m.Info().ID == id })
	if i < 0 {
		t.Skip("briefing is outside this build")
	}
	var r Runtime
	pending := true
	r.Bind("POST /api/v1/later/{id}/handled", schedule.LaterHandledHandler(func(_ context.Context, id string, _ time.Time) (bool, error) {
		if id != "held-question" || !pending {
			return false, nil
		}
		pending = false
		return true, nil
	}), true)
	info := testInfo(other)
	info.HotReload = true
	feed := &briefingFeed{}
	r.Load([]modapi.Module{mods[i], testModule{info, func(modapi.Host) error { return nil }}}, nil,
		modapi.Ports{Feed: feed, Prompts: briefingPrompts{}}, nil, identity, t.Logf)
	set := func(off ...string) {
		t.Helper()
		if err := r.Publish(settings.ModuleSwitch{Disabled: off}, func(bool) {}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	runner := r.Current().RetainedScheduleFactsRunner()
	if runner == nil {
		t.Fatal("briefing runner was not loaded")
	}
	facts := &modapi.BriefSnapshot{At: now, Lang: "en", Loc: time.UTC, DoneTotal: 1}
	runner.SetTaskRun("morning", &modapi.BriefRun{Facts: facts, Label: "Morning brief"})
	set(other)
	if after := r.Current().RetainedScheduleFactsRunner(); after != runner {
		t.Fatal("unrelated switch replaced the briefing runner")
	}
	set(other, id)
	if _, admitted := r.Current().Kernel().ScheduleFacts(); admitted {
		t.Fatal("a new routine can still use the briefing while off")
	}
	retained := r.Current().RetainedScheduleFactsRunner()
	retained.Sent(modapi.BriefScheduleRun{RefID: "morning", SessionID: "morning-chat", Due: now})
	if len(feed.bodies) != 1 || feed.bodies[0].Title != "Morning brief" {
		t.Fatalf("admitted briefing did not reach the feed: %+v", feed.bodies)
	}
	if claim, _ := retained.Claim("morning-chat", "⏰ Morning brief", "turn", false); claim == nil || claim.Facts != facts {
		t.Fatal("the original briefing could not be claimed for delivery")
	}
	if text := retained.Push("morning-chat", "en", true); text == "" || retained.Push("morning-chat", "en", true) != "" {
		t.Fatalf("the retained briefing should push once, first push %q", text)
	}
	for _, test := range []struct {
		roles []string
		id    string
		code  int
	}{
		{[]string{"", "answer"}, "held-question", http.StatusForbidden},
		{[]string{"full", "answer"}, "held-question", http.StatusForbidden},
		{[]string{"full"}, "%20", http.StatusConflict},
		{[]string{"full"}, "held-question", http.StatusOK},
		{[]string{"full"}, "held-question", http.StatusConflict},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/later/"+test.id+"/handled", nil)
		for _, role := range test.roles {
			req.Header.Add(assistantwire.RoleHeader, role)
		}
		out := httptest.NewRecorder()
		r.ServeHTTP(out, req)
		if out.Code != test.code {
			t.Errorf("handle stored question as %v: %d %s, want %d", test.roles, out.Code, out.Body, test.code)
		}
	}
	set(other)
	if after := r.Current().RetainedScheduleFactsRunner(); after != runner || !after.HasSession("morning-chat") {
		t.Fatal("re-enabling replaced the briefing runner or lost its retained index")
	}
}
