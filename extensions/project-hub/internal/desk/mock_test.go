package desk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

// Outbound allowlist: any unlisted route (including outbound messages or hard deletes) immediately fails the test.
var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

type fixture struct {
	mu            sync.Mutex
	onList        func(context.Context)
	t             *testing.T
	now           time.Time
	list          []ext.Todo
	rawTodos      []json.RawMessage
	kb            map[string]wire.KBDetail
	entries       map[string][]wire.KBEntry
	updates       []wire.KBUpdateParams
	messages      []wire.KBDayMessage
	model         func(wire.ModelCompleteParams) string
	starts        []hub.Start
	sent          []map[string]string
	leaders       []ext.Leader
	leaderProg    []ext.DirectionProgressRequest
	assistantConv []hub.StartConversation
	pinnedConvs   []string
	transcripts   map[string][]hub.TranscriptItem
	machines      []hub.Machine
	launchers     []hub.Launcher
	machineLaunch map[string][]hub.Launcher
	trackLaunched bool
	sessions      []hub.Session
	interactions  []hub.Interaction
	replies       map[string]string
	resolved      []map[string]any
	interrupted   []string
	calls         []string
	deny          string
	partial       bool
	closedLimited bool
	history       map[string]ext.Todo
	// legacy emulates an old hub: /tasks is absent and the /todos ledger is served.
	legacy bool
	// depsIncomplete marks rows whose planning.dependencies_complete is false.
	depsIncomplete map[string]bool
	patchBodies    [][]byte
	postBodies     [][]byte
	// revisions models server state_revision; writes validate expected_version and increment.
	revisions map[string]int64
	// conflictOnce makes the next PATCH for the id fail version_conflict without mutating.
	conflictOnce map[string]bool
}

func (f *fixture) revisionOf(id string) int64 {
	if f.revisions == nil {
		return 1
	}
	if v, ok := f.revisions[id]; ok {
		return v
	}
	return 1
}

func (f *fixture) bumpRevision(id string) int64 {
	if f.revisions == nil {
		f.revisions = map[string]int64{}
	}
	v := f.revisionOf(id) + 1
	f.revisions[id] = v
	return v
}

func (f *fixture) setRevision(id string, v int64) {
	if f.revisions == nil {
		f.revisions = map[string]int64{}
	}
	f.revisions[id] = v
}

func (f *fixture) KBList(_ context.Context, p wire.KBListParams) (wire.KBListResult, error) {
	return wire.KBListResult{Items: f.entries[p.Kind]}, nil
}

func (f *fixture) KBGet(_ context.Context, p wire.KBGetParams) (wire.KBGetResult, error) {
	x, ok := f.kb[p.Kind+"/"+p.ID]
	if !ok {
		return wire.KBGetResult{}, errors.New("未找到")
	}
	return wire.KBGetResult{Detail: x}, nil
}

func (f *fixture) KBDay(_ context.Context, p wire.KBDayParams) (wire.KBDayResult, error) {
	if p.ID != "room" {
		return wire.KBDayResult{}, errors.New("未知群")
	}
	return wire.KBDayResult{Day: p.Day, Messages: f.messages}, nil
}

func (f *fixture) KBOwner(context.Context) (wire.KBOwner, error) {
	return wire.KBOwner{Name: "测试本人"}, nil
}

func (f *fixture) KBPutDoc(context.Context, wire.KBPutDocParams) (wire.KBPutDocResult, error) {
	return wire.KBPutDocResult{}, errors.New("未预期的文档发布")
}

func (f *fixture) KBUpdate(_ context.Context, p wire.KBUpdateParams) (wire.KBUpdateResult, error) {
	if _, ok := f.kb[p.Kind+"/"+p.ID]; !ok {
		f.t.Fatal("禁止新建项目")
	}
	f.updates = append(f.updates, p)
	return wire.KBUpdateResult{ID: p.ID}, nil
}

func (f *fixture) ModelComplete(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
	if err := wire.Validate("ModelCompleteParams", p); err != nil {
		f.t.Error(err)
	}
	if f.model == nil {
		return wire.ModelCompleteResult{}, errors.New("无模型")
	}
	return wire.ModelCompleteResult{Text: f.model(p), StopReason: "end_turn"}, nil
}

func (f *fixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" && r.URL.Path == "/" && r.Header.Get("Authorization") == "" {
		// The environment may probe ephemeral listening ports; never return test data to anonymous root requests.
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("Authorization") == "" {
		f.t.Error("缺少授权头")
		w.WriteHeader(401)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	reply := func(v any) {
		if e := json.NewEncoder(w).Encode(v); e != nil {
			f.t.Error(e)
		}
	}
	// The real hub validates X-Persona-Op-Id as a UUID on writes.
	if r.Method != http.MethodGet && r.Header.Get("X-Persona-Op-Id") != "" {
		if !uuidRE.MatchString(r.Header.Get("X-Persona-Op-Id")) {
			w.WriteHeader(http.StatusBadRequest)
			reply(map[string]any{"code": "bad_request", "error": "operation id must be a UUID"})
			return
		}
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/")
	key := r.Method + " " + path
	f.mu.Lock()
	f.calls = append(f.calls, key)
	f.mu.Unlock()
	if key == f.deny {
		http.Error(w, "denied", 403)
		return
	}
	parts := strings.Split(path, "/")
	realPrefix := ""
	if len(parts) > 0 {
		realPrefix = parts[0]
	}
	switch {
	case f.legacy && realPrefix == "tasks":
		http.NotFound(w, r)
		return
	case !f.legacy && realPrefix == "todos":
		f.t.Errorf("capable hub must not call the legacy ledger: %s", key)
		http.NotFound(w, r)
		return
	}
	// Route the shared cases on the canonical task segment; the reply envelope follows the real prefix.
	if realPrefix == "todos" {
		parts[0] = "tasks"
	}
	taskEnvelope := realPrefix != "todos"
	envelope := func(t ext.Todo) map[string]any {
		if taskEnvelope {
			return map[string]any{"task": t}
		}
		return map[string]any{"todo": t}
	}
	switch {
	case r.Method == "GET" && path == "modules/personal-todos/items":
		reply(map[string]any{"items": []any{}})
	case len(parts) == 3 && parts[0] == "tasks" && parts[2] == "decisions" && r.Method == "GET":
		reply(map[string]any{"decisions": []ext.TodoDecision{{ID: "d1", Choice: "按天汇总"}, {ID: "d0", Choice: "过期口径", SupersededBy: "d1"}}})
	case key == "GET tasks" || key == "GET todos":
		if taskEnvelope {
			w.Header().Set(ext.TaskOwnerRowsHeader, "1")
		}
		if f.onList != nil {
			f.onList(r.Context())
		}
		if !taskEnvelope {
			rows := any(f.list)
			if len(f.rawTodos) > 0 {
				rows = f.rawTodos
			}
			reply(map[string]any{"todos": rows, "partial": f.partial || f.closedLimited, "closed_has_more": f.closedLimited})
			return
		}
		if f.partial {
			// An incomplete new-domain page fails closed as an invalid row rather than pretending
			// the legacy partial flag exists on the keyset route.
			reply(map[string]any{"tasks": []map[string]any{{"id": ""}}, "counts": map[string]int{"open": 1}})
			return
		}
		rows := make([]map[string]any, 0, len(f.list))
		for _, todo := range f.list {
			rows = append(rows, planningTaskJSON(todo, !f.depsIncomplete[todo.ID], f.revisionOf(todo.ID)))
		}
		reply(map[string]any{"tasks": rows, "counts": map[string]int{"open": len(rows)}})
	case len(parts) == 2 && parts[0] == "tasks" && r.Method == "GET":
		t, ok := f.history[parts[1]]
		if !ok {
			if found := graph.Find(f.list, parts[1]); found != nil {
				t = *found
				ok = true
			}
		}
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if taskEnvelope {
			reply(map[string]any{"task": map[string]any{
				"id": t.ID, "notes": t.Notes, "agents": t.Agents, "state_revision": f.revisionOf(parts[1]),
			}})
		} else {
			reply(map[string]any{"todo": t})
		}
	case key == "POST tasks" || key == "POST todos":
		rawPost, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.postBodies = append(f.postBodies, rawPost)
		f.mu.Unlock()
		var x ext.CreateTodoRequest
		_ = json.Unmarshal(rawPost, &x)
		if x.Project != nil {
			f.t.Error("新建不应写原生项目")
		}
		t := ext.Todo{ID: fmt.Sprintf("node%d", len(f.list)+1), Title: x.Title, Notes: x.Notes, DirectionID: x.DirectionID, DueAt: x.DueAt, DueDate: x.DueDate}
		f.list = append(f.list, t)
		f.setRevision(t.ID, 1)
		if taskEnvelope {
			reply(map[string]any{"task": map[string]any{
				"id": t.ID, "title": t.Title, "state_revision": 1,
			}})
		} else {
			reply(envelope(t))
		}
	case len(parts) == 2 && parts[0] == "tasks" && r.Method == "PATCH":
		t := graph.Find(f.list, parts[1])
		if t == nil {
			w.WriteHeader(404)
			return
		}
		rawBody, _ := io.ReadAll(r.Body)
		var x struct {
			ext.UpdateTodoRequest
			ExpectedVersion *int64 `json:"expected_version"`
		}
		if e := json.Unmarshal(rawBody, &x); e != nil {
			f.t.Error(e)
		}
		id := parts[1]
		if taskEnvelope {
			if f.conflictOnce[id] {
				delete(f.conflictOnce, id)
				f.bumpRevision(id)
				w.WriteHeader(http.StatusConflict)
				reply(map[string]any{"code": "version_conflict", "current_version": f.revisionOf(id)})
				return
			}
			if x.ExpectedVersion != nil && *x.ExpectedVersion != f.revisionOf(id) {
				w.WriteHeader(http.StatusConflict)
				reply(map[string]any{"code": "version_conflict", "current_version": f.revisionOf(id)})
				return
			}
		}
		u := x.UpdateTodoRequest
		f.mu.Lock()
		f.patchBodies = append(f.patchBodies, rawBody)
		f.mu.Unlock()
		if u.After != nil {
			t.After = *u.After
		}
		if u.Project != nil {
			f.t.Error("禁止改写原生项目")
		}
		for dest, src := range map[*string]*string{&t.Project: u.Project, &t.Title: u.Title, &t.PartOf: u.PartOf, &t.Notes: u.Notes, &t.DueDate: u.DueDate, &t.DirectionID: u.DirectionID} {
			if src != nil {
				*dest = *src
			}
		}
		if u.DueAt != nil {
			if *u.DueAt == "" {
				t.DueAt = nil
			} else if when, err := time.Parse(time.RFC3339, *u.DueAt); err == nil {
				t.DueAt = &when
				t.DueDate = ""
			}
		}
		if u.Done != nil {
			t.DoneAt = nil
			t.DoneBy = ""
			t.DoneReason = ""
			if *u.Done {
				v := f.now
				t.DoneAt = &v
				t.DoneBy = "review"
				t.DoneReason = "测试完成"
			}
		}
		newRevision := f.bumpRevision(id)
		if taskEnvelope {
			// Narrow TaskWritten receipt: lifecycle scalars only, no planning projection.
			written := map[string]any{
				"id": t.ID, "title": t.Title, "notes": t.Notes,
				"updated_at": f.now.Format(time.RFC3339), "state_revision": newRevision,
			}
			if t.DoneAt != nil {
				written["done_at"] = t.DoneAt.Format(time.RFC3339)
				written["done_by"] = t.DoneBy
				written["done_reason"] = t.DoneReason
			}
			reply(map[string]any{"task": written})
		} else {
			reply(envelope(*t))
		}
	case key == "POST sessions":
		var start hub.Start
		_ = json.NewDecoder(r.Body).Decode(&start)
		f.mu.Lock()
		f.starts = append(f.starts, start)
		sid := fmt.Sprintf("session%d", len(f.starts))
		if f.trackLaunched {
			f.sessions = append(f.sessions, hub.Session{
				ID: sid, Machine: start.Machine, Title: clip(start.Prompt, 40), State: "working",
				Launcher: start.Launcher, Cwd: start.Cwd, Updated: f.now.Format(time.RFC3339),
			})
		}
		f.mu.Unlock()
		reply(map[string]any{"session": hub.Session{ID: sid}})
	case key == "GET sessions":
		f.mu.Lock()
		list := slices.Clone(f.sessions)
		f.mu.Unlock()
		if len(list) == 0 {
			list = []hub.Session{{ID: "session1", Machine: "lab", Title: "已有会话", State: "idle", Launcher: "claude-main", Model: "claude-opus-5-5"}}
		}
		reply(map[string]any{"sessions": list})
	case key == "GET interactions":
		f.mu.Lock()
		list := slices.Clone(f.interactions)
		f.mu.Unlock()
		reply(map[string]any{"interactions": list})
	case len(parts) == 3 && parts[0] == "interactions" && parts[2] == "resolve" && r.Method == "POST":
		var body hub.InteractionResolution
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.resolved = append(f.resolved, map[string]any{"id": parts[1], "approve": body.Approve, "feedback": body.Feedback})
		f.mu.Unlock()
		reply(struct{}{})
	case key == "GET machines":
		ms := f.machines
		if ms == nil {
			ms = []hub.Machine{{ID: "lab", Name: "Lab GPU", Online: true, OS: "linux", Kind: "ssh"}}
		}
		reply(map[string]any{"machines": ms})
	case key == "GET launchers":
		ls := f.launchers
		if ls == nil {
			ls = []hub.Launcher{{Name: "claude-main", DisplayName: "Claude 主力", Agent: "claude", Model: "claude-opus-5-5", Machines: []string{"lab"}}}
		}
		reply(map[string]any{"launchers": ls})
	case len(parts) == 3 && parts[0] == "machines" && parts[2] == "launchers" && r.Method == "GET":
		ls := f.machineLaunch[parts[1]]
		reply(map[string]any{"launchers": ls})
	case len(parts) == 4 && parts[0] == "sessions" && parts[3] == "messages" && r.Method == "POST":
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		body["machine"] = parts[1]
		body["session"] = parts[2]
		f.mu.Lock()
		f.sent = append(f.sent, body)
		f.mu.Unlock()
		reply(struct{}{})
	case len(parts) == 5 && parts[0] == "tasks" && parts[2] == "agents" && (r.Method == "PUT" || r.Method == "DELETE"):
		t := graph.Find(f.list, parts[1])
		if t == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Method == "PUT" {
			t.Agents = append(t.Agents, ext.TodoAgent{MachineID: parts[3], SessionID: parts[4]})
		} else {
			t.Agents = slices.DeleteFunc(t.Agents, func(a ext.TodoAgent) bool { return a.SessionID == parts[4] })
		}
		reply(struct{}{})
	case key == "POST notify":
		reply(struct{}{})
	case len(parts) == 4 && parts[0] == "sessions" && parts[3] == "interrupt" && r.Method == "POST":
		f.mu.Lock()
		f.interrupted = append(f.interrupted, parts[1]+"/"+parts[2])
		f.mu.Unlock()
		reply(struct{}{})
	case key == "GET assistant":
		reply(hub.AssistantView{MachineID: "lab", Main: "main-chat", Launcher: "claude-main"})
	case key == "POST assistant/conversations":
		var req hub.StartConversation
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		f.assistantConv = append(f.assistantConv, req)
		idx := len(f.assistantConv)
		f.mu.Unlock()
		reply(map[string]any{"session": hub.Session{Machine: "lab", ID: fmt.Sprintf("leader-sess-%d", idx), Title: "专属方向主管"}})
	case len(parts) == 4 && parts[0] == "assistant" && parts[1] == "conversations" && parts[3] == "pin" && r.Method == "POST":
		f.mu.Lock()
		f.pinnedConvs = append(f.pinnedConvs, parts[2])
		f.mu.Unlock()
		reply(struct{}{})
	case key == "POST assistant/directions":
		var req ext.CreateDirectionRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		ld := ext.Leader{ID: fmt.Sprintf("dir-%d", len(f.leaders)+1), Title: req.Name, Name: req.Name, Project: req.Project, External: true, MachineID: req.MachineID, SessionID: req.SessionID, By: "user", At: f.now}
		f.mu.Lock()
		f.leaders = append(f.leaders, ld)
		f.mu.Unlock()
		reply(map[string]any{"leader": ld})
	case len(parts) == 4 && parts[0] == "assistant" && parts[1] == "directions" && parts[3] == "make" && r.Method == "POST":
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		ld := ext.Leader{ID: parts[2], Title: body["title"], Name: body["title"], Project: body["project"], External: false, MachineID: "lab", SessionID: parts[2], By: "user", At: f.now}
		f.mu.Lock()
		f.leaders = append(f.leaders, ld)
		f.mu.Unlock()
		reply(map[string]any{"leader": ld})
	case len(parts) == 4 && parts[0] == "assistant" && parts[1] == "directions" && parts[3] == "progress" && r.Method == "POST":
		var req ext.DirectionProgressRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		f.leaderProg = append(f.leaderProg, req)
		f.mu.Unlock()
		reply(map[string]any{"leader": ext.Leader{ID: parts[2], Title: "方向", Progress: &ext.LeaderProgress{Reached: req.Reached, Doing: req.Doing, NeedsYou: req.NeedsYou, Links: req.Links, At: f.now}}})
	case key == "GET assistant/leaders":
		ls := f.leaders
		if len(ls) == 0 {
			ls = []ext.Leader{{ID: "lead", Project: "a", Title: "方向"}}
		}
		reply(map[string]any{"leaders": ls})
	case len(parts) == 4 && parts[0] == "sessions" && parts[3] == "items" && r.Method == "GET":
		f.mu.Lock()
		var custom []hub.TranscriptItem
		if f.transcripts != nil {
			custom = slices.Clone(f.transcripts[parts[1]+"/"+parts[2]])
		}
		txt := ""
		if f.replies != nil {
			txt = f.replies[parts[1]+"/"+parts[2]]
		}
		f.mu.Unlock()
		if len(custom) > 0 {
			reply(map[string]any{"items": custom})
			return
		}
		if txt == "" {
			txt = "异常：测试超时"
		}
		reply(map[string]any{"items": []any{args{"role": "assistant", "kind": "text", "text": txt}}})
	default:
		f.t.Errorf("意外请求 %s", key)
		w.WriteHeader(400)
	}
}

func setup(t *testing.T) (*Desk, *fixture) {
	f := &fixture{t: t, now: time.Date(2026, 5, 6, 10, 30, 0, 0, time.UTC), kb: map[string]wire.KBDetail{}, entries: map[string][]wire.KBEntry{}}
	for _, x := range []struct{ id, name string }{{"a", "方舟"}, {"b", "星云"}} {
		meta := map[string]any{"name": x.name, "goal": "测试目标", "dirs": []string{"lab:/sample/" + x.id}}
		if x.id == "a" {
			meta["chats"] = []string{"room"}
		}
		f.kb["projects/"+x.id] = wire.KBDetail{Kind: "projects", ID: x.id, Meta: json.RawMessage(toJSON(meta))}
		f.entries["projects"] = append(f.entries["projects"], wire.KBEntry{Kind: "projects", ID: x.id, Name: x.name})
	}
	f.kb["chats/room"] = wire.KBDetail{Kind: "chats", ID: "room", Meta: json.RawMessage(`{"source":"lark","kind":"group","source_id":"group-ref"}`)}
	h := httptest.NewServer(f)
	t.Cleanup(h.Close)
	c, e := hub.New(f, h.URL, store.ID())
	if e != nil {
		t.Fatal(e)
	}
	d, e := New(c, t.TempDir(), "UTC", Config{AI: true, MeetingEvents: true, Lark: true, Classify: true}, nil)
	if e != nil {
		t.Fatal(e)
	}
	d.now = func() time.Time { return f.now }
	for _, x := range f.entries["projects"] {
		p := d.state.For(x.ID)
		p.Name = x.Name
		p.Goal = "测试目标"
		p.Dirs = []string{"lab:/sample/" + x.ID}
		p.LinkedKBProjects = []string{x.ID}
	}
	d.state.For("a").Chats = []string{"room"}
	s := &d.state.For("a").Settings
	s.Machine = "lab"
	s.Leader = "lead"
	s.Policy = "green"
	s.Autonomous = true
	s.Contacts = []string{"协作方"}
	return d, f
}

func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}

func do(t *testing.T, d *Desk, cmd string, a args) string {
	t.Helper()
	var id string
	must(t, d.with(t.Context(), true, func(o *op) error {
		p, e := o.profile("a")
		if e != nil {
			return e
		}
		id, e = o.command(p, cmd, a)
		return e
	}))
	return id
}

func fail(t *testing.T, d *Desk, cmd string, a args) {
	t.Helper()
	if e := d.with(t.Context(), true, func(o *op) error {
		p, e := o.profile("a")
		if e != nil {
			return e
		}
		_, e = o.command(p, cmd, a)
		return e
	}); e == nil {
		t.Fatalf("应拒绝 %s", cmd)
	}
}

func count(xs []string, x string) int {
	n := 0
	for _, v := range xs {
		if x == v {
			n++
		}
	}
	return n
}

func event(t *testing.T, d *Desk, name string, v any) {
	t.Helper()
	must(t, d.Event(t.Context(), name, []byte(toJSON(v))))
}

// planningTaskJSON renders the real TaskSummary + planning envelope the server returns for
// include=owner_rows,planning. Missing required planning members are exercised separately.
func planningTaskJSON(t ext.Todo, dependenciesComplete bool, revision int64) map[string]any {
	agents := make([]map[string]any, 0, len(t.Agents))
	for _, a := range t.Agents {
		agent := map[string]any{
			"machine_id": a.MachineID,
			"session_id": a.SessionID,
			"title":      a.Title,
			"cwd":        a.Cwd,
		}
		if !a.LinkedAt.IsZero() {
			agent["linked_at"] = a.LinkedAt.Format(time.RFC3339)
		}
		if a.ReleasedAt != nil {
			agent["released_at"] = a.ReleasedAt.Format(time.RFC3339)
		}
		if a.DismissedAt != nil {
			agent["dismissed_at"] = a.DismissedAt.Format(time.RFC3339)
		}
		if a.StartError != "" {
			agent["start_error"] = a.StartError
		}
		agents = append(agents, agent)
	}
	after := t.After
	if after == nil {
		after = []string{}
	}
	blockers := t.PrerequisiteBlockers
	if blockers == nil {
		blockers = []string{}
	}
	row := map[string]any{
		"id":             t.ID,
		"manager":        "assistant",
		"title":          t.Title,
		"kind":           t.Kind,
		"project":        t.Project,
		"direction_id":   t.DirectionID,
		"created_at":     t.CreatedAt.Format(time.RFC3339),
		"updated_at":     t.UpdatedAt.Format(time.RFC3339),
		"state_revision": revision,
		"part_of":        t.PartOf,
		"split_from":     t.SplitFrom,
		"merged_into":    t.MergedInto,
		"planning": map[string]any{
			"notes":                  t.Notes,
			"after":                  after,
			"agents":                 agents,
			"prerequisite_blockers":  blockers,
			"require_accepted_after": t.RequireAcceptedAfter,
			"dependencies_complete":  dependenciesComplete,
			"start_error":            t.StartError,
			"stage":                  t.Stage,
			"stage_kind":             t.StageKind,
			"pr_url":                 t.PRURL,
			"due_date":               t.DueDate,
		},
	}
	if t.DoneAt != nil {
		row["done_at"] = t.DoneAt.Format(time.RFC3339)
	}
	if t.CancelledAt != nil {
		row["cancelled_at"] = t.CancelledAt.Format(time.RFC3339)
	}
	if t.DoneBy != "" {
		row["done_by"] = t.DoneBy
	}
	if t.DoneReason != "" {
		row["done_reason"] = t.DoneReason
	}
	if t.DueAt != nil {
		row["due_at"] = t.DueAt.Format(time.RFC3339)
	}
	if t.Thread != nil {
		row["planning"].(map[string]any)["thread"] = map[string]any{
			"channel": t.Thread.Channel,
			"chat_id": t.Thread.ChatID,
		}
	}
	return row
}
