//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/orphans/orphantest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func queuedSideOrphan(t *testing.T) (*Service, *fakeHub, Todo) { return queuedSideOrphanOn(t, nil) }

func queuedSideOrphanOn(t *testing.T, st Store) (*Service, *fakeHub, Todo) {
	t.Helper()
	s, f := newQuietServiceOn(t, st)
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	ctx := context.Background()
	f.mu.Lock()
	f.known["conv2"] = true
	f.mu.Unlock()
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}, proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
	task, err := s.createTodo(ctx, "Worker disappeared", "Verify supervisor escalation", "conv2", "")
	requireSupervisionOK(t, err)
	requireSupervisionOK(t, s.superviseTodo(ctx, task.ID, "conv2", []string{"Verified"}, 0))
	orphantest.Look(&s.orphans).SetObservation(task.ID, orphanClosed, time.Time{}, time.Time{}, "worker-gone")
	g := superviseSignal{Todo: task.ID, Kind: sigOrphaned, Key: "worker-gone", Orphan: orphanClosed, Detail: "worker closed", At: time.Now()}
	s.updateSupervisePending(func(pending map[string]superviseSignal) { pending[g.id()] = g })
	failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "conv2", []superviseSignal{g}, "", time.Now(), time.Time{}), "orphan digest was not admitted")
	failSupervisionIf(t, s.queuedFor("conv2") != 1, "expected one durable side-supervisor digest")
	return s, f, todoNow(s, task.ID)
}

func ageQueuedSideDigest(t *testing.T, s *Service, age time.Duration) {
	t.Helper()
	s.relays.mu.Lock()
	defer s.relays.mu.Unlock()
	q := queueIn(s.relays.st.Queue, "conv2")
	failSupervisionIf(t, len(q) != 1, "side queue has %d messages", len(q))
	q[0].QueuedAt = time.Now().Add(-age).UTC()
	setQueueIn(&s.relays.st.Queue, "conv2", q)
	requireSupervisionOK(t, s.saveRelayLocked())
}

func TestMissingSupervisorEscalatesQueuedOrphanAfterTimeout(t *testing.T) {
	for _, name := range []string{"original", "USM04", "its latest turn was refused for safety"} {
		t.Run(name, func(t *testing.T) {
			s, f, todo := queuedSideOrphan(t)
			if name == "USM04" {
				spaceSupervised(s, "space-alpha", "conv2")
			}
			main := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			f.setSessions("server", main)
			if strings.HasPrefix(name, "its") {
				f.setSessions("server", main, proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusDone, TurnError: "The model's safeguards flagged this request."})
				if s.drainHeldRelays(context.Background(), time.Now()); s.queuedFor("conv2") != 1 {
					t.Fatal("taken from the supervisor before the usual wait")
				}
			}
			ageQueuedSideDigest(t, s, 31*time.Minute)
			s.drainHeldRelays(context.Background(), time.Now())
			failSupervisionIf(t, s.queuedFor("conv1") == 0 && len(f.notices()) == 0, "missing supervisor kept the only copy: side=%d main=%d", s.queuedFor("conv2"), s.queuedFor("conv1"))
			if s.queuedFor("conv1") > 0 {
				drainQueuedDigest(t, s, f)
			}
			notices, wantDetail := f.notices(), "私密空间"
			if name == "USM04" {
				wantDetail = "orphaned"
			}
			failSupervisionIf(t, len(notices) != 1 || !strings.Contains(notices[0], todo.ID) || !strings.Contains(notices[0], "signal=decide") || !strings.Contains(notices[0], wantDetail) || !strings.Contains(notices[0], "主管对话"), "notices=%q", notices)
			failSupervisionIf(t, s.queuedFor("conv2") != 0 || len(f.noticesTo("conv2")) != 0, "duplicate on conv2")
			requireSupervisionEqual(t, todoNow(s, todo.ID).Supervision.Supervisor, "conv2", "ownership changed to %q")
		})
	}
}

func TestSupervisorTimeoutKeepsFreshWorkingUnknownAndNoMainQueues(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		age                      time.Duration
		working, unknown, noMain bool
	}{{"fresh queue", time.Minute, false, false, false}, {"working supervisor", 31 * time.Minute, true, false, false}, {"unknown session inventory", 31 * time.Minute, false, true, false}, {"no main conversation", 31 * time.Minute, false, false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, _ := queuedSideOrphan(t)
			ageQueuedSideDigest(t, s, tc.age)
			list := []proto.Session{{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}}
			if tc.working {
				list = append(list, proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
			}
			f.setSessions("server", list...)
			if tc.unknown {
				f.answerNode(DeviceSessionsList, func(_ string, _ json.RawMessage) (any, error) {
					return nil, errors.New("synthetic unavailable session inventory")
				})
			}
			if tc.noMain {
				setSettings(t, s, func(v *Settings) { v.Main = "" })
			}
			s.drainHeldRelays(context.Background(), time.Now())
			failSupervisionIf(t, s.queuedFor("conv2") != 1 || s.queuedFor("conv1") != 0 || len(f.notices()) != 0, "queue changed: side=%d main=%d", s.queuedFor("conv2"), s.queuedFor("conv1"))
		})
	}
}

func TestSupervisorTimeoutLeavesUnresolvedDeliveries(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*relayMsg)
	}{{"tried", func(m *relayMsg) { m.TriedAt = time.Now().Add(-time.Minute) }}, {"doubted", func(m *relayMsg) { m.DoubtedAt = time.Now().Add(-time.Minute) }}, {"withdrawn", func(m *relayMsg) { m.Withdrawn = true }}} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, _ := queuedSideOrphan(t)
			ageQueuedSideDigest(t, s, 31*time.Minute)
			s.relays.mu.Lock()
			tc.mutate(&queueIn(s.relays.st.Queue, "conv2")[0])
			before, err := queueIn(s.relays.st.Queue, "conv2")[0], s.saveRelayLocked()
			s.relays.mu.Unlock()
			requireSupervisionOK(t, err)
			f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
			s.drainHeldRelays(context.Background(), time.Now())
			s.relays.mu.Lock()
			queue := queueIn(s.relays.st.Queue, "conv2")
			unchanged := len(queue) == 1 && queue[0] == before
			s.relays.mu.Unlock()
			failSupervisionIf(t, !unchanged || s.queuedFor("conv1") != 0 || len(f.notices()) != 0, "unresolved delivery rerouted")
		})
	}
}

func TestSupervisorTimeoutMovesOnlyAgedStructuredMessage(t *testing.T) {
	s, f, _ := queuedSideOrphan(t)
	ageQueuedSideDigest(t, s, 31*time.Minute)
	fresh := []superviseSignal{{Todo: onlyTodo(s).ID, Kind: sigInterrupted, Key: "fresh", Detail: "fresh interruption", At: time.Now()}}
	requireSupervisionOK(t, supervisionEditError(s.queueRelayDurable("conv2", relayMsg{From: "supervise", Tool: superviseTool, Text: "fresh", Signals: encodeDigestSignals(fresh), At: time.Now()})))
	s.relays.mu.Lock()
	prefix := relayMsg{From: "owner", Tool: askAnswerTool, Text: "keep this answer", At: time.Now().UTC().Round(0), QueuedAt: time.Now().UTC().Round(0), Owner: true} // as stored: UTC with no monotonic reading, as JSON decodes it
	setQueueIn(&s.relays.st.Queue, "conv2", append([]relayMsg{prefix}, queueIn(s.relays.st.Queue, "conv2")...))
	err := s.saveRelayLocked()
	s.relays.mu.Unlock()
	requireSupervisionOK(t, err)
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	s.drainHeldRelays(context.Background(), time.Now())
	if s.queuedFor("conv1") > 0 {
		drainQueuedDigest(t, s, f)
	}
	s.relays.mu.Lock()
	side := append([]relayMsg(nil), queueIn(s.relays.st.Queue, "conv2")...)
	s.relays.mu.Unlock()
	failSupervisionIf(t, len(side) != 2 || side[0] != prefix || side[1].Text != "fresh", "unrelated queue entries changed: %+v", side)
	got := strings.Join(f.notices(), "\n")
	failSupervisionIf(t, !strings.Contains(got, "signal=decide") || strings.Contains(got, "fresh interruption"), "wrong digest escalated: %q", got)
}

func TestSupervisorTimeoutLeavesInformationalSignalsWithSupervisor(t *testing.T) {
	s, f, todo := queuedSideOrphan(t)
	ageQueuedSideDigest(t, s, 31*time.Minute)
	s.relays.mu.Lock()
	msg := &queueIn(s.relays.st.Queue, "conv2")[0]
	signals, _ := decodeDigestSignals(msg.Signals)
	msg.Signals = encodeDigestSignals(append(signals, superviseSignal{Todo: todo.ID, Kind: sigReport, Key: "progress", Report: upReportProgress, Detail: "informational progress", At: time.Now()}))
	err := s.saveRelayLocked()
	s.relays.mu.Unlock()
	requireSupervisionOK(t, err)
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	s.drainHeldRelays(context.Background(), time.Now())
	if s.queuedFor("conv1") > 0 {
		drainQueuedDigest(t, s, f)
	}
	failSupervisionIf(t, s.queuedFor("conv2") != 1, "informational signal left supervisor")
	s.relays.mu.Lock()
	kept, _ := decodeDigestSignals(queueIn(s.relays.st.Queue, "conv2")[0].Signals)
	s.relays.mu.Unlock()
	got := strings.Join(f.notices(), "\n")
	failSupervisionIf(t, len(kept) != 1 || kept[0].Kind != sigReport || kept[0].Report != upReportProgress || !strings.Contains(got, "signal=decide") || strings.Contains(got, "informational progress"), "remaining=%+v got=%q", kept, got)
	s.drainHeldRelays(context.Background(), time.Now())
	failSupervisionIf(t, s.queuedFor("conv2") != 1, "informational remainder escalated")
}

func TestSupervisorTimeoutEscalationSurvivesRestartExactlyOnce(t *testing.T) {
	ctx := context.Background()
	database, err := db.Open(ctx, newMigratedDatabase(t, db.AllSets), db.AllSets)
	requireSupervisionOK(t, err)
	defer database.Close()
	s, f, todo := queuedSideOrphanOn(t, database)
	ageQueuedSideDigest(t, s, 31*time.Minute)
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
	s.drainHeldRelays(ctx, time.Now())
	failSupervisionIf(t, s.queuedFor("conv2") != 0 || s.queuedFor("conv1") != 1 || len(f.notices()) != 0, "move was not held for restart")
	var saved relayState
	requireSupervisionOK(t, supervisionEditError(database.Setting(ctx, relayKey, &saved)))
	failSupervisionIf(t, len(queueIn(saved.Queue, "conv2")) != 0 || len(queueIn(saved.Queue, "conv1")) != 1, "durable queues after move: %+v", saved.Queue)
	signals, structured := decodeDigestSignals(queueIn(saved.Queue, "conv1")[0].Signals)
	failSupervisionIf(t, !structured || len(signals) != 1 || signals[0].Kind != sigDecide || !signals[0].Unreachable || signals[0].Recipient != "conv2", "persisted escalation = %+v", signals)
	again, hub := newQuietServiceOn(t, database)
	again.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	drainQueuedDigest(t, again, hub)
	drainQueuedDigest(t, again, hub)
	failSupervisionIf(t, len(hub.notices()) != 1 || !strings.Contains(hub.notices()[0], todo.ID) || !strings.Contains(hub.notices()[0], "signal=decide"), "restart notices=%q", hub.notices())
	failSupervisionIf(t, again.queuedFor("conv2") != 0 || again.queuedFor("conv1") != 0, "delivered escalation remains queued")
	saved = relayState{} // an omitted empty queue must not leave the previous decode's map in this struct
	requireSupervisionOK(t, supervisionEditError(database.Setting(ctx, relayKey, &saved)))
	failSupervisionIf(t, len(queueIn(saved.Queue, "conv2")) != 0 || len(queueIn(saved.Queue, "conv1")) != 0, "delivered escalation persisted: %+v", saved.Queue)
}

func TestSupervisorTimeoutKeepsSourceWhenCheckpointFails(t *testing.T) {
	s, f, _ := queuedSideOrphan(t)
	ageQueuedSideDigest(t, s, 31*time.Minute)
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	oldStore := s.storeAccessor()
	failSupervisionIf(t, oldStore == nil, "queuedSideOrphan has no store accessor")
	t.Cleanup(func() { s.setStore(oldStore) })
	failed := &memStore{}
	requireSupervisionOK(t, failed.PutSetting(context.Background(), settingsKey, s.settings(context.Background())))
	failed.FailPuts(errors.New("synthetic checkpoint failure"))
	s.setStore(func() Store { return failed })
	s.drainHeldRelays(context.Background(), time.Now())
	failSupervisionIf(t, s.queuedFor("conv2") != 1 || s.queuedFor("conv1") != 0 || len(f.notices()) != 0, "failed atomic move lost source")
	s.setStore(oldStore)
	s.drainHeldRelays(context.Background(), time.Now())
	failSupervisionIf(t, s.queuedFor("conv2") != 0, "durable source did not recover")
	if s.queuedFor("conv1") > 0 {
		drainQueuedDigest(t, s, f)
	}
	failSupervisionIf(t, len(f.notices()) != 1, "recovered escalation not delivered once: %q", f.notices())
}

func TestUsageLimitHeldEscalationPrivacyAndFailedStart(t *testing.T) {
	for _, tc := range []struct {
		name, space, launcher                       string
		masked, failStart, errGet, noTodo, freshDec bool
	}{{"private failed start", "priv-dir", "", true, true, false, false, false}, {"unreadable space", "", "", true, false, true, false, false}, {"public direction", "", "", false, false, false, false, false}, {"backup launcher", "", "backup", false, false, false, false, false}, {"failed start done nil sup", "", "", false, true, false, false, false}, {"todo-less owner words", "", "", false, false, false, true, false}, {"fresh decision age", "", "", false, false, false, false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo := queuedSideOrphanOn(t, &memStore{})
			spaceSupervised(s, "priv-dir", "space-lead")
			privateSpace(s, "priv-dir")
			now, sigKind, sigKey, reset := time.Now(), sigOrphaned, "worker-gone", time.Now().Add(2*time.Hour)
			s.relays.mu.Lock()
			msg := &queueIn(s.relays.st.Queue, "conv2")[0]
			sigs, _ := decodeDigestSignals(msg.Signals)
			if tc.failStart {
				sigKind, sigKey, sigs = sigFailed, "secret-start-boom", []superviseSignal{{Todo: todo.ID, Kind: sigFailed, Key: "secret-start-boom", Detail: "secret-start-boom", To: "conv2", At: now}}
				s.todos.mu.Lock()
				s.todos.todos[todo.ID].DoneAt, s.todos.todos[todo.ID].Supervision = &now, nil
				s.todos.mu.Unlock()
			} else if tc.noTodo {
				sigs = []superviseSignal{{Kind: sigOwnerWords, Key: "standing-1", Detail: "keep standing instruction", To: "conv2", At: now}}
			}
			msg.Signals, msg.QueuedAt, msg.DecisionAt = encodeDigestSignals(append(sigs, superviseSignal{Todo: todo.ID, Kind: sigReport, Key: "prog-1", Report: upReportProgress, Detail: "progress-only-detail", At: now})), now.Add(-40*time.Minute).UTC(), map[bool]time.Time{true: now.Add(-5 * time.Minute).UTC()}[tc.freshDec]
			err := s.saveRelayLocked()
			s.relays.mu.Unlock()
			requireSupervisionOK(t, err)
			limited := proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Space: tc.space, UpdatedAt: now.Add(-40 * time.Minute), TurnError: "usage limit reached", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset}
			f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking}, limited)
			if tc.errGet {
				f.answerNode(DeviceSessionGet, func(_ string, _ json.RawMessage) (any, error) {
					return nil, errors.New("synthetic space lookup failed")
				})
			}
			s.drainHeldRelays(context.Background(), now)
			s.relays.mu.Lock()
			esc, kept := append([]relayMsg(nil), queueIn(s.relays.st.Queue, "conv1")...), append([]relayMsg(nil), queueIn(s.relays.st.Queue, "conv2")...)
			s.relays.mu.Unlock()
			if tc.noTodo || tc.freshDec {
				failSupervisionIf(t, len(esc) != 0 || len(kept) != 1, "should stay queued: esc=%d kept=%d", len(esc), len(kept))
				return
			}
			wantKept, wantKey := 1-map[bool]int{true: 1}[tc.failStart], supervisequeue.EscalationKey(todo.ID, sigKind, sigKey, tc.masked)
			failSupervisionIf(t, len(esc) != 1 || len(kept) != wantKept, "esc=%d kept=%d", len(esc), len(kept))
			got, _ := decodeDigestSignals(esc[0].Signals)
			failSupervisionIf(t, len(got) != 1 || got[0].To != "conv1" || got[0].Kind != sigDecide || !got[0].Unreachable || got[0].Recipient != "conv2" || got[0].Key != wantKey || (tc.masked && (strings.Contains(esc[0].Signals, "worker closed") || strings.Contains(esc[0].Signals, "secret-start-boom"))), "persisted=%+v raw=%q", got, esc[0].Signals)
			drain := func(conv string, b proto.Session) {
				list := []proto.Session{{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}, b}
				f.setSessions("server", list...)
				s.drainRelays("server", list)
				waitFor(t, conv+" drain", func() bool { return !drainingNow(s, conv) })
			}
			drain("conv1", limited)
			notices := f.noticesTo("conv1")
			failSupervisionIf(t, len(notices) != 1 || !strings.Contains(notices[0], todo.ID) || !strings.Contains(notices[0], "signal=decide") || (tc.masked && (strings.Contains(notices[0], "Worker disappeared") || strings.Contains(notices[0], "secret-start-boom"))) || (!tc.masked && !strings.Contains(notices[0], "Worker disappeared")), "main notices=%q", notices)
			drain("conv2", proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Space: tc.space, Launcher: tc.launcher})
			s.drainHeldRelays(context.Background(), now.Add(time.Minute))
			got2 := f.noticesTo("conv2")
			failSupervisionIf(t, s.queuedFor("conv1") != 0 || s.queuedFor("conv2") != 0 || len(f.noticesTo("conv1")) != 1 || len(got2) != wantKept || (wantKept == 1 && (!strings.Contains(got2[0], "progress-only-detail") || strings.Contains(got2[0], sigKind) || strings.Contains(got2[0], "signal=decide"))), "post-recovery notices=%q", got2)
		})
	}
}
