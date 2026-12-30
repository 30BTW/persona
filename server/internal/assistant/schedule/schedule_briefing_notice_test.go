package schedule

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// briefingOwnerHost answers OwnerFindingDropRequest by the owner's person header, the part of the root's
// ownerFindingDropRequest (todo_decisions.go) this test varies; the root also requires the full role and no extension.
type briefingOwnerHost struct{ *tagsTestHost }

func (h *briefingOwnerHost) OwnerFindingDropRequest(r *http.Request) bool {
	return r.Header.Get(assistantwire.PersonHeader) == "1"
}

func TestTaskBriefingNoticeRequiresOwnerConfiguration(t *testing.T) {
	c := newServiceOnL4(t, newFakeHubL4(), &platformtest.MemStore{})
	base := c.host.(*hostL4).FakeBase
	c.host.(*hostL4).models = models.New(&tagsModelHost{&modelsTestHost{base: base}})
	c.host = &briefingOwnerHost{&tagsTestHost{c.host.(*hostL4)}}
	c.ScheduleRoutes()
	save := func(method, path, body string, owner bool) Task {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if owner {
			r.Header.Set(assistantwire.PersonHeader, "1")
		}
		route := method + " /api/v1/assistant/tasks"
		if id, ok := strings.CutPrefix(path, "/api/v1/assistant/tasks/"); ok {
			r.SetPathValue("id", id)
			route += "/{id}"
		}
		rec := httptest.NewRecorder()
		base.Route(route)(rec, r)
		var out struct{ Task Task }
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		task, _ := taskByID(c, out.Task.ID)
		return task
	}
	body := `{"title":"Briefing","prompt":"Daily recap","repeat":"daily","time":"09:00","enabled":true`
	for _, config := range []string{`,"push":""`, `,"facts":true`} {
		if task := save("POST", "/api/v1/assistant/tasks", body+config+`}`, false); task.NoticeGrant != "" || task.ScheduledBriefingAllowed() {
			t.Fatalf("non-owner minted a notice grant: %+v", task)
		}
		if task := save("POST", "/api/v1/assistant/tasks", body+config+`}`, true); !task.ScheduledBriefingAllowed() {
			t.Fatalf("owner's notice grant is ineffective: %+v", task)
		}
	}
	task := save("POST", "/api/v1/assistant/tasks", body+`,"push":""}`, true)
	path := "/api/v1/assistant/tasks/" + task.ID
	if edited := save("PUT", path, strings.Replace(body, "Briefing", "Morning briefing", 1)+`}`, true); !edited.EveryRunNotice || !edited.ScheduledBriefingAllowed() {
		t.Fatalf("owner's edit lost explicit every or the grant: %+v", edited)
	}
	if edited := save("PUT", path, body+`}`, false); !edited.EveryRunNotice || edited.NoticeGrant != "" || edited.ScheduledBriefingAllowed() {
		t.Fatalf("non-owner edit retained the ability to bypass grading: %+v", edited)
	}
	if edited := save("PUT", path, strings.Replace(body, "Briefing", "Morning briefing", 1)+`}`, false); edited.ScheduledBriefingAllowed() {
		t.Fatalf("restoring previous settings revived a revoked grant: %+v", edited)
	}
}

// noticeTurnHost is schedule_routine's host for the low-distraction notice card: the latest turn as ownerTurnHost
// reads it (the owner's words, vouched by the hub only when sent names them), the notice card (Ask) answered at once
// with allow, and the consent card counted by tagsPauseHost.
type noticeTurnHost struct {
	*ownerTurnHost
	pause  *tagsPauseHost
	allow  bool
	notice []proto.Interaction
}

func (h *noticeTurnHost) Ask(_ context.Context, ix proto.Interaction) (proto.Resolution, error) {
	h.notice = append(h.notice, ix)
	return proto.Resolution{Allow: &h.allow}, nil
}

func (h *noticeTurnHost) IsInternalScheduleCaller(context.Context, string, string) bool { return false }

// newNoticeTurn is a schedule holding tasks, called from conversation "chat" whose latest turn is the owner's words;
// vouched says whether the hub vouches for them.
func newNoticeTurn(t *testing.T, words string, vouched bool, tasks ...Task) (*Component, *noticeTurnHost) {
	t.Helper()
	st := &platformtest.MemStore{}
	if err := st.PutSetting(t.Context(), TasksKey, append([]Task{}, tasks...)); err != nil { // none: no built-in routines
		t.Fatal(err)
	}
	c := newServiceOnL4(t, newFakeHubL4().withMachine(), st)
	c.host.(*hostL4).models = models.New(&tagsModelHost{&modelsTestHost{base: c.host.(*hostL4).FakeBase}})
	pause := &tagsPauseHost{tagsTestHost: &tagsTestHost{c.host.(*hostL4)}}
	turn := &ownerTurnHost{Host: pause, opened: true, sent: map[string]string{},
		items: []proto.Item{{ID: "u1", Role: "user", Kind: proto.KindText, ClientMsgID: "c-owner", Text: words}}}
	if vouched {
		turn.sent["c-owner"] = words
	}
	h := &noticeTurnHost{ownerTurnHost: turn, pause: pause}
	c.host = h
	return c, h
}

func scheduleRoutine(t *testing.T, c *Component, args map[string]any) (string, error) {
	t.Helper()
	raw, _ := json.Marshal(args)
	return c.ToolScheduleRoutine(t.Context(), "server", "chat", raw)
}

var morningBriefing = Task{ID: "rt_brief", Title: "Morning briefing", Prompt: "Summarize my day", Repeat: RepeatDaily,
	Time: "09:00", Enabled: true, Push: PushAsked}

// A routine the owner asked for in this turn, in words the hub vouches for (the check user_requested needs to skip
// the consent card), records its low-distraction notice grant for what is saved without asking on another card: a new
// routine, and an edit whose new prompt changes the basis the grant is given under.
func TestScheduleRoutineNoticeOwnerTurnGrantsWithoutCard(t *testing.T) {
	for _, tc := range []struct {
		name, words string
		args        map[string]any
		saved       []Task
		prompt      string
	}{
		{"create", "Every morning at 9 send me the briefing",
			map[string]any{"title": "Briefing", "prompt": "Summarize my day", "time": "09:00"}, nil, "Summarize my day"},
		{"edit with a new prompt", "Change the morning briefing so it covers the weather too",
			map[string]any{"id": morningBriefing.ID, "prompt": "Summarize my day and the weather"},
			[]Task{morningBriefing}, "Summarize my day and the weather"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, h := newNoticeTurn(t, tc.words, true, tc.saved...)
			tc.args["push"], tc.args["user_requested"] = "every", true
			out, err := scheduleRoutine(t, c, tc.args)
			if err != nil || !strings.Contains(out, "Saved ") || len(h.notice) != 0 {
				t.Fatalf("out=%q err=%v, %d notice cards", out, err, len(h.notice))
			}
			tasks, _ := scheduleState(c)
			if len(tasks) != 1 || tasks[0].Prompt != tc.prompt || !tasks[0].EveryRunNotice ||
				tasks[0].NoticeGrant != tasks[0].NoticeBasis() || !tasks[0].ScheduledBriefingAllowed() {
				t.Fatalf("saved %+v", tasks)
			}
			if tc.saved != nil && tasks[0].NoticeBasis() == tc.saved[0].NoticeBasis() {
				t.Fatal("the edit kept the old notice basis")
			}
		})
	}
}

// Without that check (words the hub does not vouch for, or user_requested left out: a model's own idea) the notice
// card is asked as before; a denial changes nothing, and an approval commits the routine directly.
func TestScheduleRoutineNoticeCardWithoutOwnerTurn(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		vouched, allow, unattended bool
		userRequested              bool
		saved                      []Task
		args                       map[string]any
		want                       string
	}{
		{"unvouched create denied", false, false, false, true, nil,
			map[string]any{"title": "Briefing", "prompt": "Summarize my day", "time": "09:00"}, "did not approve"},
		{"unvouched edit denied", false, false, false, true, []Task{morningBriefing},
			map[string]any{"id": morningBriefing.ID, "prompt": "Summarize my day and the weather"}, "did not approve"},
		{"model's own edit denied", true, false, false, false, []Task{morningBriefing},
			map[string]any{"id": morningBriefing.ID, "prompt": "Summarize my day and the weather"}, "did not approve"},
		{"edit in a scheduled round denied", true, false, true, true, []Task{morningBriefing},
			map[string]any{"id": morningBriefing.ID, "prompt": "Summarize my day and the weather"}, "did not approve"},
		{"unvouched create approved", false, true, false, true, nil,
			map[string]any{"title": "Briefing", "prompt": "Summarize my day", "time": "09:00"}, "Saved "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, h := newNoticeTurn(t, "Change the morning briefing: every morning at 9 send it", tc.vouched, tc.saved...)
			h.allow = tc.allow
			if tc.unattended {
				c.NoteRound("server", "chat", "patrol", "", time.Now())
			}
			tc.args["push"], tc.args["user_requested"] = "every", tc.userRequested
			out, err := scheduleRoutine(t, c, tc.args)
			if err != nil || !strings.Contains(out, tc.want) || len(h.notice) != 1 {
				t.Fatalf("out=%q err=%v, %d notice cards", out, err, len(h.notice))
			}
			if card := h.notice[0]; card.ToolName != "schedule_routine" || card.Kind != proto.IxPermission ||
				card.Summary != "Allow this routine to send its briefing even in low-distraction mode?" {
				t.Fatalf("notice card %+v", card)
			}
			if !tc.allow {
				if tasks, _ := scheduleState(c); len(tasks) != len(tc.saved) || len(tasks) == 1 && !reflect.DeepEqual(tasks[0], tc.saved[0]) {
					t.Fatalf("changed without the owner's approval: %+v", tasks)
				}
			} else if tasks, _ := scheduleState(c); len(tasks) != 1 || !tasks[0].ScheduledBriefingAllowed() {
				t.Fatalf("approved briefing notice did not persist grant: %+v", tasks)
			}
		})
	}
}

func TestScheduledBriefingAllowedExcludesNonOwnerTasks(t *testing.T) {
	owner := Task{
		ID: "rt_brief_owner", Title: "Morning briefing", Prompt: "Summarize my day", Repeat: RepeatDaily,
		Time: "09:00", Enabled: true, EveryRunNotice: true,
	}
	owner.NoticeGrant = owner.NoticeBasis()
	if !owner.ScheduledBriefingAllowed() {
		t.Fatalf("owner briefing with valid NoticeGrant was rejected: %+v", owner)
	}

	takenByNotOwner := owner
	takenByNotOwner.markNotOwner(requestrole.WithNotOwner(context.Background(), true))
	if takenByNotOwner.NoticeGrant != takenByNotOwner.NoticeBasis() {
		t.Fatalf("precondition failed: expected markNotOwner to preserve NoticeGrant match")
	}

	takenByDMVisitor := owner
	takenByDMVisitor.markNotOwner(requestrole.WithVisitor(requestrole.WithNotOwner(context.Background(), true), "visitor-session"))
	if takenByDMVisitor.NoticeGrant != takenByDMVisitor.NoticeBasis() {
		t.Fatalf("precondition failed: expected DM visitor markNotOwner to preserve NoticeGrant match")
	}

	builtIn := TasksFrom(DefaultRoutines(i18n.En), nil)[0]
	if !builtIn.ScheduledBriefingAllowed() {
		t.Fatalf("built-in owner morning routine was rejected: %+v", builtIn)
	}
	builtInVisitor := builtIn
	builtInVisitor.Visitor = true
	builtInDMVisitor := builtIn
	builtInDMVisitor.DMVisitor = "visitor-session"

	visitorWithGrant := owner
	visitorWithGrant.Visitor = true
	dmVisitorWithGrant := owner
	dmVisitorWithGrant.DMVisitor = "visitor-session"
	wsDMVisitorWithGrant := owner
	wsDMVisitorWithGrant.DMVisitor = "   "

	for _, tc := range []struct {
		name string
		task Task
	}{
		{"visitor bool with valid grant", visitorWithGrant},
		{"dm visitor without bool with valid grant", dmVisitorWithGrant},
		{"whitespace dm visitor without bool with valid grant", wsDMVisitorWithGrant},
		{"taken over by not-owner keeping matching grant", takenByNotOwner},
		{"taken over by dm visitor keeping matching grant", takenByDMVisitor},
		{"built-in morning routine marked visitor", builtInVisitor},
		{"built-in morning routine marked dm visitor", builtInDMVisitor},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.task.ScheduledBriefingAllowed() {
				t.Fatalf("ScheduledBriefingAllowed() = true for %s (%+v), want false", tc.name, tc.task)
			}
		})
	}
}
