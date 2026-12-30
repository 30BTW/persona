package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// versionGate, when set, parks the next marked request's source-version reads until release closes. It gives a
// deterministic point after the handler captured its moves but before it joins the build flight.
type versionGate struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func newVersionGate() *versionGate {
	return &versionGate{entered: make(chan struct{}), release: make(chan struct{})}
}

func (g *versionGate) enteredOnce() {
	g.once.Do(func() { close(g.entered) })
}

func (g *versionGate) wait(ctx context.Context) {
	g.enteredOnce()
	<-g.release
}

// runsNode is a computer whose Agents the test moves.
type runsNode struct {
	cardsNode
	during *buildHook
	mu     sync.Mutex
	rows   map[string]proto.Session
}

func (n *runsNode) list() []proto.Session {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := []proto.Session{{SessionID: "dir_example", Title: "Chat", Assistant: true, State: proto.StateIdle}}
	for _, row := range n.rows {
		out = append(out, row)
	}
	return out
}

func (n *runsNode) DeviceCall(ctx context.Context, call w.DeviceCall) (json.RawMessage, error) {
	if call.Method != w.DeviceSessionsList {
		return n.cardsNode.DeviceCall(ctx, call)
	}
	reply, err := json.Marshal(map[string]any{"sessions": n.list()})
	n.during.at("the runs were read") // the answer is from before
	return reply, err
}

// buildHook does something once, at one moment of the next build of a list.
type buildHook struct {
	mu     sync.Mutex
	moment string
	do     func()
}

var buildMoments = []string{"the states are read", "the runs were read", "the list is built"}

func (h *buildHook) set(moment string, do func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.moment, h.do = moment, do
}

// waiting says whether the moment is still to come.
func (h *buildHook) waiting() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.do != nil
}

func (h *buildHook) at(moment string) {
	h.mu.Lock()
	do := h.do
	if h.moment != moment {
		do = nil
	}
	if do != nil {
		h.do = nil
	}
	h.mu.Unlock()
	if do != nil {
		do()
	}
}

// runsStore counts the lists that are built and has their moments.
type runsStore struct {
	workspaceReadStore
	during      *buildHook
	building    atomic.Bool
	versions    atomic.Int32
	versionGate *versionGate
}

func (s *runsStore) ListTodoStateChanges(ctx context.Context, ids []string, known map[string]string) (map[string]db.TodoStateRow, map[string]string, error) {
	s.during.at("the states are read")
	s.building.Store(true)
	// Count only builds the test's own HTTP reads made; a session change can read states on its own path.
	if ctx.Value(listRequestMark{}) == true {
		s.builds.Add(1)
	}
	return s.Store.ListTodoStateChanges(ctx, ids, known)
}

// TodoListSourceVersion is read once more after a build, before its list is kept.
func (s *runsStore) TodoListSourceVersion(ctx context.Context) (string, error) {
	s.versions.Add(1)
	if s.versionGate != nil && ctx.Value(listRequestMark{}) == true {
		s.versionGate.wait(ctx)
	}
	if s.building.Swap(false) {
		s.during.at("the list is built")
	}
	return s.workspaceReadStore.TodoListSourceVersion(ctx)
}

// runsReader reads the task list of a manager whose Agents move, on fake time that starts now: what a change of the runs
// sets off waits a second.
type runsReader struct {
	t     *testing.T
	node  *runsNode
	svc   *assistant.Service
	store *runsStore
	do    func(method, target, body, role string) *httptest.ResponseRecorder
}

// advance moves the clock of the synctest bubble on by d and lets what comes due finish. It takes no real time, and may
// only be called inside a bubble (withRuns), never to wait for something real.
func advance(d time.Duration) {
	<-time.After(d)
	synctest.Wait()
}

// withRuns has two waiting and three working tasks. run_1 works for todo_003 and run_3 for todo_004, which nobody
// supervises, so they read as their Agents do; run_2 works for none.
func withRuns(t *testing.T, test func(r *runsReader)) {
	t.Helper()
	if os.Getenv(dbtest.Env) == "" {
		t.Skip(dbtest.Env + " not set") // skipped inside the bubble, the test would count as passed
	}
	now := time.Now()
	synctest.Test(t, func(t *testing.T) {
		advance(time.Until(now)) // the database's own clock is the real one
		during := &buildHook{}
		r := &runsReader{t: t, node: &runsNode{during: during, rows: map[string]proto.Session{}}}
		r.svc = cardsManagerOn(t, 2, 3, r.node, func(store *repositorystore.Store) assistant.Store {
			r.store = &runsStore{workspaceReadStore: workspaceReadStore{Store: store}, during: during}
			if err := store.Transaction(t.Context(), func(tx pgx.Tx) error {
				_, err := tx.Exec(t.Context(), `DELETE FROM todo_supervision WHERE todo_id IN ('todo_003', 'todo_004')`)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			return r.store
		})
		r.do = asMarkedRole(r.svc)
		r.move("run_2", "works")
		for id, task := range map[string]string{"run_1": "todo_003", "run_3": "todo_004"} {
			r.move(id, "works")
			if res := r.do(http.MethodPut, "/api/v1/tasks/"+task+"/agents/server/"+id, "{}", "full"); res.Code != http.StatusOK {
				t.Fatalf("link: %d %s", res.Code, res.Body)
			}
			r.move(id, "works") // the first one after the link writes the Agent's title and the task's stage
		}
		advance(time.Minute) // what the writes set off is over
		test(r)
		advance(time.Minute)
	})
}

var runMoves = []string{"works", "asks", "rests", "is gone"}

// set has the Agent id do something; the manager is not told.
func (r *runsReader) set(id, what string) {
	at := time.Now().UTC()
	row := proto.Session{SessionID: id, Title: "Agent " + id, Status: proto.StatusWorking, State: proto.StateWorking, StateSince: at, UpdatedAt: at, Activity: "a step at " + at.String()}
	switch what {
	case "asks":
		row.Status, row.State, row.PendingInteractions, row.Asks = proto.StatusBlocked, proto.StateNeedsYou, 1, "Which one?"
	case "rests":
		row.Status, row.State, row.Activity = proto.StatusIdle, proto.StateIdle, ""
	}
	r.node.mu.Lock()
	defer r.node.mu.Unlock()
	if was, ok := r.node.rows[id]; ok && was.State == row.State {
		row.StateSince = was.StateSince // one more step of the same turn
	}
	if r.node.rows[id] = row; what == "is gone" {
		delete(r.node.rows, id)
	}
}

func (r *runsReader) tell() {
	r.svc.SessionsChanged(context.Background(), w.DeviceSessions{MachineID: "server", Sessions: r.node.list()})
}

func (r *runsReader) move(id, what string) { r.set(id, what); r.tell() }

// meanwhile does something at a moment of the next build.
func (r *runsReader) meanwhile(moment string, do func()) {
	r.store.building.Store(false) // the manager's look at a change reads the states too, and builds no list
	r.store.during.set(moment, do)
}

func (r *runsReader) read(target, role string) string {
	res := r.do(http.MethodGet, target, "", role)
	if res.Code != http.StatusOK {
		r.t.Errorf("%s: %d %s", target, res.Code, res.Body)
	}
	return res.Body.String()
}

func (r *runsReader) write(title string) {
	if res := r.do(http.MethodPatch, "/api/v1/tasks/todo_003", fmt.Sprintf(`{"title":%q}`, title), "full"); res.Code != http.StatusOK {
		r.t.Errorf("write: %d %s", res.Code, res.Body)
	}
}

// anew is the phone's list worked out for this read alone: no list is kept for a caller that is not the owner's own app.
func (r *runsReader) anew() string { return r.read(phoneTasksRead, "readonly") }

// refresh says how many lists each of the page's two reads builds.
func (r *runsReader) refresh() string {
	built := func(target string) int32 {
		before := r.store.builds.Load()
		r.read(target, "full")
		return r.store.builds.Load() - before
	}
	return fmt.Sprintf("%d+%d", built(openTasksRead), built(closedTasksRead))
}

func TestTaskListPlanningEarly304(t *testing.T) {
	withRuns(t, func(r *runsReader) {
		t := r.t
		const plain, planned = "/api/v1/tasks", "/api/v1/tasks?include=planning"
		read := func(path, tag string, status int) *httptest.ResponseRecorder {
			t.Helper()
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set(w.RoleHeader, "full")
			if tag != "" {
				req.Header.Set("If-None-Match", tag)
			}
			res := httptest.NewRecorder()
			before := r.store.versions.Load()
			r.svc.ServeHTTP(res, req)
			reads := r.store.versions.Load() - before
			got := res.Header().Get("ETag")
			if res.Code != status || got == "" {
				t.Fatalf("%s: status %d, tag %q, want %d: %.250s", path, res.Code, got, status, res.Body)
			}
			if status == http.StatusNotModified {
				// Only the early validator reads the store version once. A snapshot lookup reads it again.
				if got != tag || res.Body.Len() != 0 || reads != 1 {
					t.Fatalf("early 304: tag %q, body %d bytes, %d version reads", got, res.Body.Len(), reads)
				}
			} else if got == tag || got != w.TaskListETag(res.Body.Bytes()) {
				t.Fatalf("%s: expected a fresh ETag for the body, got %q", path, got)
			}
			t.Logf("%s: %d, store version reads %d", path, res.Code, reads)
			return res
		}
		var tag string
		planning := func() *w.TaskPlanning {
			t.Helper()
			res := read(planned, tag, http.StatusOK)
			tag = res.Header().Get("ETag")
			read(planned, tag, http.StatusNotModified)
			var list w.TaskList
			if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil {
				t.Fatal(err)
			}
			for _, row := range list.Tasks {
				if row.ID == "todo_003" && row.Planning != nil {
					return row.Planning
				}
			}
			t.Fatal("missing planning for the task linked to run_1")
			return nil
		}
		p := planning()
		if len(p.After) != 0 || p.Notes == "Revised notes" || len(p.Agents) != 1 || p.Agents[0].Title != "Agent run_1" {
			t.Fatalf("unexpected initial planning: %+v", p)
		}
		ordinary := read(plain, "", http.StatusOK).Header().Get("ETag")
		if read(planned, ordinary, http.StatusOK).Header().Get("ETag") != tag ||
			read(plain, tag, http.StatusOK).Header().Get("ETag") != ordinary {
			t.Fatal("ordinary and planning requests did not keep their own validators")
		}

		patch := func(body string) {
			t.Helper()
			if res := r.do(http.MethodPatch, "/api/v1/tasks/todo_003", body, "full"); res.Code != http.StatusOK {
				t.Fatalf("patch %s: %d %s", body, res.Code, res.Body)
			}
			synctest.Wait()
		}
		patch(`{"notes":"Revised notes"}`)
		if p = planning(); p.Notes != "Revised notes" {
			t.Fatalf("stale notes: %q", p.Notes)
		}
		patch(`{"after":["todo_004"]}`)
		if p = planning(); !slices.Equal(p.After, []w.TaskID{"todo_004"}) {
			t.Fatalf("stale prerequisites: %v", p.After)
		}
		r.node.mu.Lock()
		session := r.node.rows["run_1"]
		session.Title = "Revised session title"
		r.node.rows["run_1"] = session
		r.node.mu.Unlock()
		r.tell()
		synctest.Wait()
		if p = planning(); len(p.Agents) != 1 || p.Agents[0].Title != session.Title {
			t.Fatalf("stale session: %+v", p.Agents)
		}
	})
}

// Unrelated sessions and working-step jitter on an already-working linked Agent leave the kept list warm without
// rebuilding. Real linked-run state changes invalidate the kept list once, stay warm across the settle window, and
// discard a build when another linked run changes mid-build.
func TestListBuiltWhileRunsChangeIsKept(t *testing.T) {
	withRuns(t, func(r *runsReader) {
		check := func(what string, want ...string) {
			t.Helper()
			for i, want := range want {
				if got := r.refresh(); got != want {
					t.Errorf("%s, refresh %d: lists built %s, want %s", what, i+1, got, want)
				}
			}
		}
		check("nothing changed", "1+0", "0+0")
		for _, id := range []string{"run_1", "run_2"} {
			r.move(id, "works")
			check(id+" working jitter", "0+0")
		}
		r.move("run_2", "asks")
		check("unrelated run_2 asks", "0+0")
		for _, state := range []string{"asks", "works", "rests", "works"} {
			r.move("run_1", state)
			check("run_1 "+state, "1+0", "0+0")
			advance(900 * time.Millisecond)
			check("run_1 "+state+" 900 ms ago", "0+0")
			advance(time.Minute)
			check("run_1 "+state+" a minute ago", "0+0")
		}
		for _, moment := range buildMoments {
			for _, kept := range []bool{true, false} { // whether there is a list from before, which is checked first
				if !kept {
					r.write("Title when " + moment)
					advance(time.Minute)
				}
				r.move("run_1", "asks")
				r.meanwhile(moment, func() { r.move("run_3", "asks") })
				check(fmt.Sprintf("a run changed when %s, with a list from before %t", moment, kept), "1+1", "0+0")
				r.move("run_1", "works")
				r.move("run_3", "works")
				advance(time.Minute)
			}
		}
	})
}

// together sends the page's two reads at once, the second while the list is built for the first, and says how many
// lists that takes and what each read answered. change runs at the first build's state read when non-nil. When join is
// true the change happens only after the second request has captured its moves and joined the in-flight build; when
// false it happens before the second request starts, so that request takes the new key. A nil change leaves the
// state unchanged while the second request joins the first build.
func (r *runsReader) together(first, second string, change func(), join bool) (int32, string, string) {
	r.t.Helper()
	built := r.store.builds.Load()
	entered, release := make(chan struct{}), make(chan struct{})
	r.store.during.set("the states are read", func() {
		close(entered)
		<-release
	})
	firstBody := make(chan string, 1)
	go func() { firstBody <- r.read(first, "full") }()
	<-entered

	gate := newVersionGate()
	if join {
		r.store.versionGate = gate
	}
	if !join && change != nil {
		change()
	}
	secondBody := make(chan string, 1)
	go func() { secondBody <- r.read(second, "full") }()
	if join {
		// The gate parks the second request after its handler captured the moves but before it joins the flight.
		select {
		case <-gate.entered:
		case <-time.After(10 * time.Second):
			r.t.Fatal("the second read never reached the version gate")
		}
		if change != nil {
			change()
		}
		close(gate.release)
		synctest.Wait()
		select {
		case body := <-secondBody:
			r.t.Fatalf("the second read returned before the first build was released: %s", body)
		default:
		}
	} else {
		synctest.Wait()
	}
	close(release)
	first, second = <-firstBody, <-secondBody
	r.store.versionGate = nil
	return r.store.builds.Load() - built, first, second
}

// taskIDs answers the task IDs a list body contains.
func taskIDs(t *testing.T, body string) map[string]bool {
	t.Helper()
	var list w.TaskList
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, task := range list.Tasks {
		ids[string(task.ID)] = true
	}
	return ids
}

// The page asks for its open and its closed tasks at once. A task write or run change before the pair invalidates the
// warm lists; when nothing changes while the second request joins, both reads share one build and the next refresh
// stays warm. A run change after the second joined keeps the stale result out of the cache, so the next refresh
// rebuilds the open list once. When the change lands before the second request starts, that request uses the new key
// and builds a second list, after which the cache answers both reads.
func TestOpenAndClosedTasksReadTogetherBuildNoMoreLists(t *testing.T) {
	withRuns(t, func(r *runsReader) {
		for _, reads := range [][2]string{{openTasksRead, closedTasksRead}, {closedTasksRead, openTasksRead}} {
			for _, tc := range []struct {
				name       string
				invalidate func()
				change     func()
				join       bool
				want       int32
				after      []string
			}{
				{"a task was written before the pair", func() { r.write("Before " + reads[0]) }, nil, true, 1, []string{"0+0"}},
				{"a linked run changed before the pair", func() { r.move("run_1", "asks") }, nil, true, 1, []string{"0+0"}},
				{"the second joined before another linked run changed", func() { r.move("run_1", "asks") }, func() { r.move("run_3", "asks") }, true, 1, []string{"1+0", "0+0"}},
				{"another linked run changed before the second started", func() { r.move("run_1", "asks") }, func() { r.move("run_3", "asks") }, false, 2, []string{"0+0"}},
			} {
				r.move("run_1", "works")
				r.move("run_3", "works")
				advance(time.Minute)
				tc.invalidate()
				synctest.Wait()
				got, firstBody, secondBody := r.together(reads[0], reads[1], tc.change, tc.join)
				if got != tc.want {
					t.Errorf("%s, %s first: %d lists built, want %d", tc.name, reads[0], got, tc.want)
				}
				ids := map[string]map[string]bool{reads[0]: taskIDs(t, firstBody), reads[1]: taskIDs(t, secondBody)}
				if !ids[openTasksRead]["todo_003"] {
					t.Errorf("the open read %q lost todo_003: %v", reads[0], ids[openTasksRead])
				}
				if len(ids[closedTasksRead]) != 0 {
					t.Errorf("the closed read %q contained active tasks: %v", reads[1], ids[closedTasksRead])
				}
				for i, want := range tc.after {
					if got := r.refresh(); got != want {
						t.Errorf("%s, %s first, refresh %d: %s, want %s", tc.name, reads[0], i+1, got, want)
					}
				}
				advance(time.Minute)
			}
		}
	})
}

// onFakeTime hides the test from rapid, which else ends early: it holds fake time against the test's real deadline.
type onFakeTime struct{ *testing.T }

// revision is what a client that has a list asks to learn whether that one still holds.
func (r *runsReader) revision() string {
	return r.do(http.MethodGet, "/api/v1/tasks/revision", "", "full").Header().Get(w.TaskRevisionHeader)
}

// Whatever the runs do, and whenever, a read of the kept list answers what a list built for it alone does. And a client
// that is told that the revision of its list still holds has that list.
func TestKeptTaskListIsTheOneBuiltAnew(t *testing.T) {
	withRuns(t, func(r *runsReader) {
		working := r.anew()
		r.move("run_1", "rests")
		if r.anew() == working {
			t.Fatal("the list does not follow the Agents")
		}
		titles := 0
		rapid.Check(onFakeTime{t}, func(rt *rapid.T) {
			same := func(what, got string) {
				if want := r.anew(); got != want {
					rt.Fatalf("%s: the list read is\n%s\nbuilt anew it is\n%s", what, got, want)
				}
			}
			r.move("run_1", "works")
			r.move("run_3", "works")
			advance(time.Minute)
			var untold atomic.Int32
			clients := map[string]string{} // the lists read, by revision
			for range rapid.IntRange(2, 9).Draw(rt, "steps") {
				id, what := rapid.SampledFrom([]string{"run_1", "run_3", "run_2"}).Draw(rt, "run"), rapid.SampledFrom(runMoves).Draw(rt, "does")
				switch step := rapid.SampledFrom([]string{"move", "move", "move while building", "tell late", "wait", "wait", "write", "two reads"}).Draw(rt, "step"); step {
				case "move":
					r.move(id, what)
				case "move while building": // the read itself may tell the state before or after
					moment := rapid.SampledFrom(buildMoments).Draw(rt, "when")
					if rapid.Bool().Draw(rt, "after another") {
						r.move("run_2", "works")
					}
					before := r.anew()
					r.meanwhile(moment, func() { r.move(id, what) })
					got := r.read(phoneTasksRead, "full")
					missed := r.store.during.waiting()
					r.store.during.set("", nil)
					next := r.read(phoneTasksRead, "full")
					if after := r.anew(); untold.Load() == 0 && (next != after || got != before && (missed || got != after)) {
						rt.Fatalf("a run changed when %s: the list read is\n%s\nthe next one\n%s\nbefore it was\n%s\nafter it\n%s", moment, got, next, before, after)
					}
				case "tell late": // the manager hears of it within two seconds, and answers what it knows until then
					r.set(id, what)
					untold.Add(1)
					time.AfterFunc(time.Duration(rapid.IntRange(1, 2000).Draw(rt, "ms"))*time.Millisecond, func() { r.tell(); untold.Add(-1) })
				case "wait":
					advance(rapid.SampledFrom([]time.Duration{time.Millisecond, 500 * time.Millisecond, 999 * time.Millisecond, time.Second,
						1001 * time.Millisecond, 1100 * time.Millisecond, 3 * time.Second, time.Minute}).Draw(rt, "for"))
				case "write":
					titles++
					r.write(fmt.Sprintf("Title %d", titles))
				case "two reads":
					var got [2]string
					var reads sync.WaitGroup
					for i := range got {
						reads.Go(func() { got[i] = r.read(phoneTasksRead, "full") })
					}
					reads.Wait()
					if untold.Load() == 0 {
						same("the first of two reads at once", got[0])
						same("the second of two reads at once", got[1])
					}
				}
				// building one anew tells the manager how the tasks read, so not after every step
				compare := untold.Load() == 0 && rapid.Bool().Draw(rt, "compare")
				if has, ok := clients[r.revision()]; ok && compare && rapid.Bool().Draw(rt, "by revision") {
					same("the revision of an earlier list still holds", has)
				}
				res := r.do(http.MethodGet, phoneTasksRead, "", "full")
				if tag := res.Header().Get(w.TaskRevisionHeader); tag != "" {
					clients[tag] = res.Body.String()
				}
				if compare {
					same("after the step", res.Body.String())
				}
			}
			advance(3 * time.Second)
			same("at the end", r.read(phoneTasksRead, "full"))
		})
		for _, what := range runMoves { // and what time alone changes
			r.move("run_1", what)
			r.read(phoneTasksRead, "full")
			for _, wait := range []time.Duration{time.Hour, 25 * time.Hour, 50 * time.Hour} {
				advance(wait)
				if got, want := r.read(phoneTasksRead, "full"), r.anew(); got != want {
					t.Errorf("a run that %s, %v later: the list read is\n%s\nbuilt anew it is\n%s", what, wait, got, want)
				}
			}
		}
	})
}
