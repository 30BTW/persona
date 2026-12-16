package autofresh

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const invalidArgument = "INVALID_ARGUMENT (code 400): Request contains an invalid argument."

func failedSession(at time.Time, message string) proto.Session {
	return proto.Session{SessionID: "chat", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle,
		Launcher: "claude", Model: "current", UpdatedAt: at,
		Compaction: &proto.Compaction{State: proto.CompactionFailed, StartedAt: at, Error: message}}
}

func TestFailedCompactionRefusal(t *testing.T) {
	for _, text := range []string{invalidArgument, "INVALID_ARGUMENT (code 400)", "Prompt is too long",
		"context_length_exceeded", "prompt length 1202961 exceeds max length 1040384",
		"API Error: 413 payload too large", "413 Request Entity Too Large", "request_too_large",
		"INVALID_ARGUMENT (code 400): Request payload size exceeds the limit"} {
		if !segmentRefused(failedSession(time.Now(), text).Compaction) {
			t.Errorf("missed refusal %q", text)
		}
	}
	for _, text := range []string{"", "400 Bad Request", "INVALID_ARGUMENT (code 400): model not found",
		"permission denied", "connection reset by peer", "429 rate limited", "503 Service Unavailable",
		"context canceled", "cancelled by user", "timeout", "compaction failed", "not enough messages to compact",
		"'max_tokens' is too large: 8192. This model's maximum context length is 4096"} {
		if segmentRefused(failedSession(time.Now(), text).Compaction) {
			t.Errorf("unexpected recovery for %q", text)
		}
	}
}

type recoveryStore struct {
	*platformtest.MemStore
	ports.LogicalSwitchStore
	pending      bool
	unresolved   *db.ConversationInput
	conversation *db.LogicalConversation
}

func (s *recoveryStore) LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return s.conversation, nil
}
func (s *recoveryStore) ConversationInputPending(context.Context, string, string) (bool, error) {
	return s.pending, nil
}
func (s *recoveryStore) ConversationUnresolvedInput(context.Context, string, string) (*db.ConversationInput, error) {
	return s.unresolved, nil
}
func (*recoveryStore) ConversationSwitch(context.Context, string, string, string) (*db.ConversationSwitch, error) {
	return nil, nil
}

type recoveryModels struct {
	models.Host
	store *recoveryStore
}

func (recoveryModels) Canonical(machine string) string { return machine }
func (m recoveryModels) Store() platform.Store         { return m.store }
func (recoveryModels) HistoryTimeout() time.Duration   { return time.Second }
func (recoveryModels) NodeSessionsWhere(string, func(*proto.Session) bool) ([]proto.Session, int) {
	return nil, 0
}
func (recoveryModels) AdmissionLauncherGroups(context.Context) ([]models.LauncherGroup, bool) {
	return nil, true
}
func (recoveryModels) SavedLauncher(context.Context) (string, bool)      { return "", false }
func (recoveryModels) DeviceList(context.Context) []assistantwire.Device { return nil }

type recoveryHost struct {
	fakeHost
	store                                                        *recoveryStore
	switches                                                     *convswitch.Component
	models                                                       *models.Component
	disabled, stopping, guest, meeting, question, busy, prepared bool
	attempts                                                     []convswitch.LogicalSwitchRequest
}

func (h *recoveryHost) Convswitch() *convswitch.Component                         { return h.switches }
func (h *recoveryHost) Models() *models.Component                                 { return h.models }
func (h *recoveryHost) SegmentsEnabled(context.Context) bool                      { return !h.disabled }
func (h *recoveryHost) IsStopping() bool                                          { return h.stopping }
func (h *recoveryHost) IsGuest(context.Context, string, string) bool              { return h.guest }
func (h *recoveryHost) MeetingTurnNow(string, string) bool                        { return h.meeting }
func (h *recoveryHost) HasPendingMainInteraction(string, string) bool             { return h.question }
func (h *recoveryHost) ConversationSwitchBusy(string, string, proto.Session) bool { return h.busy }
func (h *recoveryHost) IsZeroTurnPreparedSegment(context.Context, *db.LogicalConversation, logwire.Segment) bool {
	return h.prepared
}
func (h *recoveryHost) ExecutionNow(machine string, row proto.Session, _ *db.LogicalConversation) models.ConversationExecution {
	return models.ConversationExecution{Machine: machine, Launcher: row.Launcher, Model: row.Model}
}

// Exercise the real switch book through settlement. The node refuses at the last step.
type refusalHost struct {
	convswitch.Host
	h *recoveryHost
}

func (s refusalHost) Store() platform.Store           { return s.h.Store() }
func (s refusalHost) Models() convswitch.SwitchModels { return s.h.Models() }
func (s refusalHost) Session(ctx context.Context, machine, sid string) (proto.Session, bool) {
	return s.h.Session(ctx, machine, sid)
}
func (s refusalHost) ConversationSwitchBlocked(_, _ string, _ proto.Session, fresh bool) bool {
	return s.h.busy || fresh && s.h.question
}
func (s refusalHost) FallbacksLocked(_ context.Context, state *convswitch.ConversationSwitchState, now time.Time) bool {
	return New(s.h).SettleLocked(state, now)
}
func (s refusalHost) ConversationSwitch() convswitch.ConversationSwitch {
	return refusedSwitch{h: s.h}
}

type refusedSwitch struct {
	convswitch.ConversationSwitch
	h *recoveryHost
}

func (s refusedSwitch) Inspect(_ context.Context, k convswitch.OperationKey, row proto.Session) (convswitch.SwitchSnapshot, error) {
	machine, _, _, _ := k.Address()
	return convswitch.NewSnapshot(k.Conversation(), row, s.h.store.conversation, s.h.ExecutionNow(machine, row, s.h.store.conversation), time.Time{})
}
func (refusedSwitch) Observe(context.Context, convswitch.OperationKey) (convswitch.Receipt, error) {
	return convswitch.Receipt{}, nil
}
func (s refusedSwitch) Apply(_ context.Context, q convswitch.ConditionalSwitch) (convswitch.Receipt, error) {
	s.h.attempts = append(s.h.attempts, q.Handoff())
	return convswitch.Receipt{}, errors.New("handoff refused")
}

func recoveryFixture(t *testing.T) *recoveryHost {
	base := platformtest.NewBase(t)
	store := &recoveryStore{MemStore: base.MemStore()}
	base.SetStore(store)
	h := &recoveryHost{fakeHost: fakeHost{FakeBase: base}, store: store, models: models.New(recoveryModels{store: store})}
	h.switches = convswitch.New(refusalHost{h: h})
	return h
}

func TestCompactionRecoverySingleShot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := recoveryFixture(t)
		now := time.Now()
		row := failedSession(now, "context_length_exceeded")
		send := func(row proto.Session) {
			h.SetSessions("box", row)
			New(h).ObserveCompactions("box", []proto.Session{row})
		}
		h.SetSessions("box", row)
		for range 20 {
			go New(h).ObserveCompactions("box", []proto.Session{row})
		}
		synctest.Wait()
		if len(h.attempts) != 1 || !h.attempts[0].AutoFreshSegment || h.attempts[0].Launcher != row.Launcher || h.attempts[0].Model != row.Model {
			t.Fatalf("handoff attempts: %+v", h.attempts)
		}
		if !strings.Contains(strings.Join(h.Logs(), "\n"), "handoff refused") {
			t.Fatal("missing refusal reason")
		}
		ref := segmentrotate.NewRef("box", row.SessionID)
		book := h.switches.Rotations()
		if !book.CoolingDown(ref, now) {
			t.Fatal("refusal did not arm cooldown")
		}
		send(failedSession(now.Add(time.Second), invalidArgument))
		synctest.Wait()
		later := now.Add(time.Hour)
		book.SetNow(func() time.Time { return later })
		row.Rev++
		send(row)
		synctest.Wait()
		if len(h.attempts) != 1 {
			t.Fatal("cooldown or delayed snapshot repeated the handoff")
		}
		h.switches = convswitch.New(refusalHost{h: h})
		h.switches.Rotations().SetNow(func() time.Time { return later })
		send(row)
		synctest.Wait()
		if len(h.attempts) != 1 {
			t.Fatal("a restarted switch book repeated the failed attempt")
		}
		send(failedSession(later, invalidArgument))
		synctest.Wait()
		if len(h.attempts) != 2 {
			t.Fatal("a new compaction after cooldown should be eligible")
		}
	})
}

func TestCompactionRecoveryGuards(t *testing.T) {
	for name, change := range map[string]func(*proto.Session){
		"coding agent":        func(r *proto.Session) { r.Assistant = false },
		"pane":                func(r *proto.Session) { r.PaneID = "pane" },
		"starting":            func(r *proto.Session) { r.Starting = true },
		"deleted":             func(r *proto.Session) { r.SetDeleted(true) },
		"placeholder":         func(r *proto.Session) { r.LogicalPlaceholder = true },
		"archived":            func(r *proto.Session) { r.Archived = true },
		"working":             func(r *proto.Session) { r.Status = proto.StatusWorking },
		"working state":       func(r *proto.Session) { r.State = proto.StateWorking },
		"needs you":           func(r *proto.Session) { r.State = proto.StateNeedsYou },
		"offline":             func(r *proto.Session) { r.State = proto.StateOffline },
		"unknown":             func(r *proto.Session) { r.State = proto.StateUnknown },
		"pending interaction": func(r *proto.Session) { r.PendingInteractions = 1 },
		"background":          func(r *proto.Session) { r.BackgroundWorking = true },
		"waiting":             func(r *proto.Session) { r.BackgroundWaiting = true },
		"subagent":            func(r *proto.Session) { r.Subagents = []proto.Subagent{{Running: true}} },
		"queue":               func(r *proto.Session) { r.Queued = []string{"next"} },
		"undelivered":         func(r *proto.Session) { r.Undelivered = &[]proto.UndeliveredMessage{{State: proto.UndeliveredWaiting}} },
		"compacting":          func(r *proto.Session) { r.Compaction.State = proto.CompactionRunning },
		"succeeded":           func(r *proto.Session) { r.Compaction.State = proto.CompactionDone },
		"transient":           func(r *proto.Session) { r.Compaction.Error = "rate limited" },
		"cancelled":           func(r *proto.Session) { r.Compaction.Error = "context canceled" },
		"generic":             func(r *proto.Session) { r.Compaction.Error = "compaction failed" },
		"no launcher":         func(r *proto.Session) { r.Launcher = "" },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := recoveryFixture(t)
				row := failedSession(time.Now(), invalidArgument)
				change(&row)
				h.SetSessions("box", row)
				New(h).ObserveCompactions("box", []proto.Session{row})
				synctest.Wait()
				if len(h.attempts) != 0 {
					t.Fatalf("unexpected switch: %+v", h.attempts)
				}
			})
		})
	}
}

func TestCompactionRecoveryRechecksCurrentState(t *testing.T) {
	active := segment(2, "active")
	active.MachineID, active.SessionID = "box", "second"
	for name, block := range map[string]func(*recoveryHost){
		"segments disabled": func(h *recoveryHost) { h.disabled = true },
		"stopping":          func(h *recoveryHost) { h.stopping = true },
		"standby": func(h *recoveryHost) {
			h.SetHello(assistantwire.Hello{Assistant: assistantwire.Placement{Standby: true}})
		},
		"guest":                    func(h *recoveryHost) { h.guest = true },
		"meeting":                  func(h *recoveryHost) { h.meeting = true },
		"pending main interaction": func(h *recoveryHost) { h.question = true },
		"busy":                     func(h *recoveryHost) { h.busy = true },
		"pending input":            func(h *recoveryHost) { h.store.pending = true },
		"unresolved input":         func(h *recoveryHost) { h.store.unresolved = &db.ConversationInput{} },
		"switch running":           func(h *recoveryHost) { h.store.conversation.Switch = &db.ConversationSwitch{} },
		"zero-turn segment":        func(h *recoveryHost) { h.prepared = true },
		"unusable launcher": func(h *recoveryHost) {
			health := models.HealthStore{Records: []models.LauncherHealth{{
				Machine: "box", Launcher: "claude", State: models.HealthFailing, CheckedAt: time.Now(),
			}}}
			if err := h.store.PutSetting(h.RunCtx(), models.LaunchersHealthKey, health); err != nil {
				t.Errorf("seed launcher health: %v", err)
			}
		},
		"failure replaced": func(h *recoveryHost) {
			h.SetSessions("box", failedSession(time.Now().Add(time.Second), invalidArgument))
		},
		"failure cleared": func(h *recoveryHost) {
			h.SetSessions("box", failedSession(time.Now(), "cancelled"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := recoveryFixture(t)
				row := failedSession(time.Now(), invalidArgument)
				h.SetSessions("box", row)
				h.store.conversation = &db.LogicalConversation{MachineID: "box", SessionID: "chat", Epoch: 2,
					Segments: []logwire.Segment{active}}
				block(h)
				New(h).ObserveCompactions("box", []proto.Session{row})
				synctest.Wait()
				if len(h.attempts) != 0 {
					t.Fatalf("unexpected switch: %+v", h.attempts)
				}
			})
		})
	}
}

func TestRecoveryFailureDoesNotFallThroughToIdleRotation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := recoveryFixture(t)
		row := failedSession(time.Now(), invalidArgument)
		h.SetSessions("box", row)
		ref := segmentrotate.NewRef("box", row.SessionID)
		h.store.FailPuts(errors.New("batch write failed"))
		New(h).ObserveCompactions("box", []proto.Session{row})
		synctest.Wait()
		if len(h.attempts) != 0 || !h.switches.Rotations().CoolingDown(ref, time.Now()) {
			t.Fatal("a failed batch write must stop before dispatch and arm cooldown")
		}
		h.store.FailPuts(nil)
		later := time.Now().Add(2 * time.Hour)
		h.switches.Rotations().SetNow(func() time.Time { return later })
		New(h).ObserveCompactions("box", []proto.Session{row})
		synctest.Wait()
		policy := segmentrotate.NewPolicy(true, 1, 1, 1, 1, 1, true, true)
		if len(h.attempts) != 0 || New(h).StartRotation(t.Context(), ref, later, policy, "max_items") {
			t.Fatal("the same failed snapshot retried after the cooldown")
		}
		row.Compaction = nil
		h.SetSessions("box", row)
		if !New(h).StartRotation(t.Context(), ref, later, policy, "max_items") || len(h.attempts) != 1 {
			t.Fatal("an ordinary idle rotation should still run once the failure clears")
		}
	})
}
