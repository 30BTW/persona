package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	devicestate "github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/proto"
)

type releaseScopeDevices struct {
	assistant.Devices
	mu       sync.Mutex
	hub      assistant.Hub
	aliases  map[string]string
	sessions map[[2]string]proto.Session
}

func (d *releaseScopeDevices) Canonical(id string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if c, ok := d.aliases[id]; ok {
		return c
	}
	return id
}

func (d *releaseScopeDevices) Has(id string) bool {
	return d.Canonical(id) == "server"
}
func (d *releaseScopeDevices) ConnectedNodeIDs() []string { return []string{"server"} }
func (d *releaseScopeDevices) List() []devicestate.Summary {
	return []devicestate.Summary{{ID: "server", Name: "server", Online: true, Reachable: true}}
}
func (d *releaseScopeDevices) Summary(id string) (devicestate.Summary, bool) {
	if d.Canonical(id) == "server" {
		return devicestate.Summary{ID: "server", Name: "server", Online: true, Reachable: true}, true
	}
	return devicestate.Summary{}, false
}
func (d *releaseScopeDevices) Shown(string) (devicestate.Shown, bool) {
	return devicestate.Shown{}, false
}
func (d *releaseScopeDevices) Sessions(id string) ([]proto.Session, bool) {
	if d.Canonical(id) != "server" {
		return nil, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]proto.Session, 0, len(d.sessions))
	for _, s := range d.sessions {
		out = append(out, s)
	}
	return out, true
}
func (d *releaseScopeDevices) AppendSessions(dst []proto.Session, id string) ([]proto.Session, bool) {
	list, ok := d.Sessions(id)
	if !ok {
		return dst, false
	}
	return append(dst, list...), true
}
func (d *releaseScopeDevices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	list, ok := d.Sessions(id)
	if !ok {
		return nil, false
	}
	var out []proto.Session
	for i := range list {
		if keep(&list[i]) {
			out = append(out, list[i])
		}
	}
	return out, true
}
func (d *releaseScopeDevices) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	if d.hub == nil {
		return nil, assistant.ErrNoDevice
	}
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: d.Canonical(id), Method: method, Params: params})
}
func (d *releaseScopeDevices) Notify(devicewire.NodeEvent)                          {}
func (d *releaseScopeDevices) Watched(string, string) bool                          { return false }
func (d *releaseScopeDevices) ConnectedAt(string) time.Time                         { return time.Time{} }
func (d *releaseScopeDevices) SetKeep(map[string][]string)                          {}
func (d *releaseScopeDevices) SetAttention(link.Attention)                          {}
func (d *releaseScopeDevices) Follow(context.Context, string, string, bool) error   { return nil }
func (d *releaseScopeDevices) LinkRang(context.Context, string, time.Duration) bool { return false }
func (d *releaseScopeDevices) MachineResources(string) (*proto.Machine, *proto.MetricSample, *bool) {
	return nil, nil, nil
}
func (d *releaseScopeDevices) Usage() assistantwire.UsageSummary { return assistantwire.UsageSummary{} }
func (d *releaseScopeDevices) CapacitySnapshot(context.Context) proto.CapacitySnapshot {
	return proto.CapacitySnapshot{}
}
func (d *releaseScopeDevices) UsageAccounts(context.Context) []proto.UsageAccount { return nil }
func (d *releaseScopeDevices) UsageGatewayAccounts() proto.GatewayAccounts {
	return proto.GatewayAccounts{}
}
func (d *releaseScopeDevices) UsageGatewaySourceForURL(string) (string, bool) { return "", false }
func (d *releaseScopeDevices) GatewayRetryAt(string, string, time.Time) time.Time {
	return time.Time{}
}
func (d *releaseScopeDevices) HeldMessages(string, i18n.Lang) map[string][]proto.UndeliveredMessage {
	return nil
}

func (d *releaseScopeDevices) Session(machine, session string) (proto.Session, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	canon := machine
	if c, ok := d.aliases[machine]; ok {
		canon = c
	}
	if s, ok := d.sessions[[2]string{canon, session}]; ok {
		return s, true
	}
	if s, ok := d.sessions[[2]string{machine, session}]; ok {
		return s, true
	}
	return proto.Session{}, false
}

func (d *releaseScopeDevices) setSession(s proto.Session) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sessions == nil {
		d.sessions = map[[2]string]proto.Session{}
	}
	d.sessions[[2]string{s.MachineID, s.SessionID}] = s
}

type releaseScopeStore struct {
	keptStore
}

func (s releaseScopeStore) TodoRepositories(context.Context, string) (repository.TaskSet, error) {
	return repository.TaskSet{}, nil
}

func (s releaseScopeStore) CreateTodoWithRepositories(context.Context, db.TodoRow, repository.CreateBindings) error {
	return nil
}

func (s releaseScopeStore) SetTodoRepositories(context.Context, string, repository.SetInput) (repository.TaskSet, error) {
	return repository.TaskSet{}, nil
}

func (s releaseScopeStore) SetTodoRepositoryLinks(context.Context, string, string, repository.LinksInput) (repository.TaskSet, error) {
	return repository.TaskSet{}, nil
}

func (s releaseScopeStore) AppendFeed(context.Context, db.FeedRow) error { return nil }

func (s releaseScopeStore) FeedItem(context.Context, string) (*db.FeedRow, error) { return nil, nil }

type releaseScopeWorld struct {
	*scopeWorld
	devs *releaseScopeDevices
}

type releaseScopeHub struct {
	stopHub
	devs *releaseScopeDevices
}

func (h releaseScopeHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistant.DeviceSessionGet {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &p)
		if sess, ok := h.devs.Session(call.Device, p.SessionID); ok {
			return json.Marshal(map[string]any{"session": sess, "ok": true})
		}
		return json.Marshal(map[string]any{"ok": false})
	}
	return h.stopHub.DeviceCall(ctx, call)
}

func newReleaseScopeWorld(t *testing.T, multiAgent bool) *releaseScopeWorld {
	t.Helper()
	w := &scopeWorld{
		stopWorld: &stopWorld{rewoundWorld: newRewoundWorld(t, map[string]string{stopTask: ""})},
		born:      time.Now().UTC(),
	}
	w.fails = map[string]bool{}
	w.agent(stopTask, stopAgent, "")
	if multiAgent {
		w.agent(stopTask, scopeOther, "")
	}
	devs := &releaseScopeDevices{
		aliases: map[string]string{"box-alias": "server"},
	}
	rw := &releaseScopeWorld{scopeWorld: w, devs: devs}
	w.with = func(opts assistant.Options) assistant.Options {
		hub := releaseScopeHub{stopHub: stopHub{failingHub{w.hub, w.off, w.left, w.part}, w.held}, devs: devs}
		devs.hub = hub
		opts.Hub = hub
		opts.Devices = devs
		opts.Store = func() assistant.Store {
			return releaseScopeStore{keptStore: keptStore{failingStore{w.st, w.fails, w.links}}}
		}
		return opts
	}
	return rw
}

func (w *releaseScopeWorld) advance(d time.Duration) {
	w.t.Helper()
	<-time.After(d)
	synctest.Wait()
}

func (w *releaseScopeWorld) setAgentState(machine, session, status, state, turnError string, rev int64) {
	canon := w.devs.Canonical(machine)
	now := time.Now().UTC()
	row := proto.Session{
		SessionID: session,
		MachineID: canon,
		Agent:     "codex",
		Cwd:       "/code/app",
		Status:    status,
		State:     state,
		Rev:       rev,
		TurnError: turnError,
		UpdatedAt: now,
	}
	w.devs.setSession(row)
	w.hub.mu.Lock()
	found := false
	for i := range w.hub.sessions {
		if w.hub.sessions[i].SessionID == session && w.hub.sessions[i].MachineID == canon {
			w.hub.sessions[i] = row
			found = true
			break
		}
	}
	if !found {
		w.hub.sessions = append(w.hub.sessions, row)
	}
	w.hub.mu.Unlock()
}

func (w *releaseScopeWorld) pushSessions(svc *assistant.Service, machine string) {
	w.hub.mu.Lock()
	rows := make([]proto.Session, len(w.hub.sessions))
	copy(rows, w.hub.sessions)
	w.hub.mu.Unlock()
	svc.SessionsChanged(w.t.Context(), assistant.DeviceSessions{MachineID: machine, Sessions: rows})
	w.advance(stopStep)
}

func (w *releaseScopeWorld) reportMidTurn(svc *assistant.Service, machine, session, kind, text string) {
	w.t.Helper()
	w.setAgentState(machine, session, proto.StatusWorking, proto.StateWorking, "", 4)
	w.pushSessions(svc, "server")
	payload := map[string]any{"kind": kind, "text": text}
	if kind == "blocked" {
		payload["phase"] = "waiting"
		payload["wait_state"] = map[string]any{
			"waiting_on": "date",
			"reason":     text,
			"until":      time.Now().UTC().Add(time.Hour),
		}
	}
	args, err := json.Marshal(payload)
	if err != nil {
		w.t.Fatal(err)
	}
	req, err := json.Marshal(map[string]any{
		"name":       "report_to_supervisor",
		"session_id": session,
		"assistant":  false,
		"args":       json.RawMessage(args),
	})
	if err != nil {
		w.t.Fatal(err)
	}
	reply, handled, err := svc.NodeRequest(w.t.Context(), machine, "mcp.call", req)
	if err != nil || !handled {
		w.t.Fatalf("NodeRequest(report_to_supervisor): handled=%v err=%v", handled, err)
	}
	if res, ok := reply.(proto.ToolResult); !ok || res.IsError {
		w.t.Fatalf("report_to_supervisor failed: %+v", reply)
	}
	synctest.Wait()
}

func (w *releaseScopeWorld) pendingReportNotBefore(kind string) (time.Time, bool) {
	w.t.Helper()
	var relay struct {
		SupervisePending map[string]struct {
			Todo      string
			Kind      string
			Report    string
			NotBefore time.Time
		} `json:"supervise_pending"`
	}
	raw := w.st.rawSetting(relaySettingKey)
	if len(raw) == 0 {
		return time.Time{}, false
	}
	if err := json.Unmarshal(raw, &relay); err != nil {
		w.t.Fatalf("unmarshal relay_queue: %v", err)
	}
	for _, entry := range relay.SupervisePending {
		if entry.Todo == stopTask && entry.Kind == "report" && entry.Report == kind {
			return entry.NotBefore, true
		}
	}
	return time.Time{}, false
}

func (w *releaseScopeWorld) seedOwedJudgment(machine, session, turnKey string, work, ended time.Time, check map[string]any) {
	w.t.Helper()
	if session != "" {
		w.hub.mu.Lock()
		w.hub.transcript[session] = stopTurn(turnKey, "Finished step", work, ended)
		w.hub.mu.Unlock()
	}
	w.st.seedSetting(stopTurns, map[string]any{
		"since": work.Add(-time.Hour),
		"turns": map[string]any{
			stopTask: map[string]any{
				"machine": machine,
				"session": session,
				"key":     turnKey,
				"rev":     5,
				"seen":    ended,
				"state":   "done",
				"work":    work,
				"at":      ended,
				"receipt": true,
				"judged": map[string]any{
					"owed":  true,
					"check": check,
					"at":    ended,
					"work":  work,
				},
			},
		},
	})
}

func (w *releaseScopeWorld) seedReplaySignal(turnMachine, turnSession, turnKey string, work, ended time.Time, sig map[string]any) {
	w.t.Helper()
	w.hub.mu.Lock()
	w.hub.transcript[turnSession] = stopTurn(turnKey, "Finished step", work, ended)
	w.hub.mu.Unlock()
	w.st.seedSetting(stopTurns, map[string]any{
		"since": work.Add(-time.Hour),
		"turns": map[string]any{
			stopTask: map[string]any{
				"machine": turnMachine,
				"session": turnSession,
				"key":     turnKey,
				"rev":     5,
				"seen":    ended,
				"state":   "done",
				"work":    work,
				"at":      ended,
				"receipt": true,
				"judged": map[string]any{
					"owed":  false,
					"check": map[string]any{"verdict": "not_done", "reason": sig["detail"]},
					"at":    ended,
					"work":  work,
				},
				"signal": sig,
			},
		},
	})
}
func (w *releaseScopeWorld) startManager() (*assistant.Service, func()) {
	svc := w.manager()
	ctx, cancel := context.WithCancel(w.t.Context())
	done := make(chan struct{})
	go func() { defer close(done); svc.Run(ctx) }()
	synctest.Wait()
	w.pushSessions(svc, "server")
	stop := func() {
		cancel()
		<-done
		svc.Close()
	}
	return svc, stop
}

func TestHeldReportStaysHeldWhenAnotherAgentStops(t *testing.T) {
	cases := []struct {
		name         string
		interrupted  bool
		check        map[string]any
		wantStopText string
	}{
		{
			name:         "interrupted_while_peer_working",
			interrupted:  true,
			wantStopText: "upstream 503 during step",
		},
		{
			name:         "judged_idle",
			check:        map[string]any{"verdict": "not_done", "reason": "worker A stopped short"},
			wantStopText: "worker A stopped short",
		},
		{
			name:         "judged_review",
			check:        map[string]any{"verdict": "done", "reason": "worker A ready for review"},
			wantStopText: "worker A ready for review",
		},
		{
			name:         "judged_unjudged",
			check:        map[string]any{"verdict": "unsure", "reason": "worker A outcome unclear"},
			wantStopText: "worker A outcome unclear",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
				defer restore()

				w := newReleaseScopeWorld(t, true)
				svc, stop := w.startManager()
				defer stop()

				const peerWords = "peer B waiting on schema migration"
				w.reportMidTurn(svc, "server", scopeOther, "blocked", peerWords)

				notBefore, ok := w.pendingReportNotBefore("blocked")
				if !ok || notBefore.IsZero() {
					t.Fatalf("expected peer B blocked report to be held in durable outbox, got ok=%v notBefore=%v", ok, notBefore)
				}

				if tc.interrupted {
					// Peer B remains actively working while worker A's interrupted turn stop is queued.
					stop()
					work := time.Now().UTC().Add(-10 * time.Second)
					ended := time.Now().UTC().Add(time.Second)
					w.setAgentState("server", stopAgent, proto.StatusIdle, proto.StateIdle, tc.wantStopText, 5)
					w.setAgentState("server", scopeOther, proto.StatusWorking, proto.StateWorking, "", 4)
					w.seedReplaySignal("server", stopAgent, "turn-a-cut", work, ended, map[string]any{
						"kind":    "interrupted",
						"key":     "interrupted-a",
						"machine": "server",
						"session": stopAgent,
						"detail":  tc.wantStopText,
					})
					svc, stop = w.startManager()
					defer stop()
				} else {
					// Stop the service, seed worker A's owed judgment, and restart so followJudgment emits the stop.
					stop()
					work := time.Now().UTC().Add(-10 * time.Second)
					ended := time.Now().UTC().Add(time.Second)
					w.setAgentState("server", stopAgent, proto.StatusIdle, proto.StateIdle, "", 5)
					w.setAgentState("server", scopeOther, proto.StatusIdle, proto.StateIdle, "", 5)
					w.seedOwedJudgment("server", stopAgent, "turn-a", work, ended, tc.check)
					svc, stop = w.startManager()
					defer stop()
				}

				// Wait past gather (well before the 2-minute report hold timeout).
				w.advance(stopPass)
				w.pushSessions(svc, "server")

				if got := w.told(tc.wantStopText); got != 1 {
					t.Fatalf("worker A stop told %d times, want 1; sends=%q", got, w.sentSince(0))
				}
				if got := w.told(peerWords); got != 0 {
					t.Fatalf("worker A stop prematurely released peer B's held report: sends=%q", w.sentSince(0))
				}
				afterNotBefore, stillHeld := w.pendingReportNotBefore("blocked")
				if !stillHeld || afterNotBefore.IsZero() {
					t.Fatalf("peer B's held report lost its NotBefore in durable outbox: stillHeld=%v notBefore=%v", stillHeld, afterNotBefore)
				}

				// Timeout fallback: advance past the 2-minute report hold (across restart so background upkeep stays quiet)
				// and verify peer B's report delivers once its hold deadline elapses.
				stop()
				w.advance(2*time.Minute + stopPass)
				svc, stop = w.startManager()
				defer stop()
				w.advance(stopPass)
				if got := w.told(peerWords); got != 1 {
					t.Fatalf("peer B's held report did not deliver after hold timeout fallback (got %d): sends=%q", got, w.sentSince(0))
				}
			})
		})
	}
}

func TestHeldReportsReleaseOnlyForMatchingStoppingAgent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
		defer restore()

		w := newReleaseScopeWorld(t, true)
		svc, stop := w.startManager()

		const wordsA = "agent A needs API key confirmation"
		const wordsB = "agent B blocked on database lock"
		w.reportMidTurn(svc, "server", stopAgent, "question", wordsA)
		w.reportMidTurn(svc, "server", scopeOther, "blocked", wordsB)

		if nbA, okA := w.pendingReportNotBefore("question"); !okA || nbA.IsZero() {
			t.Fatalf("agent A question report not held: ok=%v nb=%v", okA, nbA)
		}
		if nbB, okB := w.pendingReportNotBefore("blocked"); !okB || nbB.IsZero() {
			t.Fatalf("agent B blocked report not held: ok=%v nb=%v", okB, nbB)
		}

		// First: agent A stops. Only agent A's report is released; agent B's report remains held.
		stop()
		workA := time.Now().UTC().Add(-15 * time.Second)
		endedA := time.Now().UTC().Add(-2 * time.Second)
		w.setAgentState("server", stopAgent, proto.StatusIdle, proto.StateIdle, "", 5)
		w.setAgentState("server", scopeOther, proto.StatusIdle, proto.StateIdle, "", 5)
		w.seedOwedJudgment("server", stopAgent, "turn-a", workA, endedA, map[string]any{
			"verdict": "not_done",
			"reason":  "agent A paused for input",
		})
		svc, stop = w.startManager()
		w.advance(stopPass)
		w.pushSessions(svc, "server")

		if gotA := w.told(wordsA); gotA != 1 {
			t.Fatalf("agent A's own report was not released on agent A's stop (got %d): sends=%q", gotA, w.sentSince(0))
		}
		if gotB := w.told(wordsB); gotB != 0 {
			t.Fatalf("agent A's stop prematurely released agent B's report: sends=%q", w.sentSince(0))
		}
		if nbB, okB := w.pendingReportNotBefore("blocked"); !okB || nbB.IsZero() {
			t.Fatalf("agent B's blocked report lost its hold after agent A stopped: ok=%v nb=%v", okB, nbB)
		}

		// Second (well before the 2-minute hold timeout): agent B stops. Agent B's report releases immediately.
		stop()
		workB := time.Now().UTC().Add(-2 * time.Second)
		endedB := time.Now().UTC().Add(time.Second)
		w.setAgentState("server", scopeOther, proto.StatusIdle, proto.StateIdle, "", 6)
		w.seedOwedJudgment("server", scopeOther, "turn-b", workB, endedB, map[string]any{
			"verdict": "not_done",
			"reason":  "agent B stopped on lock",
		})
		svc, stop = w.startManager()
		defer stop()
		w.advance(stopPass)
		w.pushSessions(svc, "server")

		if gotB := w.told(wordsB); gotB != 1 {
			t.Fatalf("agent B's report was not released on agent B's stop (got %d): sends=%q", gotB, w.sentSince(0))
		}
		if gotStopB := w.told("agent B stopped on lock"); gotStopB != 1 {
			t.Fatalf("agent B's stop was not delivered (got %d): sends=%q", gotStopB, w.sentSince(0))
		}
	})
}

func TestUnattributedStopKeepsMultiAgentHeldReportUntilTimeout(t *testing.T) {
	cases := []struct {
		name    string
		machine string
		session string
	}{
		{name: "missing_machine_and_session", machine: "", session: ""},
		{name: "missing_session_only", machine: "server", session: ""},
		{name: "missing_machine_only", machine: "", session: scopeOther},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
				defer restore()

				w := newReleaseScopeWorld(t, true)
				svc, stop := w.startManager()

				const peerWords = "peer B blocked awaiting secret"
				w.reportMidTurn(svc, "server", scopeOther, "blocked", peerWords)
				stop()

				work := time.Now().UTC().Add(-10 * time.Second)
				ended := time.Now().UTC().Add(time.Second)
				w.setAgentState("server", stopAgent, proto.StatusIdle, proto.StateIdle, "", 5)
				w.setAgentState("server", scopeOther, proto.StatusIdle, proto.StateIdle, "", 5)
				w.seedReplaySignal("server", stopAgent, "turn-unknown", work, ended, map[string]any{
					"kind":    "idle",
					"key":     "unattributed-stop-key",
					"machine": tc.machine,
					"session": tc.session,
					"detail":  "unattributed stop arrived",
				})

				svc, stop = w.startManager()
				defer stop()
				w.advance(stopPass)
				w.pushSessions(svc, "server")

				if got := w.told("unattributed stop arrived"); got != 1 {
					t.Fatalf("unattributed stop told %d times, want 1; sends=%q", got, w.sentSince(0))
				}
				if got := w.told(peerWords); got != 0 {
					t.Fatalf("unattributed stop prematurely released held report in multi-agent task: sends=%q", w.sentSince(0))
				}
				if nb, ok := w.pendingReportNotBefore("blocked"); !ok || nb.IsZero() {
					t.Fatalf("held report lost its NotBefore after unattributed stop: ok=%v nb=%v", ok, nb)
				}

				// Original timeout fallback still delivers the held report once reportStopHold elapses.
				stop()
				w.advance(2*time.Minute + stopPass)
				svc, stop = w.startManager()
				defer stop()
				w.advance(stopPass)
				if got := w.told(peerWords); got != 1 {
					t.Fatalf("held report was not delivered by timeout fallback (got %d): sends=%q", got, w.sentSince(0))
				}
			})
		})
	}
}

func TestSingleAgentHeldReportReleasesOnItsStop(t *testing.T) {
	cases := []struct {
		name        string
		reportMach  string
		reportKind  string
		stopMachine string
		stopSession string
		check       map[string]any
		wantJoined  string
	}{
		{
			name:        "matching_source_and_machine_alias",
			reportMach:  "box-alias",
			reportKind:  "question",
			stopMachine: "server",
			stopSession: stopAgent,
			check:       map[string]any{"verdict": "not_done", "reason": "single agent stopped"},
			wantJoined:  "signal=idle+report",
		},
		{
			name:        "matching_judged_review",
			reportMach:  "server",
			reportKind:  "done",
			stopMachine: "server",
			stopSession: stopAgent,
			check:       map[string]any{"verdict": "done", "reason": "single agent finished"},
			wantJoined:  "signal=review+report",
		},
		{
			name:        "unattributed_stop_single_agent_compat",
			reportMach:  "server",
			reportKind:  "blocked",
			stopMachine: "",
			stopSession: "",
			check:       map[string]any{"verdict": "not_done", "reason": "single agent unattributed stop"},
			wantJoined:  "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
				defer restore()

				w := newReleaseScopeWorld(t, false)
				if tc.reportMach != "server" {
					w.links[0].MachineID = tc.reportMach
				}
				svc, stop := w.startManager()

				const words = "single agent mid-turn report"
				w.reportMidTurn(svc, tc.reportMach, stopAgent, tc.reportKind, words)
				if nb, ok := w.pendingReportNotBefore(tc.reportKind); !ok || nb.IsZero() {
					t.Fatalf("single-agent report not held: ok=%v nb=%v", ok, nb)
				}
				stop()

				work := time.Now().UTC().Add(-10 * time.Second)
				ended := time.Now().UTC().Add(time.Second)
				w.setAgentState("server", stopAgent, proto.StatusIdle, proto.StateIdle, "", 5)
				if tc.stopMachine == "" && tc.stopSession == "" {
					w.seedReplaySignal("server", stopAgent, "turn-single", work, ended, map[string]any{
						"kind":   "idle",
						"key":    "single-unattributed-stop",
						"detail": tc.check["reason"],
					})
				} else if tc.reportMach != "server" {
					w.seedReplaySignal("server", stopAgent, "turn-single", work, ended, map[string]any{
						"kind":       "idle",
						"key":        work.Format(time.RFC3339Nano),
						"machine":    tc.stopMachine,
						"session":    tc.stopSession,
						"detail":     tc.check["reason"],
						"unfinished": true,
					})
				} else {
					w.seedOwedJudgment(tc.stopMachine, tc.stopSession, "turn-single", work, ended, tc.check)
				}

				svc, stop = w.startManager()
				defer stop()
				w.advance(stopPass)
				w.pushSessions(svc, "server")

				if got := w.told(words); got != 1 {
					t.Fatalf("single-agent held report was not released immediately on stop (got %d): sends=%q", got, w.sentSince(0))
				}
				if tc.wantJoined != "" && !strings.Contains(strings.Join(w.sentSince(0), "\n"), tc.wantJoined) {
					t.Fatalf("expected %s in single-agent message, got %q", tc.wantJoined, w.sentSince(0))
				}
			})
		})
	}
}
