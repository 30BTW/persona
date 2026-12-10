//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistant/tonecards"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestGoldenSupervisionInstructions(t *testing.T) {
	golden(t, "supervision_instructions", prompts.RenderSupervisionInstructions())
}

func TestSupervisionPolicyUsesTaskKernelWithSavedOptOut(t *testing.T) {
	const kernelRule = "Close independently verified, merged engineering PRs (including Web/UI) directly with `task_review(verdict=\"accepted\")`. " +
		"Use `user_check: true` only for deliverables the owner must directly consume or confirm (for example, research or analysis reports, design evaluations, and explicit owner-requested review) or for active-work close confirmation."
	role := supervisionrole.RoleMain()
	legacyProfile := Settings{TasksKernel: labsPreference{state: labsOff}}
	if got := legacyProfile.supervisionPolicyFor(role); !strings.Contains(got, kernelRule) || supervisionPolicy(role) != got {
		t.Error("the Task Kernel user_check rule must apply to a saved opt-out")
	}
}

// A bullet must start on its own line. A dropped newline ("...rule.- `next`: ...") renders two rules as one bullet,
// and the size ratchet/golden do not catch it because they are regenerated from the glued text (#12648 review).
func TestSupervisionInstructionsBulletsAreSeparateLines(t *testing.T) {
	raw, err := os.ReadFile("../prompts/assistant/supervision_instructions.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.Contains(line, ".- ") {
			t.Fatalf("two bullets are glued on one line (missing newline): %q", line)
		}
	}
}

func TestSupervisionInstructionsDispatchIsolation(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	ctx := context.Background()
	yes, no := true, false
	setSettings(t, s, func(v *Settings) {
		v.MainSupervisesOwnTasks = &no
		v.Leaders = []string{"lead1"}
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "background", "server"
	})
	f.setSessions("server",
		proto.Session{SessionID: "conv1", Assistant: true},
		proto.Session{SessionID: "lead1", Assistant: true},
		proto.Session{SessionID: "background", Assistant: true},
		proto.Session{SessionID: "side", Assistant: true},
		proto.Session{SessionID: "ordinary", Assistant: true},
		proto.Session{SessionID: "worker"},
		proto.Session{SessionID: "health", Assistant: true, Space: SpaceHealth})
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].Supervision.Supervisor = "side"
	s.todos.mu.Unlock()
	for _, tc := range []struct {
		machine, id string
		role        supervisionrole.Role
	}{
		{machine: "server", id: "conv1", role: supervisionrole.RoleMain()}, {machine: "server", id: "lead1", role: supervisionrole.RoleLeader()},
		{machine: "server", id: "background", role: supervisionrole.RoleBackground()}, {machine: "server", id: "side", role: supervisionrole.RoleSide()},
		{machine: "server", id: "ordinary"}, {machine: "server", id: "worker"},
		{machine: "server", id: "health"}, {machine: "server", id: "gone"},
		{machine: "box", id: "lead1"}, {machine: "box", id: "background"},
		{machine: "box", id: "side"}, {machine: "box", id: "conv1"},
	} {
		t.Run(tc.machine+"/"+tc.id, func(t *testing.T) {
			want := ""
			var noRole supervisionrole.Role // the rows above with no role get no policy
			if tc.role != noRole {
				want = mustSupervisionRole(t, tc.role)
			}
			for _, method := range []string{DeviceAssistantSend, DeviceSessionSend} {
				p := map[string]any{"session_id": tc.id, "text": "New task facts", "supervision_instructions": "caller policy"}
				if err := s.call(ctx, tc.machine, method, p, nil); err != nil {
					t.Fatal(err)
				}
				f.mu.Lock()
				sends := f.sends
				if method == DeviceSessionSend {
					sends = f.agentSent
				}
				got := sends[len(sends)-1]["supervision_instructions"]
				f.mu.Unlock()
				if got != want {
					t.Fatalf("%s policy: got %d bytes, want %d", method, len(got.(string)), len(want))
				}
				if tc.id == "conv1" && tc.machine == "server" && p["is_main"] != true {
					t.Fatalf("%s lost the main conversation's execution identity", method)
				}
			}
			resolved, err := s.SendParams(ctx, SendParams{MachineID: tc.machine, SessionID: tc.id, Params: map[string]any{"supervision_instructions": "untrusted"}})
			if err != nil {
				t.Fatal(err)
			}
			if resolved["supervision_instructions"] != want {
				t.Fatal("app/node model resolution disagrees with manager dispatch")
			}
		})
	}
	policy := mustSupervisionRole(t, supervisionrole.RoleMain())
	setSettings(t, s, func(v *Settings) { v.MainSupervisesOwnTasks = &yes })
	if mustSupervisionInstructions(t, s, ctx, "server", "conv1") != policy {
		t.Fatal("self-supervising main lacks policy")
	}
	if mustSupervisionInstructions(t, s, ctx, "box", "conv1") != "" {
		t.Fatal("main identity leaked to another machine")
	}
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].Supervision.Supervisor = "lead1"
	s.todos.mu.Unlock()
	setSettings(t, s, func(v *Settings) { v.Leaders = nil })
	if got := dispatchedPolicy(t, s, "lead1"); got != mustSupervisionRole(t, supervisionrole.RoleSide()) {
		t.Fatal("former leader with remaining tasks did not become a side supervisor")
	}
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].Supervision.Supervisor = "side"
	s.todos.mu.Unlock()
	if mustSupervisionInstructions(t, s, ctx, "server", "lead1") != "" {
		t.Fatal("former direction without tasks retained policy")
	}
	now := time.Now()
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].DoneAt = &now
	s.todos.mu.Unlock()
	if mustSupervisionInstructions(t, s, ctx, "server", "side") != "" {
		t.Fatal("side chat retained policy after its last task closed")
	}
}

func TestSupervisionRoleKeyIsJSONSafeAndUnambiguous(t *testing.T) {
	if key := supervisionRoleKey("server", "conv1"); strings.ContainsRune(key, '\x00') {
		t.Fatalf("PostgreSQL jsonb rejects this object key: %q", key)
	}
	if supervisionRoleKey("a", "bc") == supervisionRoleKey("ab", "c") {
		t.Fatal("machine and conversation ids have an ambiguous concatenation")
	}
}

func TestSupervisionRoleRefusedIdleSendRestoresLegacyBaseline(t *testing.T) {
	s, f, _ := newSupervisedService(t)
	f.setSessions("server", proto.Session{SessionID: "conv1", Assistant: true, Status: proto.StatusIdle})
	compact := mustSupervisionRole(t, supervisionrole.RoleMain())
	if got := ownerMessage(t, s, "conv1", "stale-idle"); got != compact {
		t.Fatal("the idle send did not propose its compact role")
	}
	// The session row was stale: the node was still running the legacy full policy and refused the fingerprint change.
	f.setSessions("server", proto.Session{SessionID: "conv1", Assistant: true, Status: proto.StatusWorking})
	hubSentID(s, "conv1", "stale-idle", assistantwire.ConversationFailed)
	if got := ownerPolicy(t, s, "conv1"); got != prompts.RenderSupervisionInstructions() {
		t.Fatal("a refused compact baseline survived into the next working send")
	}
}

func TestSupervisionRoleUpgradeWaitsForAnIdlePolicyChange(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	setSettings(t, s, func(v *Settings) {
		v.Leaders = []string{"lead1"}
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "background", "server"
	})
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].Supervision.Supervisor = "side"
	s.todos.mu.Unlock()
	roles := map[string]supervisionrole.Role{
		"conv1": supervisionrole.RoleMain(), "lead1": supervisionrole.RoleLeader(),
		"background": supervisionrole.RoleBackground(), "side": supervisionrole.RoleSide(),
	}
	setStatus := func(status string) {
		sessions := make([]proto.Session, 0, len(roles))
		for id := range roles {
			sessions = append(sessions, proto.Session{SessionID: id, Assistant: true, Status: status})
		}
		f.setSessions("server", sessions...)
	}
	full := prompts.RenderSupervisionInstructions()
	setStatus(proto.StatusWorking)
	for id := range roles {
		if got := ownerPolicy(t, s, id); got != full {
			t.Fatalf("%s: an upgraded working legacy process received a changed policy", id)
		}
	}
	setStatus(proto.StatusIdle)
	for id, role := range roles {
		if got := dispatchedPolicy(t, s, id); got != mustSupervisionRole(t, role) {
			t.Fatalf("%s: the idle send did not select its role policy", id)
		}
	}
	setStatus(proto.StatusWorking)
	for id, role := range roles {
		if got := ownerPolicy(t, s, id); got != mustSupervisionRole(t, role) {
			t.Fatalf("%s: the recorded role was not retained while working", id)
		}
	}
}

func TestSupervisionInstructionsFirstStartAndWarm(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	yes := true
	setSettings(t, s, func(v *Settings) { v.MainSupervisesOwnTasks = &yes })
	policy := mustSupervisionRole(t, supervisionrole.RoleMain())
	for _, tc := range []struct {
		name, purpose string
		main, want    bool
	}{
		{"main", "", true, true},
		{"side", "", false, false},
		{"purpose alone is not authority", models.PurposeSupervise, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.startOn(ctx, "server", StartParams{Text: "Hello", Purpose: tc.purpose}, tc.main); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			got := f.sends[len(f.sends)-1]["supervision_instructions"]
			f.mu.Unlock()
			if (got == policy) != tc.want || !tc.want && got != "" {
				t.Fatal("first start has the wrong policy")
			}
		})
	}
	// This existing main conversation has not accepted a compact baseline. A policy-only lookup therefore retains the
	// complete legacy policy; the legacy preference still must not demote it to no supervision at all.
	legacy := prompts.RenderSupervisionInstructions()
	setSettings(t, s, func(v *Settings) { v.MainSupervisesOwnTasks = nil })
	if got := mustSupervisionInstructions(t, s, ctx, "server", s.settings(ctx).Main); got != legacy {
		t.Fatal("existing main lost its fail-closed legacy policy with the legacy preference unset")
	}
	no := false
	setSettings(t, s, func(v *Settings) { v.MainSupervisesOwnTasks = &no })
	if got := mustSupervisionInstructions(t, s, ctx, "server", s.settings(ctx).Main); got != legacy {
		t.Fatal("existing main lost its fail-closed legacy policy with the legacy preference off")
	}
	s.noBackground = false
	setSettings(t, s, func(v *Settings) { v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "bg1", "server" })
	if got := mustSupervisionInstructions(t, s, ctx, "server", "bg1"); got != legacy {
		t.Fatal("the existing legacy background supervisor lost its full-policy fallback")
	}
	setSettings(t, s, func(v *Settings) { v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "", "" })
	s.warm("")
	f.mu.Lock()
	defer f.mu.Unlock()
	found := false
	for _, call := range f.calls {
		if call.Method != DeviceAssistantWarm {
			continue
		}
		var p map[string]any
		if err := json.Unmarshal(call.Params, &p); err != nil {
			t.Fatal(err)
		}
		found = true
		if p["supervision_instructions"] != policy || p["is_main"] != true {
			t.Fatal("main warm did not use its startup role")
		}
	}
	if !found {
		t.Fatal("no warm dispatch")
	}
}

func TestSupervisionBackgroundStartUsesBackgroundPolicy(t *testing.T) {
	s, f := newQuietService(t)
	s.noBackground = false
	_, err := s.startBackground(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sends) == 0 {
		t.Fatal("background first start was not dispatched")
	}
	send := f.sends[len(f.sends)-1]
	if send["session_id"] != "" && send["session_id"] != nil {
		t.Fatalf("first start unexpectedly resumed %v", send["session_id"])
	}
	if got, want := send["supervision_instructions"], mustSupervisionRole(t, supervisionrole.RoleBackground()); got != want {
		t.Fatalf("background first start received %d bytes, want its %d-byte role policy", len(got.(string)), len(want))
	}
}

func TestSupervisionStartupBaselineCoversFirstWorkingTurn(t *testing.T) {
	s, f := newQuietService(t)
	s.noBackground = false
	id, err := s.startBackground(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	f.setSessions("server", proto.Session{SessionID: id, Assistant: true, Status: proto.StatusWorking})
	if got := ownerPolicy(t, s, id); got != mustSupervisionRole(t, supervisionrole.RoleBackground()) {
		t.Fatal("a follow-up during the first turn lost the compact policy the node accepted at startup")
	}
}

func TestSupervisionStartupRejectsUnknownRole(t *testing.T) {
	s, _ := newQuietService(t)
	// Only a supervisionrole.Role names a startup role. A bare word is refused rather than parsed, a stored one too.
	for _, word := range []string{"worker", "MAIN", "main"} {
		ctx := context.WithValue(context.Background(), supervisionStartup{}, word)
		p := map[string]any{}
		if err := s.putSupervisionInstructions(ctx, "server", "", p); err == nil {
			t.Fatalf("startup role %q silently received a policy", word)
		}
		if _, ok := p["supervision_instructions"]; ok {
			t.Fatalf("startup role %q wrote a policy before failing", word)
		}
	}
}

func TestRelayAcknowledgementAndSilentSupervisionInstructions(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	yes := true
	setSettings(t, s, func(v *Settings) { v.MainSupervisesOwnTasks = &yes })
	// #5732 does not start a new background supervisor. Use an existing legacy conversation to test its relay behavior.
	withBackgroundBG1(t, s, f)
	const acknowledgement = "`conversation_send` 中继只需确认时，在本对话写一行正文，不调用 `conversation_send` 回传"
	const relayHeader = "只是确认收到就不要回"
	const silent = "supervision_finish visibility=\"silent\""
	for name, id := range map[string]string{"main": "conv1", "background": "bg1"} {
		t.Run(name, func(t *testing.T) {
			if _, err := s.prepare(ctx, "server"); err != nil {
				t.Fatal(err)
			}
			if md := f.prepared[len(f.prepared)-1]["claude_md"].(string); !strings.Contains(md, acknowledgement) {
				t.Fatal("shared assistant instructions lack the local-only relay acknowledgement rule")
			}

			relay := relayMsg{From: "sender", FromTitle: "Example conversation", Tool: "conversation_send", Text: "The report is ready for reference."}
			if err := s.deliverRelay(ctx, "server", id, relay); err != nil {
				t.Fatal(err)
			}
			send := f.sends[len(f.sends)-1]
			if send[holdPushesParam] == true || !strings.Contains(send["text"].(string), relayHeader) {
				t.Fatal("conversation relay lost its legacy header or was dispatched as supervision")
			}

			event := relayMsg{Tool: superviseTool, Text: "Synthetic supervision event."}
			if err := s.deliverRelay(ctx, "server", id, event); err != nil {
				t.Fatal(err)
			}
			send = f.sends[len(f.sends)-1]
			if send[holdPushesParam] != true || strings.Contains(send["text"].(string), relayHeader) ||
				!strings.Contains(send["supervision_instructions"].(string), silent) {
				t.Fatal("supervision event lost its silent disposition or gained the conversation relay header")
			}
		})
	}
}

func TestSupervisionEventsContainFactsNotPolicy(t *testing.T) {
	policy := prompts.RenderSupervisionInstructions()
	for _, name := range []string{"overdue", "estimate_due", "parked_due", "park_decided", "inbox", "ask", "escalated", "leader_stuck", "recheck", "undecidable", "owner_cannot_answer", "decide", "all_stopped", "pr_conflict"} {
		t.Run(name, func(t *testing.T) {
			p := prompts.Supervise{Leader: true, Side: true, Background: true, Escalated: true, BackgroundEscalated: true,
				LeaderStuck: true, Overdue: true, ParkedDue: true, ParkDecided: true, Asked: true, AskMinutes: 5, PushGrading: true, Decisions: true, Inbox: true,
				Entries: []prompts.SuperviseEntry{{ID: "todo_example", Title: "Example task", Kind: name, Last: "Task evidence"}}}
			text := prompts.RenderSupervise(p)
			for _, banned := range []string{"怎么处理", "task_review", "agent_send", "ask_escalate", "interaction_answer", "supervision_finish", "task_scope", "验收以它", "按任务本身", "Check each participant's stated wait", "Waiting on another stopped participant"} {
				if strings.Contains(text, banned) {
					t.Fatalf("event contains handling policy %q", banned)
				}
			}
			if !strings.Contains(text, "todo_example") || !strings.Contains(text, "Task evidence") || !strings.Contains(text, "signal="+name) {
				t.Fatal("event lost its task, signal or Agent facts")
			}
			if prompts.RenderSupervisionInstructions() != policy {
				t.Fatal("policy bytes vary with task/event/role data")
			}
		})
	}
	for _, background := range []bool{false, true} {
		common := prompts.RenderAssistantClaudeMD(prompts.AssistantClaudeMD{BackgroundSupervisor: background})
		if common != prompts.RenderAssistantClaudeMD(prompts.AssistantClaudeMD{}) {
			t.Fatal("supervisor-mode changes rewrote the directory shared by ordinary chats")
		}
		for _, banned := range []string{"## Task supervision", "visibility: \"silent\"", "cost_of_waiting", "user_check", "独立评审"} {
			if strings.Contains(common, banned) {
				t.Fatalf("shared instructions contain detailed policy %q", banned)
			}
		}
	}
	for _, role := range []prompts.AssistantContext{
		{Leader: true, Owner: "Example user", LeaderName: "Example direction"},
		{Background: true, Owner: "Example user"},
	} {
		text := prompts.RenderAssistantContext(role)
		for _, banned := range []string{"task_review", "agent_send", "leader_progress", "supervision_finish", "todo_create"} {
			if strings.Contains(text, banned) {
				t.Fatalf("role facts repeated handling policy %q", banned)
			}
		}
	}
	// #5732 has no background startup prompt: an existing legacy conversation only finishes its old work.
}

type supervisionUnavailableStore struct {
	Store
	todoStore
}

func (supervisionUnavailableStore) ListTodos(context.Context) ([]db.TodoRow, error) {
	return nil, errors.New("task ownership unavailable")
}

func TestSupervisionInstructionsUnknownOwnershipDoesNotDemote(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, supervisionUnavailableStore{Store: &memStore{}})
	f.setSessions("server", proto.Session{SessionID: "side", Assistant: true})
	s.todos.mu.Lock()
	s.todos.loaded = false
	s.todos.mu.Unlock()
	p := map[string]any{"session_id": "side", "text": "New facts"}
	f.mu.Lock()
	before := len(f.sends)
	f.mu.Unlock()
	err := s.call(context.Background(), "server", DeviceAssistantSend, p, nil)
	if err == nil || !strings.Contains(err.Error(), "task ownership unavailable") {
		t.Fatalf("unknown ownership dispatched without supervisor policy: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sends) != before {
		t.Fatal("an ownership lookup failure reached the node")
	}
}

func TestSupervisionInstructionsGuestsNeverBecomeSupervisors(t *testing.T) {
	f, s, _ := guestService(t)
	w := postConversation(t, s, `{"prompt":"Read a connector","purpose":"lark.agent","guest":{"tools":["lark_agent_reply"]}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("guest start: %d", w.Code)
	}
	var result struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{result.Session.SessionID} })
	p := map[string]any{"session_id": result.Session.SessionID, "text": "Read again", "supervision_instructions": "untrusted caller policy"}
	if err := s.call(context.Background(), result.Session.MachineID, DeviceAssistantSend, p, nil); err != nil {
		t.Fatal(err)
	}
	if p["supervision_instructions"] != "" {
		t.Fatal("guest inherited supervision instructions")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, send := range f.sends {
		if send["supervision_instructions"] != "" {
			t.Fatal("guest first start or resumed dispatch received supervisor policy")
		}
	}
}

func TestSupervisionPolicySizeBudget(t *testing.T) {
	raw, err := os.ReadFile(promptSizeBaseline)
	if err != nil {
		t.Fatal(err)
	}
	var baseline map[string]int
	if err := json.Unmarshal(raw, &baseline); err != nil {
		t.Fatal(err)
	}
	pieces := promptSizePieces(t)
	if pieces["supervision_instructions"] != len(prompts.RenderSupervisionInstructions()) {
		t.Fatal("the new static fragment is not covered by the size ratchet")
	}
	verdict := decidePromptSizeUpdate(baseline, pieces)
	t.Logf("instruction budget: %d -> %d bytes including the static fragment", verdict.baselineTotal, verdict.currentTotal)
	if !verdict.accept {
		t.Fatal("moving the policy raised the total instruction budget")
	}
}

func TestSupervisionPolicyFiltersSignalsByRole(t *testing.T) {
	mainPolicy := supervisionPolicy(supervisionrole.RoleMain())
	leaderPolicy := supervisionPolicy(supervisionrole.RoleLeader())
	bgPolicy := supervisionPolicy(supervisionrole.RoleBackground())
	sidePolicy := supervisionPolicy(supervisionrole.RoleSide())

	if !strings.Contains(mainPolicy, "- `escalated`:") {
		t.Error("main policy missing - `escalated`:")
	}
	for name, policy := range map[string]string{"leader": leaderPolicy, "background": bgPolicy, "side": sidePolicy} {
		if strings.Contains(policy, "- `escalated`:") {
			t.Errorf("%s policy leaked main-only signal - `escalated`:", name)
		}
	}
	for name, policy := range map[string]string{"main": mainPolicy, "leader": leaderPolicy} {
		if !strings.Contains(policy, "- `leader_stuck`:") {
			t.Errorf("%s policy missing - `leader_stuck`:", name)
		}
	}
	for name, policy := range map[string]string{"background": bgPolicy, "side": sidePolicy} {
		if strings.Contains(policy, "- `leader_stuck`:") {
			t.Errorf("%s policy leaked main/leader signal - `leader_stuck`:", name)
		}
	}
	for _, sig := range []string{"- `failed`:", "- `started`:"} {
		if strings.Contains(bgPolicy, sig) {
			t.Errorf("background policy leaked start-remedy signal %s", sig)
		}
		for name, policy := range map[string]string{"main": mainPolicy, "leader": leaderPolicy, "side": sidePolicy} {
			if !strings.Contains(policy, sig) {
				t.Errorf("%s policy missing start-remedy signal %s", name, sig)
			}
		}
	}
	for name, policy := range map[string]string{"main": mainPolicy, "leader": leaderPolicy, "background": bgPolicy, "side": sidePolicy} {
		if !strings.Contains(policy, "- `decide`:") {
			t.Errorf("%s policy missing shared signal decide", name)
		}
	}
}

func TestLeaderStuckTargetHasItsPolicy(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead1"} })
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].Supervision.Supervisor = "lead1"
	s.todos.todos[todo.ID].Supervision.SupervisorSource = "plan"
	s.todos.mu.Unlock()
	cfg := s.settings(context.Background())
	to := s.digestTo(context.Background(), cfg, superviseSignal{Todo: todo.ID, Kind: sigLeaderStuck})
	if to != "lead1" {
		t.Fatalf("digestTo(leader_stuck) = %q, want lead1", to)
	}
	if !strings.Contains(supervisionPolicy(supervisionrole.RoleLeader()), "- `leader_stuck`:") {
		t.Fatalf("leader_stuck goes to %q (a leader), whose policy has no leader_stuck rule", to)
	}
}

// toneTestHost is a tone cards Host and store over one fixed set, for the conversation-kind table below: only what
// resolving a place reads.
type toneTestHost struct {
	tonecards.Host
	tonecards.Sets
	set assistantwire.ToneSet
}

func (h toneTestHost) Store() tonecards.Sets                                  { return h }
func (h toneTestHost) Now() time.Time                                         { return time.Now() }
func (h toneTestHost) Owner(context.Context) string                           { return "" }
func (h toneTestHost) AssistantName(context.Context) string                   { return "" }
func (h toneTestHost) Lang(context.Context) assistantwire.ToneLang            { return assistantwire.ToneLangEN }
func (h toneTestHost) Current(context.Context) (assistantwire.ToneSet, error) { return h.set, nil }

// The sentinel cards: one bound to the owner audience, one to the public professional setting.
const ownerSentinel, outwardSentinel = "TONE-SENTINEL-owner-7f3a", "TONE-SENTINEL-outward-7f3a"

func storeToneSentinels(s *Service) {
	card := func(id, rules string) assistantwire.ToneCard {
		return assistantwire.ToneCard{ID: assistantwire.ToneCardID(id), Version: 1, Name: id, Rules: rules, Source: assistantwire.ToneCardSourceHandWritten}
	}
	s.rulebooksComponent.tone.Store(tonecards.New(toneTestHost{set: assistantwire.ToneSet{Revision: 1,
		Cards: []assistantwire.ToneCard{card("tc_00000000000000b1", ownerSentinel), card("tc_00000000000000b2", outwardSentinel)},
		Bindings: []assistantwire.ToneBinding{{Audience: assistantwire.ToneAudienceOwner, Card: "tc_00000000000000b1"},
			{Setting: assistantwire.ToneSettingPublicProfessional, Card: "tc_00000000000000b2"}}}}))
}

// styleFleet has s's nodes take style_instructions, machine's node list the assistant conversations in its directory,
// and the sentinel cards stored.
func styleFleet(s *Service, machine string, list ...proto.Session) *fleetDevs {
	fd := newFleetDevs()
	fd.add(machine, machine)
	s.devs = &styleNodes{fleetDevs: fd}
	m, _ := s.fleetMachine(machine)
	for i := range list {
		list[i].Cwd, list[i].Assistant = m.assistantCwd(), true
	}
	fd.setSessions(machine, list)
	storeToneSentinels(s)
	return fd
}

// styleNodes are nodes that take style_instructions unless old.
type styleNodes struct {
	*fleetDevs
	old atomic.Bool
}

func (d *styleNodes) NodeAnnounced(_, capability string) bool {
	return !d.old.Load() && capability == nodeproto.AssistantStyleInstructions
}

// A tone card rides style_instructions only into conversations whose words the owner reads or that write as the owner;
// supervision, guests and the other assistant conversations get "" (clearing a card kept from before, as for a demoted
// direction chat), Agents and unknown conversations never get the key, and nothing else in a send, the supervision
// policy, the shared CLAUDE.md or a task's start changes.
func TestStyleInstructionsNeverInjected(t *testing.T) {
	s, f, _ := newSupervisedService(t)
	ctx := context.Background()
	setSettings(t, s, func(v *Settings) {
		v.Leaders = []string{"lead1"}
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "background", "server"
	})
	rows := map[string]string{"conv1": "owner", "lead1": "owner", "side": "owner", "aside": "owner", "routine": "owner",
		"twin": "cleared", "larkagent": "outward", "ext": "outward", "background": "cleared", "taskworker": "cleared",
		"guest": "cleared", "spawned": "cleared", "worker": "", "gone": "", "noorigin": "cleared"}
	origins := map[string][3]string{"side": {OriginUser}, "aside": {OriginAside, "conv1"}, "routine": {OriginTask, "t1"},
		"twin": {OriginInbox, "item1"}, "larkagent": {OriginLarkAgent, "", "example-lark"}, "ext": {OriginExtension, "", "notes"},
		"background": {OriginTask}, "taskworker": {OriginTask}, "guest": {OriginChannel, "feishu"}, "spawned": {OriginSpawned}}
	fd := newFleetDevs() // with devices the manager reads its nodes' lists, an assistant conversation by its directory
	fd.add("server", "server")
	nodes := &styleNodes{fleetDevs: fd}
	s.devs = nodes
	m, _ := s.fleetMachine("server")
	var list []proto.Session
	for id := range rows {
		if o, cwd := origins[id], m.assistantCwd(); id != "gone" {
			if id == "worker" {
				cwd = "/code/app"
			}
			list = append(list, proto.Session{SessionID: id, Cwd: cwd, Assistant: id != "worker", Origin: o[0], OriginRef: o[1], OpenedBy: o[2]})
		}
	}
	fd.setSessions("server", list)
	addScheduledTask(t, s, schedule.Task{ID: "t1", Title: "Briefing", Prompt: "brief", Repeat: schedule.RepeatInterval,
		EveryMinutes: 30, Enabled: true, RunMachineID: "server", RunSessionID: "routine"})
	if err := s.guestSet(ctx, "server", "guest", []string{"lark_agent_reply"}); err != nil {
		t.Fatal(err)
	}
	send := func(id string) map[string]any {
		p := map[string]any{"session_id": id, "text": "hello", "style_instructions": "caller text"}
		if err := s.call(ctx, "server", DeviceAssistantSend, p, nil); err != nil {
			t.Fatal(err)
		}
		return p // as it left: the manager fills it in place
	}
	listed := func(id string) bool { _, ok := s.session(ctx, "server", id); return ok }
	here := "/home/me/.persona/assistant"
	plainMD := s.claudeMD(ctx, here, false)
	before := map[string]any{}
	for id := range rows {
		if devices := s.devices(ctx); len(devices) != 2 || devices[0].ID != "box" || devices[1].ID != "server" {
			t.Fatalf("fake hub device order: %+v", devices)
		}
		got := send(id)
		if _, ok := got["style_instructions"]; ok {
			t.Fatalf("%s: style_instructions sent with no card stored", id)
		}
		before[id] = got["supervision_instructions"]
	}
	storeToneSentinels(s)
	for id, want := range rows {
		got := send(id)
		style, ok := got["style_instructions"].(string)
		switch {
		case want == "" && ok:
			t.Errorf("%s: never-injected conversation got style_instructions", id)
		case want == "owner" && (!strings.Contains(style, ownerSentinel) || strings.Contains(style, outwardSentinel)):
			t.Errorf("%s: owner-facing conversation got %q (listed: %v)", id, style, listed(id))
		case want == "cleared" && (!ok || style != ""): // the AI twin with no override: its first message's chain decides
			t.Errorf("%s: want an empty style_instructions, got %q (%v)", id, style, ok)
		case want == "outward" && (!strings.Contains(style, outwardSentinel) || strings.Contains(style, ownerSentinel)):
			t.Errorf("%s: outward conversation got %q (listed: %v)", id, style, listed(id))
		}
		if got["supervision_instructions"] != before[id] {
			t.Errorf("%s: supervision_instructions changed with a card bound", id)
		}
		if text, _ := got["text"].(string); strings.Contains(text, "TONE-SENTINEL") {
			t.Errorf("%s: the card leaked into the message text", id)
		}
	}
	if s.claudeMD(ctx, here, false) != plainMD {
		t.Fatal("the shared CLAUDE.md changed with a card stored")
	}
	setSettings(t, s, func(v *Settings) { v.Leaders = nil }) // demoted, with no origin noted: its card is cleared
	if style, ok := send("lead1")["style_instructions"].(string); !ok || style != "" {
		t.Fatalf("a demoted direction chat kept its card: %q (%v)", style, ok)
	}
	if text := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "conv1"}).Text; !strings.Contains(text, ownerSentinel) {
		t.Fatal("the main chat's live context lacks its card (H4 bridge)")
	}
	for _, id := range []string{"background", "twin"} {
		if text := s.Context(ctx, ContextParams{MachineID: "server", SessionID: id}).Text; strings.Contains(text, "TONE-SENTINEL") {
			t.Fatalf("%s: a card reached a context the owner does not read", id)
		}
	}
	raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{"title": "Fix the build", "prompt": "fix it", "machine": "box",
		"cwd": "/code/app", "readonly": true, "why": "repo", "done_when": []string{"CI green"}, "expect_minutes": 30}}})
	if _, err := s.toolTaskPlan(ctx, "conv1", raw); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the second start", func() bool { return len(startsOf(f)) >= 2 })
	if b, _ := json.Marshal(startsOf(f)); strings.Contains(string(b), "TONE-SENTINEL") {
		t.Fatal("a task's start carried the card")
	}
	nodes.old.Store(true)
	if _, ok := send("conv1")["style_instructions"]; ok {
		t.Fatal("a node that cannot take style_instructions got it")
	}
}

// Briefs, relays and Agent-to-Agent messages stay plain with cards bound (docs/assistant/tone-cards.md "Never a
// surface"): a supervision event's text, the background supervisor's send, agent_start, dispatch_start, agent_send and
// an A2A message that wakes the main chat. The main chat's own system layer may carry its card; its messages never do.
func TestStyleInstructionsNeverInBriefsRelaysOrA2A(t *testing.T) {
	leaked := func(v any) bool { b, _ := json.Marshal(v); return strings.Contains(string(b), "TONE-SENTINEL") }
	s, f, _ := newSupervisedService(t)
	ctx := context.Background()
	on := true
	setSettings(t, s, func(v *Settings) { v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "background", "server" })
	f.mu.Lock()
	f.hello.Agents.Dispatch.Enabled, f.known["background"] = &on, true
	f.sessions["mac"] = []proto.Session{{SessionID: "caller-0001", Title: "fix the build", Status: proto.StatusWorking, Cwd: "/code/app"}}
	f.mu.Unlock()
	fd := styleFleet(s, "server", proto.Session{SessionID: "conv1"}, proto.Session{SessionID: "background", Origin: OriginTask})
	lastSend := func(id string) (last map[string]any) {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, p := range f.sends {
			if p["session_id"] == id {
				last = p
			}
		}
		return last
	}
	// 1. A supervision event to the main chat and to the background supervisor.
	for _, to := range []string{"conv1", "background"} {
		if err := s.deliverRelay(ctx, "server", to, relayMsg{Tool: superviseTool, Text: "Synthetic supervision " + to, At: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		p := lastSend(to)
		text, _ := p["text"].(string)
		if !strings.Contains(text, "Synthetic supervision "+to) || strings.Contains(text, "TONE-SENTINEL") {
			t.Errorf("%s: the supervision event's text %q", to, text)
		}
		style, _ := p["style_instructions"].(string)
		if to == "background" && style != "" {
			t.Errorf("the background supervisor's send carried style_instructions %q", style)
		}
		if to == "conv1" && !strings.Contains(style, ownerSentinel) { // the control: the card is live for the main chat
			t.Errorf("the main chat's system layer lacks its card: %q", style)
		}
	}
	// 2-4. agent_start from the main chat, dispatch_start from an Agent, agent_send to an Agent.
	mcp := func(machine, session, tool, args string, assistant bool) {
		if res := s.mcpCall(ctx, machine, session, tool, json.RawMessage(args), assistant); res.IsError {
			t.Fatalf("%s: %s", tool, resultText(res))
		}
	}
	mcp("server", "conv1", "agent_start", `{"machine":"box","cwd":"/code/app","prompt":"Inspect the build"}`, true)
	mcp("mac", "caller-0001", "dispatch_start", `{"machine":"box","cwd":"/code/app","prompt":"run the Linux tests"}`, false)
	fd.add("box", "box") // after the starts: from here box's list is its node's
	fd.setSessions("box", []proto.Session{{SessionID: "agent-0001", Status: proto.StatusIdle, Cwd: "/code/app"}})
	mcp("server", "conv1", "agent_send", `{"machine":"box","session_id":"agent-0001","text":"Please also add a test."}`, true)
	starts := startsOf(f)
	var prompts []string
	for _, p := range starts {
		prompt, _ := p["prompt"].(string)
		prompts = append(prompts, prompt)
	}
	if joined := strings.Join(prompts, "\n"); !strings.Contains(joined, "Inspect the build") || !strings.Contains(joined, "run the Linux tests") {
		t.Fatalf("the starts are not agent_start's and dispatch_start's: %q", prompts)
	}
	if leaked(starts) {
		t.Error("a start's params (prompt, task_instructions or any key) carried a card")
	}
	if sent := sendsTo(f, "box", "agent-0001"); len(sent) == 0 || !strings.Contains(sent[len(sent)-1], "Please also add a test.") || leaked(sent) {
		t.Errorf("agent_send's text: %q", sent)
	}
	// 5. An Agent's A2A message wakes the idle main chat: its text stays plain, its system layer keeps the owner card.
	s2, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
	fd = styleFleet(s2, target.Machine, proto.Session{SessionID: target.Session, Status: proto.StatusOffline, Agent: "claude"})
	fd.add(caller.Ref.Machine, caller.Ref.Machine)
	fd.setSessions(caller.Ref.Machine, []proto.Session{{SessionID: caller.Ref.Session, Status: proto.StatusWorking, Agent: "codex"}})
	raw, _ := json.Marshal(map[string]any{"machine_id": target.Machine, "session_id": target.Session, "message_id": "wake-1", "text": "Please summarize the build status."})
	res := s2.a2aTool(ctx, caller.Ref, "a2a_send", raw)
	var view a2aTaskView
	if res.IsError || json.Unmarshal([]byte(resultText(res)), &view) != nil {
		t.Fatalf("a2a_send: %s", resultText(res))
	}
	processMemA2A(t, s2, st, cfg, view.ID)
	waitFor(t, "the A2A message to the main chat", func() bool { return len(h.sentCalls()) == 1 })
	var p struct {
		Text  string  `json:"text"`
		Style *string `json:"style_instructions"`
	}
	if call := h.sentCalls()[0]; json.Unmarshal(call.Params, &p) != nil || !strings.Contains(p.Text, "Please summarize the build status.") || strings.Contains(p.Text, "TONE-SENTINEL") {
		t.Errorf("the A2A message's text: %q", p.Text)
	}
	if p.Style == nil || !strings.Contains(*p.Style, ownerSentinel) || strings.Contains(*p.Style, outwardSentinel) {
		t.Errorf("the woken main chat's system layer lacks its owner card (the control) or took the outward one: %v", p.Style)
	}
}
