package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/timezone"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// decisionsHub keeps the bodies of the decision pushes, by to-do, and the messages to the Agents and the supervisor, by session.
// policy is the supervision policy the supervisor was last sent. Lark: the bot is on; cards are the ones it posted, and
// while cardsDown it takes none.
type decisionsHub struct {
	*batchTestHub
	sentMu          sync.Mutex
	pushed, told    map[string][]string
	policy          string
	lark, cardsDown bool
	cards           []string
}

func (h *decisionsHub) AppCall(ctx context.Context, call assistant.AppCall) (json.RawMessage, error) {
	h.sentMu.Lock()
	defer h.sentMu.Unlock()
	if !h.lark || call.AppID != assistant.AppFeishu {
		return h.batchTestHub.AppCall(ctx, call)
	}
	switch call.Method {
	case assistant.FeishuStatusGet:
		return json.Marshal(assistant.FeishuStatus{Ready: true, Enabled: true, Owner: "ou_me", PublicURL: "https://hub.example.com",
			Features: assistant.FeishuFeatures{Main: true, Cards: true, Reports: true}})
	case assistant.FeishuPost:
		if h.cardsDown {
			return nil, errors.New("the bot cannot post")
		}
		var post struct {
			Card string `json:"card"`
		}
		if err := json.Unmarshal(call.Params, &post); err != nil {
			return nil, err
		}
		h.cards = append(h.cards, post.Card)
		return json.RawMessage(`{"message_id":"om_1"}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func (h *decisionsHub) NotifyRequest(_ context.Context, req assistant.NotifyRequest) (assistant.NotifyResult, error) {
	if n := req.Notification; n.Todo != nil {
		h.sentMu.Lock()
		h.pushed[n.Todo.ID] = append(h.pushed[n.Todo.ID], n.Body)
		h.sentMu.Unlock()
	}
	return assistant.NotifyResult{OK: true}, nil
}

func (h *decisionsHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistant.DeviceSessionSend || call.Method == assistant.DeviceAssistantSend {
		var in struct {
			SessionID string `json:"session_id"`
			Text      string `json:"text"`
			Policy    string `json:"supervision_instructions"`
		}
		if err := json.Unmarshal(call.Params, &in); err != nil {
			return nil, err
		}
		h.sentMu.Lock()
		if in.SessionID == "conv1" {
			h.policy = in.Policy
		}
		h.told[in.SessionID] = append(h.told[in.SessionID], in.Text)
		h.sentMu.Unlock()
		return json.RawMessage(`{"ok":true,"delivered":true}`), nil
	}
	return h.batchTestHub.DeviceCall(ctx, call)
}

func (h *decisionsHub) pushes(id string) []string {
	h.sentMu.Lock()
	defer h.sentMu.Unlock()
	return append([]string(nil), h.pushed[id]...)
}

// supervisorSees says whether a message to the supervisor carries a decision with this why_owner, and shows it as one that is
// never taken by default.
func supervisorSees(d *decisions, signal, why string) (seen, never bool) {
	d.hub.sentMu.Lock()
	defer d.hub.sentMu.Unlock()
	for _, text := range d.hub.told["conv1"] {
		if strings.Contains(text, "signal="+signal) && strings.Contains(text, "why_owner="+why) {
			return true, strings.Contains(text, "why_owner="+why+"，不会默认执行") // i18n-ignore: the supervisor's prompt
		}
	}
	return false, false
}

// decisionsStore can refuse to read the profile, as a database that is not back yet after a restart does.
type decisionsStore struct {
	*platformtest.MemStore
	profileDown atomic.Bool
}

func (s *decisionsStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == settings.ProfileKey && s.profileDown.Load() {
		return false, errors.New("the profile cannot be read")
	}
	return s.MemStore.Setting(ctx, key, out)
}

// AppendFeed takes what the hub sends an Agent, which has to be saved before it goes out.
func (*decisionsStore) AppendFeed(context.Context, db.FeedRow) error { return nil }

// decisions is a manager on the test's fake clock. Once it runs, its own minute sweep handles the deadlines; until then the
// time it does not run costs nothing.
type decisions struct {
	t     *testing.T
	svc   *assistant.Service
	hub   *decisionsHub
	store *decisionsStore

	raised int
	agents map[string]string // each task's Agent, by the task
}

func newDecisions(t *testing.T, wait *bool, unread ...bool) *decisions {
	t.Helper()
	store := &decisionsStore{MemStore: &platformtest.MemStore{}}
	if err := store.PutSetting(t.Context(), settings.ProfileKey, assistant.Settings{MachineID: "server", Main: "conv1", Zone: timezone.Named("UTC"), DirectionDecisionsWait: wait}); err != nil {
		t.Fatal(err)
	}
	store.profileDown.Store(len(unread) > 0 && unread[0])
	d := &decisions{t: t, store: store, agents: map[string]string{}, hub: &decisionsHub{pushed: map[string][]string{}, told: map[string][]string{},
		batchTestHub: newBatchTestHub("en", false, assistant.Device{ID: "server", Name: "Server", Home: "/home/me", Online: true, Reachable: true})}}
	d.hub.sessions["server"] = append(d.hub.sessions["server"], proto.Session{SessionID: "conv1", MachineID: "server", Agent: "claude", Launcher: "claude",
		Cwd: "/home/me", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now().UTC()})
	opts := assistant.Options{Hub: d.hub, Store: func() assistant.Store { return store }, Logf: safeBatchLogf(t)}
	opts.TaskTimings.DeployTick = 1000 * time.Hour // no pull request is looked up
	d.svc = assistant.New(opts)
	t.Cleanup(d.svc.Close)
	return d
}

func (d *decisions) run() {
	ctx, cancel := context.WithCancel(d.t.Context())
	done := make(chan struct{})
	go func() { defer close(done); d.svc.Run(ctx) }()
	d.t.Cleanup(func() { cancel(); <-done })
}

func (d *decisions) tool(name string, args map[string]any) string {
	d.t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		d.t.Fatal(err)
	}
	res := d.svc.Tool(d.t.Context(), assistant.ToolCall{Name: name, MachineID: "server", SessionID: "conv1", Arguments: raw})
	if res.IsError {
		d.t.Fatalf("%s: %s", name, toolText(res))
	}
	return toolText(res)
}

// raise puts a decision to the owner on a task of its own and returns the task and what the supervisor was told. CanWait:
// it can wait for the next briefing.
func (d *decisions) raise(why, deadline string, reversible *bool, canWait ...bool) (id, told string) {
	d.t.Helper()
	d.raised++
	title, session := fmt.Sprintf("Ship report %d", d.raised), fmt.Sprintf("worker%02d", d.raised)
	d.hub.mu.Lock()
	d.hub.sessions["server"] = append(d.hub.sessions["server"], proto.Session{SessionID: session, MachineID: "server", Agent: "claude", Launcher: "claude",
		Cwd: "/home/me/report", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now().UTC()})
	d.hub.mu.Unlock()
	sent := d.tool("agent_send", map[string]any{"machine": "server", "session_id": session, "text": title, "task": map[string]any{"title": title, "done_when": []string{"it is out"}}})
	if id = regexp.MustCompile(`todo_[0-9a-f]+`).FindString(sent); id == "" {
		d.t.Fatalf("agent_send names no task: %s", sent)
	}
	d.agents[id] = session
	args := map[string]any{"todo_id": id, "verdict": "needs_user", "why_owner": why, "prior_decision": "none", "new_context": "the draft is ready",
		"headline": "Which part ships first?", "recommend": "Charts", "cost_of_waiting": "The report is late",
		"options": []map[string]any{{"label": "Charts", "leads_to": "Charts ship first"}, {"label": "Tables", "leads_to": "Tables ship first"}}}
	if deadline != "" {
		args["deadline"] = deadline
	}
	if reversible != nil {
		args["reversible"] = *reversible
	}
	if len(canWait) > 0 {
		args["can_wait"] = canWait[0]
	}
	return id, d.tool("task_review", args)
}

type decisionTodo struct {
	Ask *struct {
		Default  string    `json:"default"`
		Deadline time.Time `json:"deadline"`
		Risk     string    `json:"risk"`
		Held     bool      `json:"for_briefing"`
		AskedAt  string    `json:"asked_at"`
	} `json:"ask"`
	Supervision struct {
		State   string `json:"state"`
		Reviews []struct {
			RecheckAt time.Time `json:"recheck_at"`
		} `json:"reviews"`
	} `json:"supervision"`
}

func (d *decisions) http(method, path, body string) []byte {
	d.t.Helper()
	rec := assistantHTTPRequest(d.t, d.svc, method, path, "assistant", "full", body)
	if rec.Code != http.StatusOK {
		d.t.Fatalf("%s %s %s: %d %s", method, path, body, rec.Code, rec.Body)
	}
	return rec.Body.Bytes()
}

func (d *decisions) todo(id string) decisionTodo {
	d.t.Helper()
	var got struct {
		Todo decisionTodo `json:"todo"`
	}
	if raw := d.http(http.MethodGet, "/api/v1/todos/"+id, ""); json.Unmarshal(raw, &got) != nil {
		d.t.Fatalf("todo %s: %s", id, raw)
	}
	return got.Todo
}

func (d *decisions) set(on bool) {
	d.t.Helper()
	raw, _ := json.Marshal(map[string]bool{"direction_decisions_wait": on})
	d.http(http.MethodPut, "/api/v1/assistant", string(raw))
}

// taken says the task's Agent was told to go on with the recommendation though the owner did not answer.
func (d *decisions) taken(id string) bool {
	d.hub.sentMu.Lock()
	defer d.hub.sentMu.Unlock()
	return slices.ContainsFunc(d.hub.told[d.agents[id]], func(text string) bool {
		return strings.Contains(text, "the hub took the recommended option by default")
	})
}

// after lets d pass on the fake clock.
func after(d time.Duration) {
	time.Sleep(d) // sleep-ok: advances only the synctest virtual clock
	synctest.Wait()
}

// offline keeps what the manager's loops read from the internet (reference prices) on this computer, where nothing answers.
func offline(t *testing.T) {
	t.Helper()
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
}

func (d *decisions) outside(method string, params any) assistantwire.OutsideDecision {
	d.t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		d.t.Fatal(err)
	}
	out, handled, err := d.svc.NodeAnswer(d.t.Context(), "server", method, raw)
	reply, ok := out.(assistantwire.OutsideDecisionReply)
	if err != nil || !handled || !ok || reply.Decision == nil {
		d.t.Fatalf("%s: %v %v %+v", method, handled, err, out)
	}
	return *reply.Decision
}

// raiseOutside puts a script's decision to the owner.
func (d *decisions) raiseOutside(why string) assistantwire.OutsideDecision {
	d.t.Helper()
	d.raised++
	undo := true
	return d.outside(assistantwire.DecisionRaiseMethod.Name, assistantwire.OutsideDecisionRaiseParams{Source: "nightly", Decision: assistantwire.OutsideDecisionRequest{
		Ref: fmt.Sprintf("nightly-%d", d.raised), Title: "Publish the nightly build?", Background: "Checks passed.", WhyOwner: why, Recommend: "Hold",
		CostOfWaiting: "The next nightly is late", Reversible: &undo,
		Options: []assistantwire.OutsideDecisionOption{{Label: "Hold", LeadsTo: "Nothing goes out"}, {Label: "Publish", LeadsTo: "It goes out"}}}})
}

func (d *decisions) readOutside(id assistantwire.OutsideDecisionID) assistantwire.OutsideDecision {
	d.t.Helper()
	return d.outside(assistantwire.DecisionGetMethod.Name, assistantwire.OutsideDecisionIDParams{ID: id})
}

func outsideTaken(o assistantwire.OutsideDecision) bool {
	return o.State == assistantwire.OutsideDecisionAnswered && o.Answer != nil && o.Answer.AnsweredBy == assistantwire.OutsideAnswerDefault
}

var endsAs = map[bool]string{true: "taken", false: "never"}

// Which decisions take their recommendation with nobody answering: while the setting is not set, every one that can be
// undone and that nobody else sees, at 24 hours or at its own deadline. On, one about priority or acceptance never does;
// its own deadline reminds once. What is listed, pushed and told says the same, and a script's decision follows.
func TestDirectionDecisionsWait(t *testing.T) {
	offline(t)
	yes, no := new(bool), new(bool)
	*yes = true
	type raised struct {
		why, deadline string
		reversible    *bool
		taken, kept   bool // with the setting on; kept: it alone keeps the decision
		id            string
	}
	for _, wait := range []*bool{nil, yes} {
		t.Run(fmt.Sprintf("on=%v", wait != nil), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				on, d := wait != nil, newDecisions(t, wait)
				list := []raised{
					{why: "priority", kept: true},
					{why: "priority", reversible: yes, kept: true},
					{why: "acceptance", kept: true},
					{why: "priority", deadline: "23h50m", reversible: yes, kept: true},
					{why: "acceptance", deadline: "23h50m", reversible: yes, kept: true},
					{why: "priority", deadline: "23h50m", reversible: no},
					{why: "only_owner_knows", taken: true},
					{why: "only_owner_knows", deadline: "23h50m", reversible: yes, taken: true},
					{why: "irreversible"},
					{why: "visible_to_others"},
				}
				for i := range list {
					c := &list[i]
					if c.kept && !on { // without the setting it is an ordinary reversible decision
						c.kept, c.taken = false, true
					}
					var told string
					c.id, told = d.raise(c.why, c.deadline, c.reversible)
					ask, pushes := d.todo(c.id).Ask, d.hub.pushes(c.id)
					if ask == nil || len(pushes) != 1 {
						t.Fatalf("%+v: ask %+v, pushes %q", *c, ask, pushes)
					}
					untimed := !c.taken && c.deadline == ""
					if ask.Default != endsAs[c.taken] || ask.Deadline.IsZero() != untimed {
						t.Errorf("%+v: listed as %q at %v", *c, ask.Default, ask.Deadline)
					}
					// The setting leaves the risk alone, and with it answering in place and several at once.
					if safe := ask.Risk == assistantwire.OwnerAskRiskSafe; safe != (c.taken || c.kept) {
						t.Errorf("%+v: risk %q", *c, ask.Risk)
					}
					for words, want := range map[string]bool{"the hub takes the recommendation by default": c.taken,
						"the user keeps priority and acceptance decisions waiting": c.kept} {
						if strings.Contains(told, words) != want {
							t.Errorf("%+v: the supervisor is told %q: want %v: %s", *c, words, want, told)
						}
					}
					for words, want := range map[string]bool{"takes the recommendation": c.taken, "Never taken by default": untimed,
						"you keep decisions like this waiting": c.kept && !untimed} {
						if strings.Contains(pushes[0], words) != want {
							t.Errorf("%+v: the push says %q: want %v: %s", *c, words, want, pushes[0])
						}
					}
				}
				scripts := map[string]assistantwire.OutsideDecision{}
				for why, taken := range map[string]bool{"priority": !on, "acceptance": !on, "only_owner_knows": true} {
					o := d.raiseOutside(why)
					if scripts[why] = o; o.Default != endsAs[taken] || o.Deadline.IsZero() == taken {
						t.Errorf("a script's %s: %q at %v", why, o.Default, o.Deadline)
					}
				}

				after(23*time.Hour + 47*time.Minute)
				d.run()
				after(2 * time.Minute)
				for _, c := range list {
					if d.taken(c.id) || len(d.hub.pushes(c.id)) != 1 {
						t.Errorf("%+v: something happened before the deadline", c)
					}
				}
				after(3 * time.Minute)
				for _, c := range list {
					if c.deadline == "" {
						if d.taken(c.id) {
							t.Errorf("%+v: taken before its 24 hours", c)
						}
						continue
					}
					pushes, reminders := d.hub.pushes(c.id), 1
					if c.taken {
						reminders = 0
					}
					if d.taken(c.id) != c.taken || len(pushes) != 1+reminders {
						t.Errorf("%+v: at the deadline: taken %v, pushes %q", c, d.taken(c.id), pushes)
					} else if reminders == 1 && strings.Contains(pushes[1], "you keep decisions like this waiting for you, so nothing was taken") != c.kept {
						t.Errorf("%+v: the reminder says %s", c, pushes[1])
					}
				}
				after(13 * time.Minute)
				for _, c := range list {
					if d.taken(c.id) != c.taken {
						t.Errorf("%+v: after 24 hours: taken %v", c, d.taken(c.id))
					}
				}
				for why, taken := range map[string]bool{"priority": !on, "acceptance": !on, "only_owner_knows": true} {
					// One kept waiting was raised without a deadline, so nothing reminds the owner of one they never saw.
					if n := len(d.hub.pushes(string(scripts[why].AskTodoID))); n != 1 {
						t.Errorf("a script's %s after 24 hours: %d pushes", why, n)
					}
					if o := d.readOutside(scripts[why].ID); outsideTaken(o) != taken || o.Default != endsAs[taken] || !taken && o.State != assistantwire.OutsideDecisionPending {
						t.Errorf("a script's %s after 24 hours: %+v", why, o)
					}
				}
			})
		})
	}
}

// What counts is the setting when the deadline comes, whatever it was when the decision was raised. On, one raised with its
// 24 hours while it was off takes nothing. Off, one whose own deadline is ahead takes its recommendation there, one raised
// without a deadline has none, and one already past its deadline stays the owner's: reminded there, or not when the owner had
// set it aside then (Don't handle), also if they take it up again.
func TestDirectionDecisionsWaitSwitchedWhileWaiting(t *testing.T) {
	offline(t)
	yes := new(bool)
	*yes = true
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprintf("ends on=%v", on), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := newDecisions(t, yes)
				ahead, _ := d.raise("acceptance", "23h56m", yes)
				none, _ := d.raise("priority", "", nil)
				reminded, _ := d.raise("priority", "23h50m", yes)
				aside, _ := d.raise("acceptance", "23h50m", yes)
				var hidden struct {
					ReviewAt string `json:"review_at"`
					ID       string `json:"dismissal_id"`
				}
				if raw := d.http(http.MethodPost, "/api/v1/todos/"+aside+"/decision-dismiss", `{"review_at":"`+d.todo(aside).Ask.AskedAt+`"}`); json.Unmarshal(raw, &hidden) != nil || hidden.ID == "" {
					t.Fatalf("set aside: %s", raw)
				}
				d.set(false)
				late, _ := d.raise("priority", "", nil)
				script := d.raiseOutside("acceptance")
				if a, l, n := d.todo(ahead).Ask, d.todo(late).Ask, d.todo(none).Ask; a == nil || l == nil || n == nil || a.Default != "taken" || l.Default != "taken" ||
					n.Default != "never" || script.Default != "taken" {
					t.Fatalf("switched off: %+v, %+v, %+v, a script's %+v", a, l, n, script)
				}
				d.set(true)
				if ask, o := d.todo(late).Ask, d.readOutside(script.ID); ask == nil || ask.Default != "never" || ask.Deadline.IsZero() || o.Default != "never" {
					t.Fatalf("switched on: %+v, a script's %+v", ask, o)
				}
				after(23*time.Hour + 47*time.Minute)
				d.run()
				after(5 * time.Minute)
				if n := len(d.hub.pushes(reminded)); n != 2 || d.taken(reminded) {
					t.Fatalf("at its deadline while on: %d pushes, taken %v, want the first and one reminder", n, d.taken(reminded))
				}
				if n := len(d.hub.pushes(aside)); n != 1 {
					t.Fatalf("set aside, at its deadline while on: %d pushes, want no reminder", n)
				}
				d.set(on)
				d.http(http.MethodPost, "/api/v1/todos/"+aside+"/decision-undo-dismiss", `{"review_at":"`+hidden.ReviewAt+`","dismissal_id":"`+hidden.ID+`"}`)
				after(13 * time.Minute)
				for what, c := range map[string]struct {
					id    string
					taken bool
				}{"its own deadline ahead": {ahead, !on}, "raised while off": {late, !on}, "raised without a deadline": {none, false},
					"reminded": {reminded, false}, "set aside": {aside, false}} {
					// Older than a day, one that is not taken goes back to its supervisor to confirm its facts, as any other does.
					r := d.todo(c.id).Supervision.Reviews
					if d.taken(c.id) != c.taken || len(r) != 1 || r[0].RecheckAt.IsZero() != c.taken {
						t.Errorf("%s: taken %v, want %v, reviews %+v", what, d.taken(c.id), c.taken, r)
					}
				}
				if seen, never := supervisorSees(d, "recheck", "priority"); !seen || never != on {
					t.Errorf("handed back to the supervisor %v, as never taken by default %v", seen, never)
				}
				d.hub.sentMu.Lock()
				policy := d.hub.policy
				d.hub.sentMu.Unlock()
				if policy == "" || strings.Contains(policy, "The owner keeps `priority`/`acceptance` decisions waiting") != on {
					t.Errorf("the supervisor's policy: %q", policy)
				}
				if o := d.readOutside(script.ID); outsideTaken(o) == on || o.Default != endsAs[!on] {
					t.Errorf("a script's: %+v", o)
				}
			})
		})
	}
}

// A manager that has not read its settings since it started does not know whether the owner keeps a decision waiting. One
// past its deadline stays with the owner as it is, however long that lasts: not taken, not reminded, and not handed back
// for its age, which would end its default. The first sweep that reads the settings does what they say. Everything but
// the settings can be read and written meanwhile, and a decision of another kind is taken as ever.
func TestDirectionDecisionsWaitUntilTheSettingIsRead(t *testing.T) {
	offline(t)
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprintf("on=%v", on), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := newDecisions(t, &on, true)
				priority, _ := d.raise("priority", "", nil)
				acceptance, _ := d.raise("acceptance", "23h58m", new(true))
				other, _ := d.raise("only_owner_knows", "", nil)
				script := d.raiseOutside("priority")
				after(23*time.Hour + 57*time.Minute)
				d.run()
				for _, wait := range []time.Duration{8 * time.Minute, 30 * time.Minute} {
					after(wait)
					for what, id := range map[string]string{"priority": priority, "acceptance": acceptance} {
						got := d.todo(id)
						if r := got.Supervision.Reviews; d.taken(id) || got.Ask == nil || len(r) != 1 || !r[0].RecheckAt.IsZero() || len(d.hub.pushes(id)) != 1 {
							t.Fatalf("%s, settings not read: taken %v, ask %+v, reviews %+v, pushes %q", what, d.taken(id), got.Ask, r, d.hub.pushes(id))
						}
					}
					if o := d.readOutside(script.ID); o.State != assistantwire.OutsideDecisionPending || !d.taken(other) {
						t.Fatalf("settings not read: a script's %+v, one of another kind taken %v", o, d.taken(other))
					}
				}
				d.store.profileDown.Store(false)
				after(3 * time.Minute)
				for what, id := range map[string]string{"priority": priority, "acceptance": acceptance} {
					// Kept waiting, it is a day old by now: its supervisor confirms its facts before the owner hears of it again.
					if r := d.todo(id).Supervision.Reviews; d.taken(id) == on || len(r) != 1 || r[0].RecheckAt.IsZero() == on {
						t.Errorf("%s, settings read: taken %v, reviews %+v", what, d.taken(id), r)
					}
				}
				if o := d.readOutside(script.ID); outsideTaken(o) == on {
					t.Errorf("settings read: a script's %+v", o)
				}
			})
		})
	}
}

// A decision marked can_wait is held for the briefing by the same rule with the setting on and off: one whose briefing
// leaves the owner less than 12 hours of the ordinary 24 is pushed at once, though it has no deadline with the setting on.
func TestDirectionDecisionsWaitKeepsTheBriefingHold(t *testing.T) {
	offline(t)
	for _, on := range []bool{false, true} {
		for briefing, held := range map[string]bool{"10:00": true, "14:00": false} {
			synctest.Test(t, func(t *testing.T) { // it starts at midnight
				d := newDecisions(t, &on)
				d.http(http.MethodPost, "/api/v1/assistant/tasks", `{"title":"Morning","prompt":"Brief me","repeat":"daily","time":"`+briefing+`","enabled":true,"facts":true}`)
				for _, why := range []string{"priority", "acceptance"} {
					id, told := d.raise(why, "", nil, true)
					pushes := 1
					if held {
						pushes = 0
					}
					if ask := d.todo(id).Ask; ask == nil || ask.Held != held || ask.Deadline.IsZero() != on || len(d.hub.pushes(id)) != pushes {
						t.Errorf("on %v, %s, a briefing at %s: %+v, pushes %q", on, why, briefing, ask, d.hub.pushes(id))
					}
					reason := "at least 12 hours before its deadline"
					if on {
						reason = "at least 12 hours before it goes back to you after a day"
					}
					if strings.Contains(told, reason) == held {
						t.Errorf("on %v, %s, a briefing at %s: the supervisor is told %s", on, why, briefing, told)
					}
				}
			})
		}
	}
}

// A card that could not be sent before the deadline goes out after the owner was reminded there. The setting is off by
// then, and still nothing is taken at that deadline: neither the card nor the list may promise it.
func TestDirectionDecisionsWaitCardAfterTheReminder(t *testing.T) {
	offline(t)
	for _, why := range []string{"priority", "acceptance"} {
		synctest.Test(t, func(t *testing.T) {
			d := newDecisions(t, new(true))
			d.hub.lark, d.hub.cardsDown = true, true
			id, _ := d.raise(why, "10m", new(true)) // its card is tried for 45 minutes
			after(7 * time.Minute)
			d.run()
			after(5 * time.Minute)
			if n := len(d.hub.pushes(id)); n != 2 || len(d.hub.cards) != 0 {
				t.Fatalf("%s: %d pushes, %d cards, want the first push, one reminder and no card", why, n, len(d.hub.cards))
			}
			d.set(false)
			d.hub.sentMu.Lock()
			d.hub.cardsDown = false
			d.hub.sentMu.Unlock()
			after(20 * time.Minute)
			d.hub.sentMu.Lock()
			cards := strings.Join(d.hub.cards, "\n")
			d.hub.sentMu.Unlock()
			if !strings.Contains(cards, "nothing was taken") || strings.Contains(cards, "No answer by") {
				t.Errorf("%s: the cards say %s", why, cards)
			}
			if ask := d.todo(id).Ask; ask == nil || ask.Default != "never" || d.taken(id) {
				t.Errorf("%s: listed as %+v, taken %v", why, ask, d.taken(id))
			}
		})
	}
}

// Whether the owner had set a decision aside (Don't handle) cannot be read when its deadline passes. They may have, so
// they are not reminded, by push or by card, and the deadline is over all the same: once it can be read again, switching
// the setting off takes nothing.
func TestDirectionDecisionsWaitWhenSetAsideCannotBeRead(t *testing.T) {
	offline(t)
	for _, down := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			d := newDecisions(t, new(true))
			d.hub.lark = true
			const key = "assistant.task_review_dismissals"
			if down {
				d.store.FailKey(key, errors.New("the dismissals cannot be read"))
			}
			ids := []string{}
			for _, why := range []string{"priority", "acceptance"} {
				id, _ := d.raise(why, "10m", new(true))
				ids = append(ids, id)
			}
			cards := func() int {
				d.hub.sentMu.Lock()
				defer d.hub.sentMu.Unlock()
				return len(d.hub.cards)
			}
			after(7 * time.Minute)
			d.run()
			after(2 * time.Minute)
			sent := cards()
			if sent == 0 {
				t.Fatalf("not read %v: no card before the deadline", down)
			}
			after(4 * time.Minute)
			reminders := len(ids)
			if down {
				reminders = 0
			}
			if n := cards() - sent; n != reminders {
				t.Errorf("not read %v: %d cards at the deadline, want %d", down, n, reminders)
			}
			d.store.FailKey(key, nil)
			d.set(false)
			after(5 * time.Minute)
			for _, id := range ids {
				if ask := d.todo(id).Ask; len(d.hub.pushes(id)) != 1+reminders/len(ids) || d.taken(id) || ask == nil || ask.Default != "never" {
					t.Errorf("not read %v: pushes %q, taken %v, listed as %+v", down, d.hub.pushes(id), d.taken(id), ask)
				}
			}
			if n := cards() - sent; n != reminders {
				t.Errorf("not read %v: %d more cards after switching off, want %d", down, n, reminders)
			}
		})
	}
}

// A deadline after the day at which a decision goes back to its supervisor reminds the owner only if the decision is with
// them then. One that waited for a briefing is with them until they had time to answer its push, so it is reminded; one
// pushed when it was raised went back, so it is not. Either way the deadline is over once it passed with the setting on:
// switching the setting off afterwards takes nothing.
func TestDirectionDecisionsWaitPastADay(t *testing.T) {
	offline(t)
	synctest.Test(t, func(t *testing.T) {
		d := newDecisions(t, new(true))
		d.http(http.MethodPatch, "/api/v1/assistant/tasks/morning", `{"enabled":false}`) // no daily briefing is on
		type raised struct {
			name, why, id   string
			atDay, atHour25 int  // its pushes a day after it was raised, and an hour later
			back            bool // with its supervisor by then
		}
		var list []raised
		for _, why := range []string{"priority", "acceptance"} {
			add := func(name, deadline string, canWait bool, atDay, atHour25 int, back bool) {
				var reversible *bool
				if deadline != "" {
					reversible = new(true)
				}
				id, told := d.raise(why, deadline, reversible, canWait)
				if conditional := strings.Contains(told, "reminded only if it is still waiting for them then"); conditional != (deadline != "") {
					t.Errorf("%s, %s: the supervisor is told %s", why, name, told)
				}
				if ask := d.todo(id).Ask; ask == nil || ask.Held != canWait {
					t.Fatalf("%s, %s: %+v, want held %v: %s", why, name, ask, canWait, told)
				}
				list = append(list, raised{name, why, id, atDay, atHour25, back})
			}
			add("held", "25h", true, 1, 2, false)
			add("pushed, back at its deadline", "24h", false, 1, 1, true)
			add("pushed, back before its deadline", "24h30m", false, 1, 1, true)
			add("pushed, back long before its deadline", "48h", false, 1, 1, true)
			d.set(false)
			id, _ := d.raise(why, "", nil, true) // its 24 hours come with its one push
			list = append(list, raised{"held, raised while off", why, id, 1, 1, false})
			d.set(true)
		}
		check := func(when string, pushes func(raised) int) {
			t.Helper()
			for _, c := range list {
				got, sent := d.todo(c.id), d.hub.pushes(c.id)
				if r := got.Supervision.Reviews; d.taken(c.id) || len(sent) != pushes(c) || len(r) != 1 || r[0].RecheckAt.IsZero() == c.back {
					t.Errorf("%s, %s, %s: taken %v, pushes %q, reviews %+v", when, c.why, c.name, d.taken(c.id), sent, r)
				}
				if !c.back && (got.Ask == nil || got.Ask.Default != "never") {
					t.Errorf("%s, %s, %s: listed as %+v", when, c.why, c.name, got.Ask)
				}
			}
		}
		after(23*time.Hour + 58*time.Minute)
		d.run()
		after(4 * time.Minute)
		check("after a day", func(c raised) int { return c.atDay })
		after(time.Hour)
		check("past the deadline", func(c raised) int { return c.atHour25 })
		for _, c := range list {
			if sent := strings.Join(d.hub.pushes(c.id), "\n---\n"); c.name == "held" && (!strings.Contains(sent, "if it is still waiting for you then, you are reminded") ||
				!strings.Contains(sent, "Past the deadline")) {
				t.Errorf("%s: the owner is told %q", c.why, sent)
			}
		}
		after(58 * time.Minute)
		d.set(false)
		after(10 * time.Minute)
		check("switched off an hour after the deadline", func(c raised) int { return c.atHour25 })
	})
}

// The fixed answer "You decide" still ends a direction decision with the setting on: it is not one that can never be
// taken for the owner (acceptance.NeverDefault), which stays theirs.
func TestDirectionDecisionsWaitKeepsTheFixedAnswers(t *testing.T) {
	offline(t)
	yes := new(bool)
	*yes = true
	for _, tc := range []struct {
		why    string
		stands bool
	}{{"priority", false}, {"acceptance", false}, {"irreversible", true}, {"visible_to_others", true}} {
		synctest.Test(t, func(t *testing.T) {
			d := newDecisions(t, yes)
			d.run()
			id, _ := d.raise(tc.why, "", nil)
			var row struct {
				Todo struct {
					Ask struct {
						AskedAt string `json:"asked_at"`
					} `json:"ask"`
				} `json:"todo"`
			}
			if err := json.Unmarshal(d.http(http.MethodGet, "/api/v1/todos/"+id, ""), &row); err != nil {
				t.Fatal(err)
			}
			d.http(http.MethodPost, "/api/v1/todos/"+id+"/accept", `{"asked_at":"`+row.Todo.Ask.AskedAt+`","response":"decide_yourself"}`)
			if got := d.todo(id).Supervision.State == "needs_user"; got != tc.stands {
				t.Fatalf("%s: still the owner's %v, want %v", tc.why, got, tc.stands)
			}
			after(time.Minute)
			if seen, never := supervisorSees(d, "owner_cannot_answer", tc.why); !seen || never != tc.stands {
				t.Fatalf("%s: the supervisor is told %v, that it may not decide %v, want %v", tc.why, seen, never, tc.stands)
			}
		})
	}
}

// The setting is off until the owner turns it on, survives other writes, and persona_settings offers it with the owner's
// confirmation, refusing anything that is not true or false.
func TestDirectionDecisionsWaitSetting(t *testing.T) {
	store := newDurableBatchMemStore()
	if err := store.PutSetting(t.Context(), settings.ProfileKey, assistant.Settings{MachineID: "server", Main: "conv1"}); err != nil {
		t.Fatal(err)
	}
	hub := newBatchTestHub("en", false, assistant.Device{ID: "server", Name: "Server", Home: "/home/me", Online: true})
	svc := newTwoTierService(t, hub, store)
	tool := func(args map[string]any) (string, bool) {
		res := callSettingsTool(t.Context(), svc, "conv1", args)
		return toolText(res), res.IsError
	}
	stored := func() any {
		t.Helper()
		raw, _ := store.Raw(settings.ProfileKey)
		return members(t, raw)["direction_decisions_wait"]
	}
	// The to-do list says what happens without an answer, so a change of the setting is a new revision of it.
	revision := func() string {
		t.Helper()
		tag := assistantHTTPRequest(t, svc, http.MethodGet, "/api/v1/todos/revision", "assistant", "full", "").Header().Get("ETag")
		if tag == "" {
			t.Fatal("the to-do list has no revision")
		}
		return tag
	}
	before := revision()
	if got, isErr := tool(map[string]any{"action": "get", "key": settings.DirectionDecisionsWaitKey}); isErr || got != "false" || stored() != nil {
		t.Fatalf("unset: %q, stored %v", got, stored())
	}
	if got, isErr := tool(map[string]any{"action": "list", "query": settings.DirectionDecisionsWaitKey}); isErr || !strings.Contains(got, settings.DirectionDecisionsWaitKey) ||
		!strings.Contains(got, i18n.T(i18n.Default, "assistant-settings_tool.title_direction_decisions_wait")) {
		t.Fatalf("list: %s", got)
	}
	for _, bad := range []json.RawMessage{json.RawMessage(`null`), json.RawMessage(`"yes"`), json.RawMessage(`1`)} {
		if got, isErr := tool(map[string]any{"action": "set", "key": settings.DirectionDecisionsWaitKey, "value": bad}); !isErr || !strings.Contains(got, "must be true or false") {
			t.Errorf("value %s: %s", bad, got)
		}
	}
	for _, allow := range []bool{false, true} {
		answered := make(chan error, 1)
		go func() {
			card := <-hub.cards
			answered <- tryAnswerCard(t.Context(), svc, card.ID, allow)
		}()
		got, _ := tool(map[string]any{"action": "set", "key": settings.DirectionDecisionsWaitKey, "value": true})
		if err := <-answered; err != nil {
			t.Fatal(err)
		}
		if on := stored() == true; on != allow {
			t.Fatalf("owner allowed %v: stored %v: %s", allow, stored(), got)
		}
	}
	if on := revision(); on == before {
		t.Error("switched on: the to-do list kept its revision")
	} else {
		before = on
	}
	for _, body := range []string{`{"next_suggestions":true}`, `{"direction_decisions_wait":null}`} {
		rec := assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full", body)
		if rec.Code != http.StatusOK || members(t, rec.Body.Bytes())["direction_decisions_wait"] != true || stored() != true {
			t.Fatalf("PUT %s: %d, stored %v", body, rec.Code, stored())
		}
	}
	if rec := assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full", `{"direction_decisions_wait":false}`); rec.Code != http.StatusOK ||
		members(t, rec.Body.Bytes())["direction_decisions_wait"] != false || stored() != false {
		t.Fatalf("PUT false: %d, stored %v", rec.Code, stored())
	}
	if revision() == before {
		t.Error("switched off: the to-do list kept its revision")
	}
}
