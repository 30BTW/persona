package integration_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type refreshStore struct {
	*directionTreeStore
	pause  func()
	builds atomic.Int64
}

func (s *refreshStore) ListTodoStates(context.Context, []string) (map[string]db.TodoStateRow, error) {
	s.builds.Add(1)
	return nil, nil
}

func (s *refreshStore) PutSetting(ctx context.Context, key string, value any) error {
	if key == "launchers.health" && s.pause != nil {
		s.pause()
	}
	return s.directionTreeStore.PutSetting(ctx, key, value)
}

func newRefreshFixture(t testing.TB) (*assistant.Service, *inventory, *refreshStore, []proto.Session) {
	t.Helper()
	st := &refreshStore{directionTreeStore: &directionTreeStore{MemStore: &platformtest.MemStore{}}}
	if err := st.PutSetting(t.Context(), "assistant", assistant.Settings{MachineID: "box", Main: "main"}); err != nil {
		t.Fatal(err)
	}
	var rows []proto.Session
	now := time.Now()
	for i := range 16 {
		id := fmt.Sprintf("task-%d", i)
		st.todos = append(st.todos, db.TodoRow{ID: id, Title: "Check trail access", CreatedAt: now, UpdatedAt: now})
		st.agents = append(st.agents, db.TodoAgentRow{TodoID: id, MachineID: "box", SessionID: id, Title: "Trail access", LinkedAt: now})
		rows = append(rows, proto.Session{MachineID: "box", SessionID: id, Title: "Trail access", Status: proto.StatusWorking, State: proto.StateWorking})
	}
	d := &inventory{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{"box": rows}}
	svc := assistant.New(assistant.Options{Hub: &hub{}, Devices: d, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
	readRefreshTree(t, svc)
	svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "box", Sessions: rows})
	readRefreshTree(t, svc)
	return svc, d, st, rows
}

func readRefreshTree(t testing.TB, svc *assistant.Service) string {
	t.Helper()
	w := httptest.NewRecorder()
	svc.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, conversationTreePath, nil))
	if w.Code != http.StatusOK {
		t.Errorf("tree: %d %s", w.Code, w.Body)
	}
	return w.Body.String()
}

func TestDirectionTreeCoalescesSessionRefresh(t *testing.T) {
	svc, d, st, rows := newRefreshFixture(t)
	want := readRefreshTree(t, svc)
	if !strings.Contains(want, `"title":"Trail access"`) {
		t.Fatalf("missing active task session: %s", want)
	}
	paused, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	st.pause = sync.OnceFunc(func() { close(paused); <-resume })
	go func() {
		defer close(done)
		update := append([]proto.Session{}, rows...)
		update = append(update, proto.Session{SessionID: "failed-start", Launcher: "unrelated", StartError: "Start failed"})
		svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "box", Sessions: update})
	}()
	select {
	case <-paused:
	case <-done:
		t.Fatal("session update did not reach the pause")
	}
	before := st.builds.Load()
	during := readRefreshTree(t, svc)
	close(resume)
	<-done
	after := readRefreshTree(t, svc)
	if after != want || during != want {
		t.Fatal("an unrelated start changed the tree")
	}
	if got := st.builds.Load() - before; got != 1 {
		t.Errorf("tree builds during and after one update = %d, want 1", got)
	}

	// A real session change must make it through both the publication and callback paths.
	updated := append([]proto.Session{}, rows...)
	updated[0].Status, updated[0].State = proto.StatusIdle, proto.StateIdle
	d.mu.Lock()
	d.rows["box"] = updated
	d.mu.Unlock()
	if !svc.FleetEvent(t.Context(), assistantwire.EventFleetSessionsResync, []byte(`{"machine_id":"box"}`)) {
		t.Fatal("session publication was not handled")
	}
	fresh := readRefreshTree(t, svc)
	if fresh == want || !strings.Contains(fresh, `"state":"idle"`) {
		t.Fatalf("session state did not refresh on publication: %s", fresh)
	}
	svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "box", Sessions: updated})
	if got := readRefreshTree(t, svc); got != fresh {
		t.Errorf("session callback changed the published tree: %s", got)
	}
}

func BenchmarkDirectionTreeDuringSessionRefresh(b *testing.B) {
	svc, _, st, rows := newRefreshFixture(b)
	var reads, calls int64
	before, after := make(chan struct{}), make(chan struct{})
	var client sync.WaitGroup
	client.Go(func() {
		for range before {
			was := st.builds.Load()
			readRefreshTree(b, svc)
			reads += st.builds.Load() - was
			after <- struct{}{}
		}
	})
	st.pause = func() { calls++; before <- struct{}{}; <-after }
	update := make([]proto.Session, len(rows)+1)
	copy(update, rows)
	for i := 0; b.Loop(); i++ {
		update[len(rows)] = proto.Session{SessionID: fmt.Sprintf("failed-start-%d", i), Launcher: "unrelated", StartError: "Start failed"}
		svc.SessionsChanged(b.Context(), assistant.DeviceSessions{MachineID: "box", Sessions: update})
		was := st.builds.Load()
		readRefreshTree(b, svc)
		reads += st.builds.Load() - was
	}
	close(before)
	client.Wait()
	if calls < int64(b.N) {
		b.Fatalf("fixture paused %d times for %d events", calls, b.N)
	}
	b.ReportMetric(float64(reads)/float64(b.N), "builds/op")
}
