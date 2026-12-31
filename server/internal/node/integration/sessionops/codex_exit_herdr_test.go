package sessionops_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/herdrcore"
	"github.com/nwverse/persona/server/internal/proto"
)

type multiCodexThread struct {
	id     string
	name   string
	cwd    string
	parent string
	turn   string
	waits  bool
}

type multiAppServer struct {
	n      *testNode
	http   *httptest.Server
	mu     sync.Mutex
	socket *websocket.Conn

	threads       map[string]*multiCodexThread
	resumed       []string
	unsub         []string
	failReadCount map[string]int
	readFails     int
	unsubHoldOnce chan struct{}
	unsubHeld     bool
	unsubFail     bool
	unsubUnload   bool
	refuseConn    bool
	resumedCh     chan string
	unsubCh       chan string
	connectedCh   chan struct{}
	turnStarts    []string
	readBarrierID string
	readHitCh     chan struct{}
	readReleaseCh chan struct{}
}

func startMultiAppServer(n *testNode, threads ...*multiCodexThread) *multiAppServer {
	s := &multiAppServer{
		n:           n,
		threads:     map[string]*multiCodexThread{},
		resumedCh:   make(chan string, 32),
		unsubCh:     make(chan string, 32),
		connectedCh: make(chan struct{}, 16),
	}
	for _, th := range threads {
		cp := *th
		s.threads[cp.id] = &cp
	}
	s.http = httptest.NewServer(http.HandlerFunc(s.serve))
	n.t.Cleanup(func() {
		s.closeSocket()
		s.http.Close()
	})
	return s
}

func (s *multiAppServer) as(id string) proto.CodexServer {
	return proto.CodexServer{ID: id, Home: s.n.codexHome, Endpoint: "ws" + strings.TrimPrefix(s.http.URL, "http")}
}

func (s *multiAppServer) closeSocket() {
	s.mu.Lock()
	sock := s.socket
	s.socket = nil
	s.mu.Unlock()
	if sock != nil {
		_ = sock.CloseNow()
	}
}

func (s *multiAppServer) setRefuseConn(refuse bool) {
	s.mu.Lock()
	s.refuseConn = refuse
	s.mu.Unlock()
}

func (s *multiAppServer) push(v any) {
	s.mu.Lock()
	sock := s.socket
	s.mu.Unlock()
	if sock != nil {
		write(sock, v)
	}
}

func (s *multiAppServer) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	refuse := s.refuseConn
	s.mu.Unlock()
	if refuse {
		http.Error(w, "reconnecting", http.StatusServiceUnavailable)
		return
	}
	sock, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer sock.CloseNow()
	s.mu.Lock()
	s.socket = sock
	s.mu.Unlock()
	select {
	case s.connectedCh <- struct{}{}:
	default:
	}
	for {
		_, line, err := sock.Read(r.Context())
		if err != nil {
			return
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(line, &m) != nil || len(m.ID) == 0 {
			continue
		}
		ans, hold := s.answer(m.Method, m.Params)
		if ans == nil {
			return
		}
		ans["id"] = m.ID
		if hold != nil {
			go func(ch chan struct{}, msg map[string]any) {
				select {
				case <-ch:
					write(sock, msg)
				case <-r.Context().Done():
				}
			}(hold, ans)
			continue
		}
		write(sock, ans)
	}
}

func (s *multiAppServer) answer(method string, params json.RawMessage) (map[string]any, chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var p struct {
		ThreadID     string `json:"threadId"`
		IncludeTurns bool   `json:"includeTurns"`
	}
	_ = json.Unmarshal(params, &p)
	res := map[string]any{}
	switch method {
	case "initialize":
		res["codexHome"] = s.n.codexHome
	case "thread/loaded/list":
		ids := make([]string, 0, len(s.threads))
		for id := range s.threads {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		res["data"] = ids
	case "thread/read", "thread/resume":
		if method == "thread/read" && s.readBarrierID != "" && p.ThreadID == s.readBarrierID && s.readReleaseCh != nil {
			hit, rel := s.readHitCh, s.readReleaseCh
			s.readBarrierID = ""
			s.mu.Unlock()
			select {
			case hit <- struct{}{}:
			default:
			}
			<-rel
			s.mu.Lock()
		}
		if method == "thread/read" && s.failReadCount[p.ThreadID] > 0 {
			s.failReadCount[p.ThreadID]--
			s.readFails++
			return map[string]any{"error": map[string]any{"code": -32603, "message": "transient read failure"}}, nil
		}
		if method == "thread/resume" {
			s.resumed = append(s.resumed, p.ThreadID)
			select {
			case s.resumedCh <- p.ThreadID:
			default:
			}
		}
		th, ok := s.threads[p.ThreadID]
		if !ok {
			return map[string]any{"error": map[string]any{"code": -32602, "message": "not loaded"}}, nil
		}
		row := map[string]any{"id": th.id, "name": th.name, "cwd": th.cwd, "status": map[string]any{"type": "idle"}}
		if th.parent != "" {
			row["parentThreadId"] = th.parent
		}
		if th.turn != "" {
			flags := []string{}
			if th.waits {
				flags = append(flags, "waitingOnApproval")
			}
			row["status"] = map[string]any{"type": "active", "activeFlags": flags}
			if p.IncludeTurns {
				row["turns"] = []map[string]any{{"id": th.turn, "status": "inProgress"}}
			}
		}
		res["thread"] = row
	case "thread/unsubscribe":
		s.unsub = append(s.unsub, p.ThreadID)
		select {
		case s.unsubCh <- p.ThreadID:
		default:
		}
		if s.unsubHoldOnce != nil && !s.unsubHeld {
			s.unsubHeld = true
			return map[string]any{"result": res}, s.unsubHoldOnce
		}
		if s.unsubFail {
			return map[string]any{"error": map[string]any{"code": -32603, "message": "busy"}}, nil
		}
		if s.unsubUnload {
			delete(s.threads, p.ThreadID)
		}
	case "turn/start":
		s.turnStarts = append(s.turnStarts, p.ThreadID)
		if th, ok := s.threads[p.ThreadID]; ok {
			th.turn = "turn-phone-1"
			res["turn"] = map[string]any{"id": th.turn}
		}
	case "thread/queue/list":
		res["data"] = []any{}
	case "skills/list":
		res["data"] = []any{}
	}
	return map[string]any{"result": res}, nil
}

func (s *multiAppServer) completeTurn(threadID, turnID string) {
	s.mu.Lock()
	if th, ok := s.threads[threadID]; ok {
		th.turn = ""
	}
	sock := s.socket
	s.mu.Unlock()
	if sock != nil {
		write(sock, map[string]any{"method": "turn/completed", "params": map[string]any{
			"threadId": threadID,
			"turn":     map[string]any{"id": turnID, "status": "completed"},
		}})
	}
}

func (s *multiAppServer) unsubCount(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	for _, got := range s.unsub {
		if got == id {
			count++
		}
	}
	return count
}

func (s *multiAppServer) resumeCount(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	for _, got := range s.resumed {
		if got == id {
			count++
		}
	}
	return count
}

func (s *multiAppServer) turnStartCount(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	for _, got := range s.turnStarts {
		if got == id {
			count++
		}
	}
	return count
}

type multiHerdr struct {
	mu         sync.Mutex
	workspaces []map[string]any
	tabs       []map[string]any
	panes      []map[string]any
	agents     []map[string]any
}

func listenMultiHerdr(n *testNode) *multiHerdr {
	n.t.Helper()
	listener, err := herdr.Listen(filepath.Join(filepath.Dir(n.codexHome), "herdr.sock"))
	if err != nil {
		n.t.Fatal(err)
	}
	n.t.Cleanup(func() { _ = listener.Close() })
	h := &multiHerdr{}
	n.engine = "herdr"
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go h.serve(conn)
		}
	}()
	return h
}

func (h *multiHerdr) setSnapshot(workspaces, tabs, panes, agents []map[string]any) {
	h.mu.Lock()
	h.workspaces, h.tabs, h.panes, h.agents = workspaces, tabs, panes, agents
	h.mu.Unlock()
}

func (h *multiHerdr) serve(conn net.Conn) {
	defer conn.Close()
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return
	}
	var req struct {
		ID     string `json:"id"`
		Method string `json:"method"`
	}
	if json.Unmarshal(line, &req) != nil {
		return
	}
	h.mu.Lock()
	ws, tabs, panes, agents := h.workspaces, h.tabs, h.panes, h.agents
	h.mu.Unlock()
	if ws == nil {
		ws = []map[string]any{}
	}
	if tabs == nil {
		tabs = []map[string]any{}
	}
	if panes == nil {
		panes = []map[string]any{}
	}
	if agents == nil {
		agents = []map[string]any{}
	}
	var res any = map[string]any{}
	if req.Method == "session.snapshot" {
		res = map[string]any{"snapshot": map[string]any{
			"workspaces": ws, "tabs": tabs, "panes": panes, "agents": agents,
		}}
	}
	b, _ := json.Marshal(map[string]any{"id": req.ID, "result": res})
	_, _ = conn.Write(append(b, '\n'))
}

func writeRolloutFixture(t *testing.T, codexHome, id, cwd string, mtime time.Time) string {
	t.Helper()
	day := filepath.Join(codexHome, "sessions", mtime.Format("2006"), mtime.Format("01"), mtime.Format("02"))
	if err := os.MkdirAll(day, 0o700); err != nil {
		t.Fatal(err)
	}
	meta, _ := json.Marshal(map[string]any{
		"timestamp": mtime.UTC(),
		"type":      "session_meta",
		"payload":   map[string]any{"id": id, "cwd": cwd, "originator": "codex-tui", "source": "cli"},
	})
	path := filepath.Join(day, "rollout-"+mtime.Format("2006-01-02T15-04-05")+"-"+id+".jsonl")
	if err := os.WriteFile(path, append(meta, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return path
}

func lastReportedCodexJoined(n *testNode) (map[string]string, bool) {
	evts := n.events("codex.inventory")
	if len(evts) == 0 {
		return nil, false
	}
	var cfg proto.CodexConfig
	if err := json.Unmarshal([]byte(evts[len(evts)-1]), &cfg); err != nil {
		return nil, false
	}
	return cfg.Joined, true
}

func configureWithJoined(n *testNode, joined map[string]string, servers ...proto.CodexServer) {
	n.t.Helper()
	codexCfg := map[string]any{
		"homes":       []string{n.codexHome},
		"legacy_home": n.codexHome,
		"discovery":   false,
		"servers":     servers,
	}
	if len(joined) > 0 {
		codexCfg["joined"] = joined
	}
	n.must("node.configure", map[string]any{"engine": "none", "machine_id": "box", "codex": codexCfg})
	if n.engine != "" {
		n.must("engine.use", map[string]any{"engine": n.engine})
	}
	n.must("sessions.list", map[string]any{})
}

func TestCodexRunningUnplacedAssociatesUniqueHerdrSpaceAndChildInherits(t *testing.T) {
	const (
		rootID  = "01900000-0000-7000-8000-000000000001"
		childID = "01900000-0000-7000-8000-000000000002"
		ambigID = "01900000-0000-7000-8000-000000000003"
	)
	n := startNode(t, nil)
	base := t.TempDir()
	plainDir := filepath.Join(base, "plain-project")
	plainSub := filepath.Join(plainDir, "nested", "sub")
	ambigDir := filepath.Join(base, "shared-project")
	for _, d := range []string{plainSub, ambigDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h := listenMultiHerdr(n)
	h.setSnapshot(
		[]map[string]any{
			{"workspace_id": "w1", "label": "Plain", "number": 3, "cwd": plainDir},
			{"workspace_id": "w2", "label": "Task A", "number": 4, "cwd": ambigDir},
			{"workspace_id": "w3", "label": "Task B", "number": 5, "cwd": ambigDir},
		},
		nil, nil, nil,
	)
	srv := startMultiAppServer(n,
		&multiCodexThread{id: rootID, name: "root work", cwd: plainSub, turn: "turn-1"},
		&multiCodexThread{id: childID, name: "child work", cwd: plainSub, parent: rootID, turn: "turn-2"},
		&multiCodexThread{id: ambigID, name: "ambig work", cwd: ambigDir, turn: "turn-3"},
	)
	n.configure(srv.as("daemon"))

	n.untilRow("unplaced root placed in unique Herdr space", rootID, func(row proto.Session) bool {
		return row.SpaceID == "w1" && row.SpaceKind == "herdr" && row.SpaceName == "Plain" && row.SpaceIndex == 3
	})
	n.untilRow("delegated child inherits root Herdr space", childID, func(row proto.Session) bool {
		return row.IsSubagent && row.SpaceID == "w1" && row.SpaceKind == "herdr" && row.SpaceName == "Plain" && row.SpaceIndex == 3
	})
	n.untilRow("ambiguous workspace thread stays unplaced", ambigID, func(row proto.Session) bool {
		return row.SessionID == ambigID && row.Status == proto.StatusWorking
	})
	n.mu.Lock()
	rootRow := n.rows[rootID]
	ambigRow := n.rows[ambigID]
	n.mu.Unlock()
	if rootRow.Capabilities != nil && rootRow.Capabilities.Terminal {
		t.Fatalf("associated unplaced Codex root must not gain terminal capability: %+v", rootRow.Capabilities)
	}
	if rootRow.PaneID != "" {
		t.Fatalf("associated unplaced Codex root must keep empty pane_id: %q", rootRow.PaneID)
	}
	if ambigRow.SpaceID != "" {
		t.Fatalf("ambiguous spaces must not be guessed: got space %q (%q)", ambigRow.SpaceID, ambigRow.SpaceName)
	}
}

func TestCodexExitReleaseGraceRememberedJoinPhoneMessageAndUnload(t *testing.T) {
	const tid = "01900000-0000-7000-8000-000000000011"
	n := startNode(t, nil)
	workDir := filepath.Join(t.TempDir(), "alpha-work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeRolloutFixture(t, n.codexHome, tid, workDir, time.Now().Add(-time.Minute))

	h := listenMultiHerdr(n)
	workspaces := []map[string]any{{"workspace_id": "w1", "label": "Alpha", "number": 2, "cwd": workDir}}
	tabs := []map[string]any{{"tab_id": "w1:t1", "workspace_id": "w1", "label": "codex", "number": 1}}
	liveAgent := map[string]any{
		"agent": "codex", "agent_status": proto.StatusIdle, "pane_id": "w1:p1", "tab_id": "w1:t1",
		"workspace_id": "w1", "cwd": workDir, "agent_session": map[string]any{"kind": "id", "value": tid},
	}
	h.setSnapshot(workspaces, tabs, []map[string]any{liveAgent}, []map[string]any{liveAgent})

	srv := startMultiAppServer(n, &multiCodexThread{id: tid, name: "alpha thread", cwd: workDir})
	n.node.CodexExits().SetTiming(300*time.Millisecond, 500*time.Millisecond, 150*time.Millisecond, time.Second)
	configureWithJoined(n, map[string]string{tid: "daemon"}, srv.as("daemon"))

	// Wait until pane is live and thread is joined on the daemon.
	n.untilRow("pane live and joined", tid, func(row proto.Session) bool {
		return row.PaneID == "w1:p1" && row.CodexRoute == "app_server"
	})

	// Exit Codex from pane w1:p1 while keeping the workspace present.
	plainShell := map[string]any{"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "cwd": workDir}
	h.setSnapshot(workspaces, tabs, []map[string]any{plainShell}, nil)

	// After exit grace, remembered join is forgotten, thread/unsubscribe runs,
	// and the still-loaded idle thread is listed offline, still codex_app_server, and unplaced.
	n.until("remembered join forgotten and unsubscribed", func() bool {
		joined, ok := lastReportedCodexJoined(n)
		return ok && joined[tid] == "" && srv.unsubCount(tid) >= 1
	})
	n.untilRow("exited idle thread listed offline without workspace", tid, func(row proto.Session) bool {
		return row.SourceKind == "codex_app_server" && row.Status == proto.StatusOffline && !row.Attached && row.SpaceID == "" && row.PaneID == ""
	})

	// Phone sends a message to the exited thread: transient join (not remembered),
	// listed working while active (still never associated with a workspace), then released again once idle.
	srv.mu.Lock()
	srv.unsubUnload = true // unload on the second unsubscribe once the phone turn finishes
	srv.mu.Unlock()
	n.must("session.send", map[string]any{"session_id": tid, "text": "follow up from phone", "client_msg_id": "c-msg-1"})
	n.untilRow("phone message makes exited thread working without workspace", tid, func(row proto.Session) bool {
		return row.SourceKind == "codex_app_server" && row.Status == proto.StatusWorking && row.Attached && row.SpaceID == ""
	})
	if joined, ok := lastReportedCodexJoined(n); ok && joined[tid] != "" {
		t.Fatalf("transient phone join must not be remembered in codex.config: %+v", joined)
	}

	// Finish the phone turn -> releases again via thread/unsubscribe -> unloads to offline history.
	srv.completeTurn(tid, "turn-phone-1")
	n.until("second unsubscribe after phone turn completes", func() bool {
		return srv.unsubCount(tid) >= 2
	})
	n.untilRow("unloaded exited thread becomes offline history without workspace", tid, func(row proto.Session) bool {
		return row.SourceKind == "codex_history" && row.Status == proto.StatusOffline && row.SpaceID == ""
	})
}

func TestCodexExitReleaseUnansweredUnsubscribeTimesOutAndRetries(t *testing.T) {
	const tid = "01900000-0000-7000-8000-000000000012"
	n := startNode(t, nil)
	workDir := filepath.Join(t.TempDir(), "beta-work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeRolloutFixture(t, n.codexHome, tid, workDir, time.Now().Add(-time.Minute))

	h := listenMultiHerdr(n)
	workspaces := []map[string]any{{"workspace_id": "w1", "label": "Beta", "number": 1, "cwd": workDir}}
	tabs := []map[string]any{{"tab_id": "w1:t1", "workspace_id": "w1", "label": "codex", "number": 1}}
	liveAgent := map[string]any{
		"agent": "codex", "agent_status": proto.StatusIdle, "pane_id": "w1:p1", "tab_id": "w1:t1",
		"workspace_id": "w1", "cwd": workDir, "agent_session": map[string]any{"kind": "id", "value": tid},
	}
	h.setSnapshot(workspaces, tabs, []map[string]any{liveAgent}, []map[string]any{liveAgent})

	srv := startMultiAppServer(n, &multiCodexThread{id: tid, name: "beta thread", cwd: workDir})
	hold := make(chan struct{})
	srv.unsubHoldOnce = hold
	t.Cleanup(func() { close(hold) })
	n.node.CodexExits().SetTiming(200*time.Millisecond, 250*time.Millisecond, 2*time.Second, 3*time.Second)
	configureWithJoined(n, map[string]string{tid: "daemon"}, srv.as("daemon"))

	n.untilRow("pane live and joined", tid, func(row proto.Session) bool {
		return row.PaneID == "w1:p1" && row.CodexRoute == "app_server"
	})

	// Exit Codex from pane. First unsubscribe stays unanswered until its bounded timeout expires,
	// marking local subscription uncertain (joined=false) and keeping the thread offline without hanging.
	h.setSnapshot(workspaces, tabs, []map[string]any{{"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "cwd": workDir}}, nil)
	n.until("first unanswered unsubscribe sent", func() bool {
		return srv.unsubCount(tid) >= 1
	})
	n.untilRow("exited thread detached and listed offline after unsubscribe timeout", tid, func(row proto.Session) bool {
		return row.SourceKind == "codex_app_server" && row.Status == proto.StatusOffline && !row.Attached && row.SpaceID == ""
	})

	// Phone sends a message AFTER the first unsubscribe timed out and BEFORE the retry fires:
	// uncertain joined=false MUST force a fresh thread/resume before turn/start!
	resumesAfterTimeout := srv.resumeCount(tid)
	n.must("session.send", map[string]any{"session_id": tid, "text": "recover after timeout", "client_msg_id": "c-msg-timeout-1"})
	n.until("phone send after unsubscribe timeout re-runs thread/resume", func() bool {
		return srv.resumeCount(tid) > resumesAfterTimeout && srv.turnStartCount(tid) >= 1
	})
	srv.completeTurn(tid, "turn-phone-1")
	n.until("retry unsubscribe succeeds after post-timeout phone turn completes", func() bool {
		return srv.unsubCount(tid) >= 2
	})
	n.untilRow("detached after retry unsubscribe", tid, func(row proto.Session) bool {
		return row.SourceKind == "codex_app_server" && row.Status == proto.StatusOffline && !row.Attached
	})
}

func TestCodexExitReleaseReconnectDuringGraceExpiry(t *testing.T) {
	const tid = "01900000-0000-7000-8000-000000000013"
	n := startNode(t, nil)
	workDir := filepath.Join(t.TempDir(), "gamma-work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeRolloutFixture(t, n.codexHome, tid, workDir, time.Now().Add(-time.Minute))

	h := listenMultiHerdr(n)
	workspaces := []map[string]any{{"workspace_id": "w1", "label": "Gamma", "number": 1, "cwd": workDir}}
	tabs := []map[string]any{{"tab_id": "w1:t1", "workspace_id": "w1", "label": "codex", "number": 1}}
	liveAgent := map[string]any{
		"agent": "codex", "agent_status": proto.StatusIdle, "pane_id": "w1:p1", "tab_id": "w1:t1",
		"workspace_id": "w1", "cwd": workDir, "agent_session": map[string]any{"kind": "id", "value": tid},
	}
	h.setSnapshot(workspaces, tabs, []map[string]any{liveAgent}, []map[string]any{liveAgent})

	srv := startMultiAppServer(n, &multiCodexThread{id: tid, name: "gamma thread", cwd: workDir})
	n.node.CodexExits().SetTiming(300*time.Millisecond, 500*time.Millisecond, 150*time.Millisecond, time.Second)
	configureWithJoined(n, map[string]string{tid: "daemon"}, srv.as("daemon"))

	n.untilRow("pane live and joined", tid, func(row proto.Session) bool {
		return row.PaneID == "w1:p1" && row.CodexRoute == "app_server"
	})
	resumesBeforeDisconnect := srv.resumeCount(tid)

	// Disconnect app-server and temporarily refuse reconnects so the server is
	// reconnecting at the single grace-expiry tick.
	srv.setRefuseConn(true)
	srv.closeSocket()
	h.setSnapshot(workspaces, tabs, []map[string]any{{"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "cwd": workDir}}, nil)

	// Wait until grace expires while disconnected: remembered join MUST already be forgotten
	// AND exit tracking MUST be retained (not dropped!).
	n.until("remembered join forgotten while server reconnecting", func() bool {
		joined, ok := lastReportedCodexJoined(n)
		return ok && joined[tid] == "" && n.node.CodexExits().IsExited(tid)
	})

	// Allow reconnect again with thread still loaded on daemon: must NOT call
	// thread/resume again, and MUST run thread/unsubscribe once reconnected!
	srv.setRefuseConn(false)
	n.until("thread/unsubscribe runs after reconnect", func() bool {
		return srv.unsubCount(tid) >= 1
	})
	if got := srv.resumeCount(tid); got != resumesBeforeDisconnect {
		t.Fatalf("reconnected app-server resubscribed exited thread: resumes %d -> %d", resumesBeforeDisconnect, got)
	}
	n.untilRow("still-loaded thread listed offline without workspace after reconnect", tid, func(row proto.Session) bool {
		return row.SourceKind == "codex_app_server" && row.Status == proto.StatusOffline && !row.Attached && row.SpaceID == ""
	})
}

func TestCodexQuickRestartInSameHerdrCorePaneDoesNotInheritClosedThread(t *testing.T) {
	const oldID = "01900000-0000-7000-8000-000000000014"
	n := startNode(t, nil)
	n.engine = proto.EngineHerdrCore
	workDir := filepath.Join(t.TempDir(), "delta-work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeRolloutFixture(t, n.codexHome, oldID, workDir, time.Now().Add(-time.Minute))
	// Populate session_index.jsonl so a stale pane title alone WOULD match oldID unless isolated on restart.
	indexLine := `{"id":"` + oldID + `","thread_name":"Delta Old Conversation"}` + "\n"
	if err := os.WriteFile(filepath.Join(n.codexHome, "session_index.jsonl"), []byte(indexLine), 0o600); err != nil {
		t.Fatal(err)
	}

	var termMu sync.Mutex
	curTerm := herdrcore.Terminal{
		Address: "t1", Argv: []string{"zsh"}, Cwd: workDir, State: "live", Pid: 41000, Cols: 120, Rows: 40,
		Title:  "Delta Old Conversation | delta-work",
		Status: &herdrcore.Status{App: "codex", State: "idle"},
		Foreground: &herdrcore.Foreground{
			Pid: 41001, Name: "codex", Argv: []string{"codex", "resume", oldID}, Cwd: workDir,
		},
	}
	var servedRestart atomic.Bool
	listenQuestionCore(t, filepath.Join(filepath.Dir(n.codexHome), "hc.sock"), func(method string, _ map[string]any) (any, string) {
		termMu.Lock()
		term := curTerm
		termMu.Unlock()
		switch method {
		case "terminal.list":
			if term.Foreground != nil && term.Foreground.Pid == 42002 {
				servedRestart.Store(true)
			}
			return map[string]any{"terminals": []herdrcore.Terminal{term}}, ""
		case "terminal.get":
			return term, ""
		}
		return map[string]any{}, ""
	})

	srv := startMultiAppServer(n, &multiCodexThread{id: oldID, name: "Delta Old Conversation", cwd: workDir})
	n.node.CodexExits().SetTiming(300*time.Millisecond, 500*time.Millisecond, 150*time.Millisecond, time.Second)
	configureWithJoined(n, map[string]string{oldID: "daemon"}, srv.as("daemon"))

	const corePane = "herdr-core:t1"
	n.untilRow("old thread live in herdr-core:t1", oldID, func(row proto.Session) bool {
		return row.PaneID == corePane && row.CodexRoute == "app_server"
	})

	// Inspect EVERY emitted sessions.changed frame after herdr-core serves the restarted PID
	// to guarantee zero intermediate snapshots leak oldID on herdr-core:t1.
	var leakMu sync.Mutex
	var leaked []proto.Session
	var sawPostRestartFrame atomic.Bool
	n.mu.Lock()
	n.heard = func(name, params string) {
		if name != "sessions.changed" || !servedRestart.Load() {
			return
		}
		var body struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if json.Unmarshal([]byte(params), &body) == nil {
			sawPostRestartFrame.Store(true)
			for _, r := range body.Sessions {
				if r.SessionID == oldID && r.PaneID == corePane {
					leakMu.Lock()
					leaked = append(leaked, r)
					leakMu.Unlock()
				}
			}
		}
	}
	n.mu.Unlock()

	// Codex quickly restarts in the SAME herdr-core pane with a NEW foreground PID,
	// no resume ID, AND deliberately retaining the old pane Title to prove title isolation.
	termMu.Lock()
	curTerm.Foreground = &herdrcore.Foreground{
		Pid: 42002, Name: "codex", Argv: []string{"codex"}, Cwd: workDir,
	}
	termMu.Unlock()

	var listRes struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := n.hub.Call(n.ctx, "sessions.list", map[string]any{}, &listRes); err != nil {
		t.Fatal(err)
	}
	for _, row := range listRes.Sessions {
		if row.SessionID == oldID && row.PaneID == corePane {
			t.Fatalf("immediate sessions.list after quick restart leaked old session on %s: %+v", corePane, row)
		}
	}

	n.until("old thread unsubscribed after quick restart in same herdr-core pane", func() bool {
		return srv.unsubCount(oldID) >= 1
	})
	n.until("herdr-core:t1 shows waiting row while oldID is offline and unplaced", func() bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		oldRow, ok := n.rows[oldID]
		if !ok || oldRow.PaneID != "" || oldRow.Status != proto.StatusOffline || oldRow.SpaceID != "" {
			return false
		}
		for _, r := range n.rows {
			if r.PaneID == corePane && r.AwaitingFirstMessage && r.SessionID != oldID {
				return true
			}
		}
		return false
	})
	// Drive subsequent scans and wait ticks while the terminal title STILL carries the old thread name:
	// the persisted process-generation excludedID and manual wait Excluded() MUST prevent scan #2+ or
	// wait promotion from ever reclaiming oldID.
	recheckTimer := time.NewTimer(250 * time.Millisecond)
	defer recheckTimer.Stop()
	<-recheckTimer.C
	for range 2 {
		if err := n.hub.Call(n.ctx, "sessions.list", map[string]any{}, &listRes); err != nil {
			t.Fatal(err)
		}
		foundWait := false
		for _, row := range listRes.Sessions {
			if row.SessionID == oldID && (row.PaneID == corePane || row.Status != proto.StatusOffline || row.SpaceID != "") {
				t.Fatalf("subsequent scan after quick restart reclaimed or placed old session: %+v", row)
			}
			if row.PaneID == corePane && row.AwaitingFirstMessage && row.SessionID != oldID {
				foundWait = true
			}
		}
		if !foundWait {
			t.Fatalf("subsequent scan after quick restart lost fresh waiting row on %s", corePane)
		}
	}
	if !sawPostRestartFrame.Load() {
		t.Fatal("expected at least one post-restart sessions.changed frame")
	}
	leakMu.Lock()
	gotLeaks := slices.Clone(leaked)
	leakMu.Unlock()
	if len(gotLeaks) > 0 {
		t.Fatalf("sessions.changed leaked old session on %s after quick restart: %+v", corePane, gotLeaks)
	}
}

func TestCodexExitReleaseReconnectReadFailureRetainsTracking(t *testing.T) {
	const tid = "01900000-0000-7000-8000-000000000015"
	n := startNode(t, nil)
	workDir := filepath.Join(t.TempDir(), "epsilon-work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeRolloutFixture(t, n.codexHome, tid, workDir, time.Now().Add(-time.Minute))

	h := listenMultiHerdr(n)
	workspaces := []map[string]any{{"workspace_id": "w1", "label": "Epsilon", "number": 1, "cwd": workDir}}
	tabs := []map[string]any{{"tab_id": "w1:t1", "workspace_id": "w1", "label": "codex", "number": 1}}
	liveAgent := map[string]any{
		"agent": "codex", "agent_status": proto.StatusIdle, "pane_id": "w1:p1", "tab_id": "w1:t1",
		"workspace_id": "w1", "cwd": workDir, "agent_session": map[string]any{"kind": "id", "value": tid},
	}
	h.setSnapshot(workspaces, tabs, []map[string]any{liveAgent}, []map[string]any{liveAgent})

	srv := startMultiAppServer(n, &multiCodexThread{id: tid, name: "epsilon thread", cwd: workDir})
	n.node.CodexExits().SetTiming(300*time.Millisecond, 500*time.Millisecond, 150*time.Millisecond, time.Second)
	configureWithJoined(n, map[string]string{tid: "daemon"}, srv.as("daemon"))

	n.untilRow("pane live and joined", tid, func(row proto.Session) bool {
		return row.PaneID == "w1:p1" && row.CodexRoute == "app_server"
	})

	// Disconnect app-server, exit pane, and configure the first reconnect thread/read to fail
	// while thread/loaded/list still includes tid (P1-1).
	srv.mu.Lock()
	srv.refuseConn = true
	srv.failReadCount = map[string]int{tid: 1}
	srv.mu.Unlock()
	srv.closeSocket()
	h.setSnapshot(workspaces, tabs, []map[string]any{{"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "cwd": workDir}}, nil)

	n.until("grace expires while disconnected", func() bool {
		return n.node.CodexExits().IsExited(tid)
	})

	// Reconnect: first refresh gets tid in thread/loaded/list, thread/read fails -> MUST keep tracking!
	srv.setRefuseConn(false)
	n.until("first post-reconnect thread/read failed", func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return srv.readFails >= 1
	})
	if !n.node.CodexExits().IsExited(tid) || !n.node.CodexExits().Tracked(tid) {
		t.Fatal("P1-1: first-round thread/read failure after reconnect dropped exit tracking")
	}
	// On the next refresh, thread/read succeeds and thread/unsubscribe MUST run!
	n.until("thread/unsubscribe runs after subsequent thread/read succeeds", func() bool {
		return srv.unsubCount(tid) >= 1
	})
}

func TestCodexExitReleaseDismissesStaleApprovalCardAndUnsubscribes(t *testing.T) {
	const tid = "01900000-0000-7000-8000-000000000016"
	n := startNode(t, nil)
	workDir := filepath.Join(t.TempDir(), "zeta-work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeRolloutFixture(t, n.codexHome, tid, workDir, time.Now().Add(-time.Minute))

	h := listenMultiHerdr(n)
	workspaces := []map[string]any{{"workspace_id": "w1", "label": "Zeta", "number": 1, "cwd": workDir}}
	tabs := []map[string]any{{"tab_id": "w1:t1", "workspace_id": "w1", "label": "codex", "number": 1}}
	liveAgent := map[string]any{
		"agent": "codex", "agent_status": proto.StatusIdle, "pane_id": "w1:p1", "tab_id": "w1:t1",
		"workspace_id": "w1", "cwd": workDir, "agent_session": map[string]any{"kind": "id", "value": tid},
	}
	h.setSnapshot(workspaces, tabs, []map[string]any{liveAgent}, []map[string]any{liveAgent})

	srv := startMultiAppServer(n, &multiCodexThread{id: tid, name: "zeta thread", cwd: workDir})
	n.node.CodexExits().SetTiming(300*time.Millisecond, 500*time.Millisecond, 150*time.Millisecond, time.Second)
	configureWithJoined(n, map[string]string{tid: "daemon"}, srv.as("daemon"))

	n.untilRow("pane live and joined", tid, func(row proto.Session) bool {
		return row.PaneID == "w1:p1" && row.CodexRoute == "app_server"
	})

	// Hold interaction.create pending (simulating an unanswered approval card on the phone)
	// until the test completes, using the synchronized request hook (no data race on OnRequest).
	askArrived := make(chan struct{}, 1)
	unblockAsk := make(chan struct{})
	t.Cleanup(func() { close(unblockAsk) })
	n.setOnRequest(func(ctx context.Context, method string, _ json.RawMessage) (any, bool, error) {
		if method != "interaction.create" {
			return nil, false, nil
		}
		select {
		case askArrived <- struct{}{}:
		default:
		}
		select {
		case <-unblockAsk:
		case <-ctx.Done():
		}
		return nil, true, context.Canceled
	})

	// Push a stale approval card (sets StatusBlocked via c.asks while turn is empty).
	srv.push(map[string]any{
		"id":     901,
		"method": "item/commandExecution/requestApproval",
		"params": map[string]any{"threadId": tid, "itemId": "call-stale-1", "command": "echo hi", "cwd": workDir},
	})
	select {
	case <-askArrived:
	case <-time.After(5 * time.Second):
		t.Fatal("stale approval card did not reach interaction.create")
	}

	// Exit Codex from pane: stale card MUST be dismissed (no deadlock!) and thread/unsubscribe MUST run (P1-4).
	h.setSnapshot(workspaces, tabs, []map[string]any{{"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "cwd": workDir}}, nil)
	n.until("stale approval card dismissed and thread unsubscribed", func() bool {
		return len(n.events("interaction.dismiss")) >= 1 && srv.unsubCount(tid) >= 1
	})
	n.untilRow("exited thread listed offline after stale card dismissal", tid, func(row proto.Session) bool {
		return row.SourceKind == "codex_app_server" && row.Status == proto.StatusOffline && !row.Attached && row.SpaceID == ""
	})
}

func TestCodexExitReleasePhonePlanSurvivesTurnCompletedAndReleasesOnSettle(t *testing.T) {
	const tid = "01900000-0000-7000-8000-000000000021"
	n := startNode(t, nil)
	workDir := filepath.Join(t.TempDir(), "plan-work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeRolloutFixture(t, n.codexHome, tid, workDir, time.Now().Add(-time.Minute))

	h := listenMultiHerdr(n)
	workspaces := []map[string]any{{"workspace_id": "w1", "label": "Plan", "number": 1, "cwd": workDir}}
	tabs := []map[string]any{{"tab_id": "w1:t1", "workspace_id": "w1", "label": "codex", "number": 1}}
	liveAgent := map[string]any{
		"agent": "codex", "agent_status": proto.StatusIdle, "pane_id": "w1:p1", "tab_id": "w1:t1",
		"workspace_id": "w1", "cwd": workDir, "agent_session": map[string]any{"kind": "id", "value": tid},
	}
	h.setSnapshot(workspaces, tabs, []map[string]any{liveAgent}, []map[string]any{liveAgent})

	srv := startMultiAppServer(n, &multiCodexThread{id: tid, name: "plan thread", cwd: workDir})
	n.node.CodexExits().SetTiming(200*time.Millisecond, 500*time.Millisecond, 100*time.Millisecond, 500*time.Millisecond)
	configureWithJoined(n, map[string]string{tid: "daemon"}, srv.as("daemon"))

	n.untilRow("pane live and joined", tid, func(row proto.Session) bool {
		return row.PaneID == "w1:p1" && row.CodexRoute == "app_server"
	})

	// Exit Codex from pane and wait for initial background release.
	h.setSnapshot(workspaces, tabs, []map[string]any{{"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "cwd": workDir}}, nil)
	n.until("initial unsubscribe after pane exit", func() bool {
		return srv.unsubCount(tid) >= 1
	})

	// Intercept the phone turn's confirmPlan interaction and keep it open until we explicitly settle it.
	planArrived := make(chan struct{}, 1)
	settlePlan := make(chan struct{})
	var settleOnce sync.Once
	t.Cleanup(func() { settleOnce.Do(func() { close(settlePlan) }) })
	n.setOnRequest(func(ctx context.Context, method string, params json.RawMessage) (any, bool, error) {
		if method != "interaction.create" {
			return nil, false, nil
		}
		var body struct {
			Kind        string `json:"kind"`
			Interaction struct {
				Kind string `json:"kind"`
			} `json:"interaction"`
		}
		if json.Unmarshal(params, &body) == nil && (body.Kind == string(proto.IxPlan) || body.Interaction.Kind == string(proto.IxPlan)) {
			select {
			case planArrived <- struct{}{}:
			default:
			}
			select {
			case <-settlePlan:
				return map[string]any{"cancel": true}, true, nil
			case <-ctx.Done():
				return nil, true, ctx.Err()
			}
		}
		return nil, false, nil
	})

	// Phone sends a message on the exited thread; the turn emits a completed plan item and completes.
	n.must("session.send", map[string]any{"session_id": tid, "text": "draft a plan", "client_msg_id": "c-plan-1"})
	n.until("phone turn started", func() bool {
		return srv.turnStartCount(tid) >= 1
	})
	srv.push(map[string]any{
		"method": "item/completed",
		"params": map[string]any{
			"threadId": tid,
			"turnId":   "turn-phone-1",
			"item":     map[string]any{"type": "plan", "id": "plan-item-1", "text": "# Plan\n1. Ship safely"},
		},
	})
	srv.completeTurn(tid, "turn-phone-1")

	select {
	case <-planArrived:
	case <-time.After(5 * time.Second):
		t.Fatal("phone plan confirmation card did not reach interaction.create")
	}

	// Wait across the exit-release retry window while the phone plan card is still pending:
	// exit cleanup MUST NOT dismiss the phone plan or unsubscribe the thread prematurely.
	// Drain any earlier unsubscribe notifications first, then select on srv.unsubCh vs a bounded timer.
	for len(srv.unsubCh) > 0 {
		<-srv.unsubCh
	}
	holdTimer := time.NewTimer(350 * time.Millisecond)
	defer holdTimer.Stop()
	select {
	case <-srv.unsubCh:
		t.Fatal("thread unsubscribed while post-exit phone plan was still pending")
	case <-holdTimer.C:
	}
	n.must("sessions.list", map[string]any{})
	if dismissed := len(n.events("interaction.dismiss")); dismissed != 0 {
		t.Fatalf("pending post-exit phone plan was dismissed prematurely (%d dismiss events)", dismissed)
	}
	if got := srv.unsubCount(tid); got != 1 {
		t.Fatalf("thread unsubscribed while post-exit phone plan was still pending: unsubCount=%d, want 1", got)
	}

	// Once the user settles/cancels the plan confirmation card, background release MUST run.
	settleOnce.Do(func() { close(settlePlan) })
	n.until("thread unsubscribes once phone plan settles", func() bool {
		return srv.unsubCount(tid) >= 2
	})
}

func TestCodexExitReleaseExitedParentSubagentRejectsExplicitAttachAndSend(t *testing.T) {
	const (
		rootID  = "01900000-0000-7000-8000-000000000031"
		childID = "01900000-0000-7000-8000-000000000032"
	)
	n := startNode(t, nil)
	workDir := filepath.Join(t.TempDir(), "subagent-work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeRolloutFixture(t, n.codexHome, rootID, workDir, time.Now().Add(-time.Minute))
	writeRolloutFixture(t, n.codexHome, childID, workDir, time.Now().Add(-time.Minute))

	h := listenMultiHerdr(n)
	workspaces := []map[string]any{{"workspace_id": "w1", "label": "Sub", "number": 1, "cwd": workDir}}
	tabs := []map[string]any{
		{"tab_id": "w1:t1", "workspace_id": "w1", "label": "root", "number": 1},
		{"tab_id": "w1:t2", "workspace_id": "w1", "label": "child", "number": 2},
	}
	rootAgent := map[string]any{
		"agent": "codex", "agent_status": proto.StatusIdle, "pane_id": "w1:p1", "tab_id": "w1:t1",
		"workspace_id": "w1", "cwd": workDir, "agent_session": map[string]any{"kind": "id", "value": rootID},
	}
	childAgent := map[string]any{
		"agent": "codex", "agent_status": proto.StatusIdle, "pane_id": "w1:p2", "tab_id": "w1:t2",
		"workspace_id": "w1", "cwd": workDir, "agent_session": map[string]any{"kind": "id", "value": childID},
	}
	h.setSnapshot(workspaces, tabs, []map[string]any{rootAgent, childAgent}, []map[string]any{rootAgent, childAgent})

	srv := startMultiAppServer(n,
		&multiCodexThread{id: rootID, name: "parent root", cwd: workDir},
		&multiCodexThread{id: childID, name: "delegated child", cwd: workDir, parent: rootID},
	)
	n.node.CodexExits().SetTiming(200*time.Millisecond, 500*time.Millisecond, 150*time.Millisecond, time.Second)
	configureWithJoined(n, map[string]string{rootID: "daemon"}, srv.as("daemon"))

	n.untilRow("root live on w1:p1", rootID, func(row proto.Session) bool {
		return row.PaneID == "w1:p1" && row.CodexRoute == "app_server"
	})
	n.untilRow("child live on w1:p2", childID, func(row proto.Session) bool {
		return row.PaneID == "w1:p2" && row.CodexRoute == "app_server"
	})

	// Exit both panes and wait for exit grace + unsubscribe.
	h.setSnapshot(workspaces, tabs, []map[string]any{
		{"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "cwd": workDir},
		{"pane_id": "w1:p2", "tab_id": "w1:t2", "workspace_id": "w1", "cwd": workDir},
	}, nil)
	n.until("both root and child exited and unsubscribed", func() bool {
		return n.node.CodexExits().IsExited(rootID) && n.node.CodexExits().IsExited(childID) &&
			srv.unsubCount(rootID) >= 1 && srv.unsubCount(childID) >= 1
	})

	// Explicit session.attach and session.send on an exited parent-owned subagent MUST STILL be refused,
	// even though IsExited downgraded remember to false.
	var attachOut any
	if err := n.hub.Call(n.ctx, "session.attach", map[string]any{"session_id": childID}, &attachOut); err == nil {
		t.Fatal("explicit session.attach succeeded on exited parent-owned subagent")
	}
	var sendOut any
	if err := n.hub.Call(n.ctx, "session.send", map[string]any{"session_id": childID, "text": "must refuse", "client_msg_id": "c-child-1"}, &sendOut); err == nil {
		t.Fatal("explicit session.send succeeded on exited parent-owned subagent")
	}
	if got := srv.turnStartCount(childID); got != 0 {
		t.Fatalf("refused subagent send still started turn: %d", got)
	}

	// Normal exited root thread still transiently joins and accepts phone send.
	n.must("session.send", map[string]any{"session_id": rootID, "text": "root ok", "client_msg_id": "c-root-1"})
	n.until("exited root accepted transient phone send", func() bool {
		return srv.turnStartCount(rootID) >= 1
	})
	srv.completeTurn(rootID, "turn-phone-1")
	n.until("exited root released again once idle", func() bool {
		return srv.unsubCount(rootID) >= 2
	})
}

func TestCodexExitReleaseConcurrentRefreshNoDeadlock(t *testing.T) {
	const (
		t1 = "01900000-0000-7000-8000-000000000017"
		t2 = "01900000-0000-7000-8000-000000000018"
	)
	n := startNode(t, nil)
	workDir := filepath.Join(t.TempDir(), "eta-work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeRolloutFixture(t, n.codexHome, t1, workDir, time.Now().Add(-time.Minute))
	writeRolloutFixture(t, n.codexHome, t2, workDir, time.Now().Add(-time.Minute))

	h := listenMultiHerdr(n)
	workspaces := []map[string]any{{"workspace_id": "w1", "label": "Eta", "number": 1, "cwd": workDir}}
	tabs := []map[string]any{{"tab_id": "w1:t1", "workspace_id": "w1", "label": "codex", "number": 1}}
	liveAgent := map[string]any{
		"agent": "codex", "agent_status": proto.StatusIdle, "pane_id": "w1:p1", "tab_id": "w1:t1",
		"workspace_id": "w1", "cwd": workDir, "agent_session": map[string]any{"kind": "id", "value": t1},
	}
	h.setSnapshot(workspaces, tabs, []map[string]any{liveAgent}, []map[string]any{liveAgent})

	srv := startMultiAppServer(n,
		&multiCodexThread{id: t1, name: "eta 1", cwd: workDir},
		&multiCodexThread{id: t2, name: "eta 2", cwd: workDir},
	)
	n.node.CodexExits().SetTiming(150*time.Millisecond, 500*time.Millisecond, 100*time.Millisecond, time.Second)
	configureWithJoined(n, map[string]string{t1: "daemon"}, srv.as("daemon"))

	n.untilRow("t1 live and joined", t1, func(row proto.Session) bool {
		return row.PaneID == "w1:p1" && row.CodexRoute == "app_server"
	})

	// Exit t1 while deterministically intersecting daemon refresh (thread/read barrier -> registerCodex)
	// with node session lists and exit-release probing (codexReleaseTarget) to prove zero ABBA deadlock.
	readHit := make(chan struct{}, 1)
	readRelease := make(chan struct{})
	srv.mu.Lock()
	srv.readBarrierID = t2
	srv.readHitCh = readHit
	srv.readReleaseCh = readRelease
	srv.mu.Unlock()
	t.Cleanup(func() {
		select {
		case <-readRelease:
		default:
			close(readRelease)
		}
	})

	h.setSnapshot(workspaces, tabs, []map[string]any{{"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "cwd": workDir}}, nil)
	srv.push(map[string]any{"method": "thread/reverted", "params": map[string]any{"threadId": t2}})
	select {
	case <-readHit:
	case <-time.After(5 * time.Second):
		t.Fatal("deterministic refresh barrier did not hit thread/read for t2")
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		close(readRelease)
		for range 8 {
			srv.push(map[string]any{"method": "thread/reverted", "params": map[string]any{"threadId": t2}})
			select {
			case <-done:
				return
			default:
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range 12 {
			n.must("sessions.list", map[string]any{})
			select {
			case <-done:
				return
			default:
			}
		}
	}()
	n.until("t1 unsubscribed cleanly without ABBA deadlock", func() bool {
		return srv.unsubCount(t1) >= 1
	})
	close(done)
	wg.Wait()
}

func TestCodexNewPaneRefusesOlderRolloutEvenAfterMtimeBump(t *testing.T) {
	const (
		oldID   = "01900000-0000-7000-8000-000000000019"
		freshID = "01900000-0000-7000-8000-000000000020"
	)
	n := startNode(t, nil)
	workDir := filepath.Join(t.TempDir(), "theta-work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldPath := writeRolloutFixture(t, n.codexHome, oldID, workDir, time.Now().Add(-5*time.Minute))

	h := listenMultiHerdr(n)
	workspaces := []map[string]any{{"workspace_id": "w1", "label": "Theta", "number": 1, "cwd": workDir}}
	tabs := []map[string]any{{"tab_id": "w1:t1", "workspace_id": "w1", "label": "shell", "number": 1}}
	h.setSnapshot(workspaces, tabs, []map[string]any{{"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "cwd": workDir}}, nil)
	n.configure()

	// A new unnamed Codex pane appears AFTER node startup.
	newCodex := map[string]any{
		"agent": "codex", "agent_status": proto.StatusIdle, "pane_id": "w1:p1", "tab_id": "w1:t1",
		"workspace_id": "w1", "cwd": workDir, "foreground_pid": 51001,
	}
	h.setSnapshot(workspaces, tabs, []map[string]any{newCodex}, []map[string]any{newCodex})

	// Bump the older rollout's mtime AFTER the new pane appeared (while its session_meta.timestamp stays old):
	// the new pane MUST NOT claim oldID (P1-9), it must stay on its own waiting row.
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(oldPath, future, future); err != nil {
		t.Fatal(err)
	}
	n.until("new pane gets waiting row and does not take older rollout after mtime bump", func() bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		if oldRow, ok := n.rows[oldID]; ok && oldRow.PaneID == "w1:p1" {
			return false
		}
		for _, r := range n.rows {
			if r.PaneID == "w1:p1" && r.AwaitingFirstMessage && r.SessionID != oldID {
				return true
			}
		}
		return false
	})
	_ = freshID
}
