//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// parkWatchGrantStore is a fleet store that keeps watch command approvals, as park_watch_approvals does.
type parkWatchGrantStore struct {
	*fleetMem
	mu      sync.Mutex
	granted map[string]string // computer + "\n" + command → the card that approved it
}

func (st *parkWatchGrantStore) PutParkWatch(context.Context, db.ParkWatchRow) error { return nil }
func (st *parkWatchGrantStore) ClaimParkWatches(context.Context, time.Time) ([]db.ParkWatchRow, error) {
	return nil, nil
}
func (st *parkWatchGrantStore) FinishParkWatch(context.Context, db.ParkWatchRow) (bool, error) {
	return true, nil
}
func (st *parkWatchGrantStore) ControlParkWatch(context.Context, string, time.Time, bool, time.Time) (bool, error) {
	return true, nil
}
func (st *parkWatchGrantStore) ParkWatchApproved(_ context.Context, machine, command string) (bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.granted[machine+"\n"+command] != "", nil
}
func (st *parkWatchGrantStore) ApproveParkWatch(_ context.Context, machine, command, id string, _ time.Time) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.granted[machine+"\n"+command] = id
	return nil
}
func (st *parkWatchGrantStore) SaveInteractionHandoff(context.Context, proto.Interaction) error {
	return nil
}
func (st *parkWatchGrantStore) grants() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.granted)
}

// parkWatchRouteEnv: lead1 supervises the task, worker-1 and worker-2 work on it on mac, conv1 is the main conversation.
func parkWatchRouteEnv(t *testing.T) (*routeEnv, *parkWatchGrantStore) {
	t.Helper()
	st := &parkWatchGrantStore{fleetMem: newFleetMem(), granted: map[string]string{}}
	e := newRouteEnv(t, st, true)
	t.Cleanup(func() { e.s.askOnPhone(nil) })
	return e, st
}

func agentWatch(command string) agentParkWatchRequest {
	return agentParkWatchRequest{Condition: parkWatch{Machine: "mac", Command: command, Trigger: "changed"}, Until: "1h",
		Target: "CI run of the login fix", Wake: "the run finishes"}
}

// pendingWatchCard is the one watch command card waiting, raised on the apps as the hub raises the manager's cards.
func pendingWatchCard(t *testing.T, e *routeEnv) proto.Interaction {
	t.Helper()
	var cards []proto.Interaction
	for _, ix := range e.s.pendingQuestions() {
		if ix.ToolName == "park_watch" {
			cards = append(cards, ix)
		}
	}
	if len(cards) != 1 {
		t.Fatalf("watch cards waiting = %d, want 1", len(cards))
	}
	e.s.askOnPhone(e.s.pendingQuestions())
	e.waitPendingID(cards[0].ID)
	return cards[0]
}

func noWatchCard(e *routeEnv) bool {
	for _, ix := range e.s.pendingQuestions() {
		if ix.ToolName == "park_watch" {
			return false
		}
	}
	return true
}

func watchAnswer(ix proto.Interaction, allow bool) map[string]any {
	return map[string]any{"machine": ix.MachineID, "session_id": ix.SessionID, "interaction_id": ix.ID, "allow": allow,
		"reason": "Checked the command"}
}

// An Agent's read-only watch query goes to its task's supervisor, not to the owner and not back to the Agent; the
// supervisor's approval is kept and reused by the next watch of the same command on the same computer.
func TestParkWatchReadOnlyQueryIsReviewedByTheSupervisorFirst(t *testing.T) {
	e, st := parkWatchRouteEnv(t)
	ctx := t.Context()
	const command = "gh pr checks 42 --repo example/project"
	if _, err := e.s.parkAgentWatch(ctx, e.todo, "mac", "worker-1", agentWatch(command), "Waiting for CI", time.Now()); err == nil ||
		!strings.Contains(err.Error(), "pending approval") || strings.Contains(err.Error(), "ask_user_withdraw") {
		t.Fatalf("unapproved watch (an Agent has no withdraw tool): %v", err)
	}
	ix := pendingWatchCard(t, e)
	if ix.SessionID != "worker-1" || ix.MachineID != "mac" || ix.DecisionClass.Valid() || questionOwnerSource(ix) != "" {
		t.Fatalf("card raised as the owner's, or not as the asker's: %+v", ix)
	}
	waitFor(t, "the supervisor reviews the watch", func() bool { return hasRelayFrom(e.s, "lead1", "park_watch_approval", "interaction_id="+ix.ID) })
	if _, err := e.s.parkAgentWatch(ctx, e.todo, "mac", "worker-2", agentWatch(command), "Waiting for CI", time.Now()); err == nil || !strings.Contains(err.Error(), ix.ID) || strings.Contains(err.Error(), "withdraw") {
		t.Fatalf("the same command on the same computer did not wait on the card already up: %v", err)
	}
	if e.pushesOf(ix.ID) != 0 || !e.lastShown(ix.ID).Delegating {
		t.Fatal("the owner was asked before the reviewer")
	}
	if _, err := runJSON(t, e.s, "worker-1", "interaction_answer", watchAnswer(ix, true)); err == nil {
		t.Fatal("the asker approved its own watch command")
	}
	if _, err := runJSON(t, e.s, "lead1", "interaction_answer", watchAnswer(ix, true)); err != nil {
		t.Fatalf("the reviewer could not approve a read-only query: %v", err)
	}
	waitFor(t, "the reviewer's approval is kept", func() bool { return st.grants() == 1 })
	waitFor(t, "the card ends", func() bool { return noWatchCard(e) })
	if _, err := e.s.parkAgentWatch(ctx, e.todo, "mac", "worker-1", agentWatch(command), "Waiting for CI", time.Now()); err != nil {
		t.Fatalf("an approved command was asked again: %v", err)
	}
	if !noWatchCard(e) || e.pushesOf(ix.ID) != 0 {
		t.Fatal("an approved command raised another card")
	}
}

// A supervising conversation's own watch goes to the reviewer above it; it cannot answer its own card, a reviewer's
// decline authorizes nothing and never reaches the owner.
func TestParkWatchSupervisorWatchGoesAboveItAndADeclineAuthorizesNothing(t *testing.T) {
	e, st := parkWatchRouteEnv(t)
	a := parkEvidenceArgs("external_event")
	a["todo_id"] = e.todo.ID
	ev := a["evidence"].(map[string]any)
	ev["kind"] = "watch"
	delete(ev, "url")
	ev["watch"] = map[string]any{"machine": "mac", "command": "kubectl get pods -n app", "trigger": "changed", "interval_s": 60, "timeout_s": 10}
	if _, err := runJSON(t, e.s, "lead1", "task_review", a); err == nil || !strings.Contains(err.Error(), "pending approval") {
		t.Fatalf("unapproved watch: %v", err)
	}
	ix := pendingWatchCard(t, e)
	if ix.SessionID != "lead1" || ix.DecisionClass.Valid() {
		t.Fatalf("card = %+v", ix)
	}
	waitFor(t, "the main conversation reviews the leader's watch", func() bool { return hasRelayFrom(e.s, "conv1", "park_watch_approval", "interaction_id="+ix.ID) })
	if _, err := runJSON(t, e.s, "lead1", "interaction_answer", watchAnswer(ix, true)); err == nil {
		t.Fatal("the leader approved its own watch command")
	}
	if _, err := runJSON(t, e.s, "conv1", "interaction_answer", watchAnswer(ix, false)); err != nil {
		t.Fatalf("the reviewer could not decline: %v", err)
	}
	waitFor(t, "the declined card ends", func() bool { return noWatchCard(e) })
	if st.grants() != 0 || e.pushesOf(ix.ID) != 0 {
		t.Fatalf("decline granted=%d pushes=%d", st.grants(), e.pushesOf(ix.ID))
	}
}

// A command that is not a read-only query is the owner's: the reviewer cannot allow it, hands it to the owner with
// ask_escalate, and the owner's allow is kept.
func TestParkWatchOwnerOnlyCommandIsEscalatedByTheReviewer(t *testing.T) {
	e, st := parkWatchRouteEnv(t)
	const command = "custom-cli jobs list | head -n 5"
	if _, err := e.s.parkAgentWatch(t.Context(), e.todo, "mac", "worker-1", agentWatch(command), "Waiting for CI", time.Now()); err == nil {
		t.Fatal("unapproved watch parked")
	}
	ix := pendingWatchCard(t, e)
	waitFor(t, "the supervisor reviews it first", func() bool { return hasRelayFrom(e.s, "lead1", "park_watch_approval", "interaction_id="+ix.ID) })
	if _, err := runJSON(t, e.s, "lead1", "interaction_answer", watchAnswer(ix, true)); err == nil || !strings.Contains(err.Error(), "ask_escalate") {
		t.Fatalf("the reviewer allowed an owner-only command: %v", err)
	}
	if st.grants() != 0 {
		t.Fatal("refused allow granted the command")
	}
	if _, err := runJSON(t, e.s, "lead1", "ask_escalate", map[string]any{"interaction_id": ix.ID, "why_owner": "priority",
		"reason": "The watch pipes its output and only the owner allows that", "recommend": "Allow"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the owner sees it", func() bool { got, ok := e.shown(ix.ID); return ok && !got.Delegating })
	yes := true
	if err := e.s.resolveApproved(context.Background(), ix.ID, proto.Resolution{Allow: &yes}, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the owner's allow is kept", func() bool { return st.grants() == 1 })
}

// A card the reviewer leaves past its hold becomes the owner's in the app, without a push.
func TestParkWatchReviewerTimeoutHandsTheCardToTheOwnersApp(t *testing.T) {
	e, _ := parkWatchRouteEnv(t)
	if _, err := e.s.parkAgentWatch(t.Context(), e.todo, "mac", "worker-1", agentWatch("custom-cli jobs get 7"), "Waiting for CI", time.Now()); err == nil {
		t.Fatal("unapproved watch parked")
	}
	ix := pendingWatchCard(t, e)
	waitFor(t, "routed", func() bool { return hasRelayFrom(e.s, "lead1", "park_watch_approval", "interaction_id="+ix.ID) })
	e.s.askTick(ix.ExpiresAt.Add(-time.Second))
	if e.lastShown(ix.ID).Delegating {
		t.Fatal("the card is still held by the reviewer past its hold")
	}
	if _, ok := e.s.routedTo(ix.ID, "lead1", false); ok {
		t.Fatal("the reviewer can still answer after the owner's app took it")
	}
	if e.pushesOf(ix.ID) != 0 {
		t.Fatal("timeout pushed the owner")
	}
}

// The conversation that asked can withdraw its own unapproved card; nobody else can, and the card leaves the apps.
func TestParkWatchAskerWithdrawsItsOwnCard(t *testing.T) {
	e, st := parkWatchRouteEnv(t)
	a := parkEvidenceArgs("external_event")
	a["todo_id"] = e.todo.ID
	ev := a["evidence"].(map[string]any)
	ev["kind"] = "watch"
	delete(ev, "url")
	ev["watch"] = map[string]any{"machine": "mac", "command": "custom-cli jobs get 9", "trigger": "changed", "interval_s": 60, "timeout_s": 10}
	if _, err := runJSON(t, e.s, "lead1", "task_review", a); err == nil || !strings.Contains(err.Error(), "ask_user_withdraw") {
		t.Fatalf("unapproved watch does not say how to withdraw it: %v", err)
	}
	ix := pendingWatchCard(t, e)
	if _, err := runJSON(t, e.s, "conv1", "ask_user_withdraw", map[string]any{"interaction_id": ix.ID}); err == nil {
		t.Fatal("another conversation withdrew the card")
	}
	out, err := runJSON(t, e.s, "lead1", "ask_user_withdraw", map[string]any{"interaction_id": ix.ID, "reason": "No longer needed"})
	if err != nil || !strings.Contains(out, "Withdrew") {
		t.Fatalf("withdraw: %q %v", out, err)
	}
	waitFor(t, "the withdrawn card leaves the apps", func() bool { _, ok := e.s.pendingIx(ix.ID); return !ok && noWatchCard(e) })
	if st.grants() != 0 {
		t.Fatal("withdrawn card granted the command")
	}
}

// The card's first screen says the direction, the task, the computer and the exact command, and what the watch waits
// for, in each language.
func TestParkWatchCardSaysWhatItIsFor(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(lang), func(t *testing.T) {
			e, _ := parkWatchRouteEnv(t)
			e.f.mu.Lock()
			e.f.hello.Locale = string(lang)
			e.f.mu.Unlock()
			const command = "gh pr checks 42 --repo example/project"
			if _, err := e.s.parkAgentWatch(t.Context(), e.todo, "mac", "worker-1", agentWatch(command), "Waiting for CI", time.Now()); err == nil {
				t.Fatal("unapproved watch parked")
			}
			ix := pendingWatchCard(t, e)
			want := i18n.T(lang, "assistant-schedule.watch_review_reviewer", i18n.Args{"direction": e.s.parkWatchDirection(t.Context(), e.todo),
				"task": e.todo.Title, "computer": "Mac", "command": command, "waiting": "CI run of the login fix · the run finishes"})
			if ix.Summary != want {
				t.Fatalf("summary =\n%s\nwant\n%s", ix.Summary, want)
			}
			for _, want := range []string{e.todo.Title, "Mac", command, "CI run of the login fix", "the run finishes"} {
				if !strings.Contains(ix.Summary, want) {
					t.Fatalf("summary lacks %q:\n%s", want, ix.Summary)
				}
			}
			var in map[string]any
			if json.Unmarshal(ix.ToolInput, &in) != nil || in["machine"] != "mac" || in["command"] != command {
				t.Fatalf("binding = %s", ix.ToolInput)
			}
		})
	}
}

// A conversation with no reviewer apart from itself keeps the owner card it had before reviewers.
func TestParkWatchWithoutAnyReviewerKeepsTheOwnerCard(t *testing.T) {
	e, _ := parkWatchRouteEnv(t)
	setSettings(t, e.s, func(v *Settings) { v.Main, v.Leaders = "", nil })
	err := e.s.approveParkWatch(t.Context(), parkWatchAsk{Todo: e.todo, Machine: "server", Session: "side-conv"},
		&parkWatch{Machine: "mac", Command: "custom-cli jobs get 3", Trigger: "changed"})
	if err == nil || !strings.Contains(err.Error(), "pending approval") {
		t.Fatalf("unapproved watch: %v", err)
	}
	var ix proto.Interaction
	for _, q := range e.s.pendingQuestions() {
		if q.ToolName == "park_watch" {
			ix = q
		}
	}
	if ix.SessionID != "side-conv" || ix.DecisionClass != proto.DecisionDirection || questionOwnerSource(ix) == "" {
		t.Fatalf("owner card = %+v", ix)
	}
	if !strings.Contains(ix.Summary, "custom-cli jobs get 3") || ix.Summary != e.s.parkWatchSummary(t.Context(),
		parkWatchAsk{Todo: e.todo}, &parkWatch{Machine: "mac", Command: "custom-cli jobs get 3"}, "") {
		t.Fatalf("owner card says a reviewer checks it first:\n%s", ix.Summary)
	}
	if _, reviewed := parkWatchReviewInput(ix); reviewed {
		t.Fatal("an owner card was taken for a reviewed one")
	}
}

// Only a plain query is the reviewer's: a program that runs other code or writes files, a quoted program, an option
// that writes or sends, or a query word that is not the operation keeps the command the owner's.
func TestParkWatchReviewableIsOnlyAPlainQuery(t *testing.T) {
	for _, command := range []string{"gh pr checks 42 --repo example/project", "gh run view 7 --json status,conclusion",
		"kubectl get pods -n app", "kubectl get pods -o=json", "git status --porcelain", "git show --stat HEAD",
		"systemctl status app --no-pager", "docker ps -a"} {
		if !parkWatchReviewable(command) {
			t.Errorf("%q is a read-only query", command)
		}
	}
	for _, command := range []string{"custom-cli jobs get 42", "touch status", "mkdir logs", `python3 -c "import os; os.system('x')" status`,
		"git diff --output=README.md", "find . -name logs -execdir touch x +", "gh pr checks 42 | head -n 5",
		"git checkout status", "git restore status", "git tag list", "git branch logs", "git clean -fdx status",
		"curl -XPOST https://hooks.example.com/deploy status", "curl -dstate=closed https://api.example.com/issues/1 list",
		"wget status", "tar -xf a.tar status", "unlink status", "pkill status", "kubectl get pods -oREADME.md",
		"kubectl delete pods app", "gh pr merge 42", "gh pr checks 42 --watch", "git log -5", "docker logs -f app",
		"systemctl restart app", "env git status", "systemctl show app -p Environment", "docker inspect db"} {
		if parkWatchReviewable(command) {
			t.Errorf("%q must stay the owner's", command)
		}
	}
}
