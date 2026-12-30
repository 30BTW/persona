package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/keyqueue"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

var errGuestMode = errors.New("a guest stays in the default mode")

// settingsLog is a conversation's record, with everything that happened to it and to its process in order.
type settingsLog struct {
	did          []string
	mode, effort string
	guest        bool
	replaced     bool
	refused      map[string]string // the reason Claude gives, by request
	silent       bool              // the process ends instead of answering
	pickErr      error
	blocked      bool
	p            *Process
}

func (l *settingsLog) note(format string, args ...any) {
	l.did = append(l.did, fmt.Sprintf(format, args...))
}

func (l *settingsLog) WantedModes(string, *Process) (string, string) { return l.mode, l.effort }
func (l *settingsLog) CheckGuest(_ *Process, mode string) (bool, error) {
	if l.guest && mode != "" && mode != proto.ModeDefault {
		return true, errGuestMode
	}
	return l.guest, nil
}
func (l *settingsLog) KeepConfirmed(_ *Process, mode, effort string, explicit bool) bool {
	if l.replaced {
		return false
	}
	l.note("confirmed %s%s explicit=%t", mode, effort, explicit)
	return true
}
func (l *settingsLog) KeepModes(_, mode, effort string, explicit bool) {
	l.note("next %s/%s explicit=%t", mode, effort, explicit)
}
func (l *settingsLog) PreservePlanThen(string, string, string) {}
func (l *settingsLog) SetAutoDegraded(string, bool)            {}
func (l *settingsLog) ApplyCodexPick(context.Context, string, string, string) error {
	return l.pickErr
}
func (l *settingsLog) StopIdle(string, *Process, bool) (stopped, replaced bool) {
	l.note("stop if idle")
	return false, l.replaced
}
func (l *settingsLog) EffortFingerprint(*Process, string, modelswitch.Execution) string { return "" }
func (l *settingsLog) NotifySettings(*Process)                                          { l.note("told") }
func (l *settingsLog) BarsCodexMode(context.Context, modelswitch.Execution) bool        { return false }
func (l *settingsLog) EditBlocked(string) bool                                          { return l.blocked }
func (l *settingsLog) RetryEdit()                                                       { l.note("retry") }

// Write is Claude's input: it answers every request, or ends.
func (l *settingsLog) Write(b []byte) (int, error) {
	var line struct {
		RequestID string `json:"request_id"`
		Request   struct {
			Subtype, Mode string
			Settings      map[string]any
		}
	}
	if err := json.Unmarshal(b, &line); err != nil {
		return 0, err
	}
	asked := line.Request.Mode
	if level, ok := line.Request.Settings["effortLevel"]; ok {
		asked = fmt.Sprint(level)
	}
	l.note("asked %s", asked)
	if l.silent {
		close(l.p.exitCh)
		return len(b), nil
	}
	answer := agentexec.ControlResponse{RequestID: agentexec.ControlRequestID(line.RequestID), Subtype: "success"}
	if reason := l.refused[line.Request.Subtype]; reason != "" {
		answer.Subtype, answer.Error = "error", agentexec.ControlError(reason)
	}
	l.p.ControlResponse(answer)
	return len(b), nil
}
func (l *settingsLog) Close() error { return nil }

func (l *settingsLog) claude(start agentexec.ProcessStart) *Process {
	start.ID, start.Agent, start.Stdin = "chat", "claude", l
	l.p = newProcess(start)
	l.p.WatchedOn(nil, nil, false)
	return l.p
}

// Each setting is recorded only once Claude confirmed it, the mode before the effort, and a failure says so even
// when the setting before it was taken.
func TestSettingsAreRecordedAsConfirmed(t *testing.T) {
	low := agentexec.ProcessStart{Mode: "default", Effort: "low"}
	for name, tc := range map[string]struct {
		log          settingsLog
		mode, effort string
		want         []string
		failed       string // refused, unconfirmed or guest
	}{
		"both": {mode: "plan", effort: "high",
			want: []string{"asked plan", "confirmed plan explicit=true", "asked high", "confirmed high explicit=false", "told"}},
		"auto clears the effort": {effort: modelpool.EffortAuto,
			want: []string{"asked <nil>", "confirmed auto explicit=false", "told"}},
		"nothing to ask for": {mode: "default", effort: "low",
			want: []string{"confirmed default explicit=true", "confirmed low explicit=false", "told"}},
		"the effort refused after the mode": {log: settingsLog{refused: map[string]string{"apply_flag_settings": "no"}}, mode: "plan", effort: "high",
			want: []string{"asked plan", "confirmed plan explicit=true", "asked high", "confirmed low explicit=false", "told"}, failed: "refused"},
		"the mode refused": {log: settingsLog{refused: map[string]string{"set_permission_mode": "no"}}, mode: "plan", effort: "high",
			want: []string{"asked plan", "confirmed default explicit=false", "confirmed low explicit=false", "told"}, failed: "refused"},
		"no answer": {log: settingsLog{silent: true}, mode: "plan",
			want: []string{"asked plan", "confirmed default explicit=false", "told"}, failed: "unconfirmed"},
		"another process has the conversation": {log: settingsLog{replaced: true}, mode: "plan", effort: "high",
			want: []string{"asked plan", "told"}, failed: "unconfirmed"},
		"a guest": {log: settingsLog{guest: true}, mode: "acceptEdits",
			want: []string{"told"}, failed: "guest"},
		"bypass waits for a new process": {mode: proto.ModeBypass, effort: "high",
			want: []string{"next bypassPermissions/ explicit=true", "stop if idle", "asked high", "confirmed high explicit=false", "told"}},
	} {
		t.Run(name, func(t *testing.T) {
			log := tc.log
			p := log.claude(low)
			err := NewSettingsEdit("chat", p, tc.mode, tc.effort, "claude").AtOnce(t.Context(), &log)
			failed := ""
			switch {
			case errors.Is(err, errGuestMode):
				failed = "guest"
			case ControlUnconfirmed(err):
				failed = "unconfirmed"
			case err != nil:
				failed = "refused"
			}
			if failed != tc.failed || p.Stopped() != (failed == "unconfirmed") {
				t.Fatalf("answer %q (%v), want %q; stopped %t", failed, err, tc.failed, p.Stopped())
			}
			if !slices.Equal(log.did, tc.want) {
				t.Fatalf("did %q, want %q", log.did, tc.want)
			}
		})
	}
}

// Before a message a process gets the recorded settings, a guest never more than the default mode.
func TestSyncSettingsAsksForTheRecordedOnes(t *testing.T) {
	for name, tc := range map[string]struct {
		log   settingsLog
		model modelswitch.Execution
		want  []string
	}{
		"recorded":            {log: settingsLog{mode: "plan", effort: "high"}, want: []string{"asked plan", "confirmed plan explicit=false", "asked high", "confirmed high explicit=false"}},
		"a guest":             {log: settingsLog{mode: proto.ModeBypass, guest: true}, want: []string{"asked default", "confirmed default explicit=false"}},
		"the turn's effort":   {log: settingsLog{effort: "high"}, model: modelswitch.Execution{UseEffort: true, Effort: "max"}, want: []string{"asked max", "confirmed max explicit=false"}},
		"the turn names none": {log: settingsLog{effort: "high"}, model: modelswitch.Execution{UseEffort: true}, want: []string{"asked <nil>", "confirmed auto explicit=false"}},
	} {
		t.Run(name, func(t *testing.T) {
			log := tc.log
			p := log.claude(agentexec.ProcessStart{Mode: "acceptEdits", Effort: "low"})
			p.model = tc.model
			if err := p.SyncSettings(t.Context(), &log); err != nil || !slices.Equal(log.did, tc.want) {
				t.Fatalf("did %q, %v, want %q", log.did, err, tc.want)
			}
		})
	}
}

// An edit that comes during a start, a recovery or an approval changes nothing yet, and a refused one leaves the
// conversation free.
func TestSettingsEditWaitsForTheIdleConversation(t *testing.T) {
	var life keyqueue.Queue
	log := &settingsLog{pickErr: errors.New("runtime denied the edit")}
	apply := func() (string, error) {
		log.did = nil
		return NewSettingsEdit("chat", nil, proto.ModeBypass, "high", "codex").AtBoundary(t.Context(), log, &life, log)
	}
	unlock, _ := life.TryTake("chat")
	kind, err := apply()
	unlock()
	if kind != "queued" || err != nil || !slices.Equal(log.did, []string{"retry"}) {
		t.Fatalf("during recovery: %q, %v, did %q", kind, err, log.did)
	}
	log.blocked = true
	if kind, err := apply(); kind != "queued" || err != nil || !slices.Equal(log.did, []string{"retry"}) {
		t.Fatalf("during approval: %q, %v, did %q", kind, err, log.did)
	}
	log.blocked = false
	if kind, err := apply(); kind != "" || !errors.Is(err, log.pickErr) || len(log.did) != 0 {
		t.Fatalf("after refusal: %q, %v, did %q", kind, err, log.did)
	}
	log.pickErr = nil
	if kind, err := apply(); kind != "resume" || err != nil || !slices.Equal(log.did, []string{"next bypassPermissions/high explicit=true"}) {
		t.Fatalf("once idle: %q, %v, did %q", kind, err, log.did)
	}
	if release, ok := life.TryTake("chat"); !ok {
		t.Fatal("an edit left the conversation locked")
	} else {
		release()
	}
}
