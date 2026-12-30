package modelpool

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// stoppedChoiceRecorder records the single record write SaveStoppedSettings makes.
type stoppedChoiceRecorder struct {
	calls       int
	id          string
	cwd         string
	had         bool
	mode        string
	prevMode    string
	effort      string
	reqModel    string
	storedModel string
	modeAt      int64
}

func (r *stoppedChoiceRecorder) SaveStoppedChoice(id, cwd string, had bool, mode, prevMode, effort, requestedModel, storedModel string, modeAt int64) bool {
	r.calls++
	r.id, r.cwd, r.had = id, cwd, had
	r.mode, r.prevMode, r.effort = mode, prevMode, effort
	r.reqModel, r.storedModel, r.modeAt = requestedModel, storedModel, modeAt
	return true
}

type fakeStoppedPort struct {
	validID        bool
	assistant      bool
	runtimeAssist  bool
	guest          bool
	outsideClaude  bool
	externalCodex  bool
	hasCodexPath   bool
	hasTraexPath   bool
	runtimeKnown   bool
	switchErr      error
	stateAvail     bool
	hasState       bool
	state          StoppedState
	launcherOK     bool
	transcriptPath string
	transcriptCwd  string
	sessionCwd     string
	resolveModel   func(launcher, model string) (string, error)
	prevMode       string
	prevEffort     string
	pickedModel    string
	nowNano        int64
	choice         stoppedChoiceRecorder
	clearedModel   bool
	notedModel     string
	followedMode   string
	notified       int
}

func (f *fakeStoppedPort) ValidID(string) bool                    { return f.validID }
func (f *fakeStoppedPort) IsAssistantSession(string) bool         { return f.assistant }
func (f *fakeStoppedPort) IsRuntimeAssistant(string) bool         { return f.runtimeAssist }
func (f *fakeStoppedPort) IsGuest(string) bool                    { return f.guest }
func (f *fakeStoppedPort) OutsideClaude(string) bool              { return f.outsideClaude }
func (f *fakeStoppedPort) ExternalCodex(string) bool              { return f.externalCodex }
func (f *fakeStoppedPort) HasCodexPath(string) bool               { return f.hasCodexPath }
func (f *fakeStoppedPort) HasTraexPath(string) bool               { return f.hasTraexPath }
func (f *fakeStoppedPort) RuntimeBelongsOrKnown(string) bool      { return f.runtimeKnown }
func (f *fakeStoppedPort) SwitchingRefusal(string) error          { return f.switchErr }
func (f *fakeStoppedPort) StateAvailable() bool                   { return f.stateAvail }
func (f *fakeStoppedPort) AwaitStateLoaded(context.Context) error { return nil }
func (f *fakeStoppedPort) StateGet(string) (StoppedState, bool)   { return f.state, f.hasState }
func (f *fakeStoppedPort) StoppedLauncherOK(string) bool          { return f.launcherOK }
func (f *fakeStoppedPort) TranscriptPath(string) string           { return f.transcriptPath }
func (f *fakeStoppedPort) TranscriptCwd(string) string            { return f.transcriptCwd }
func (f *fakeStoppedPort) SessionCwd(string) string               { return f.sessionCwd }
func (f *fakeStoppedPort) ValidateModes(mode, effort string) error {
	return ValidateModeEffort(mode, effort)
}
func (f *fakeStoppedPort) ModelCommand(string) error        { return nil }
func (f *fakeStoppedPort) IsDefaultAlias(model string) bool { return model == "default" }
func (f *fakeStoppedPort) ResolveModel(_ context.Context, launcher, model string) (string, error) {
	if f.resolveModel != nil {
		return f.resolveModel(launcher, model)
	}
	return model, nil
}
func (f *fakeStoppedPort) ModesOf(string) (string, string)  { return f.prevMode, f.prevEffort }
func (f *fakeStoppedPort) PickedModel(string) string        { return f.pickedModel }
func (f *fakeStoppedPort) NowNano() int64                   { return f.nowNano }
func (f *fakeStoppedPort) SetRestartCleared(string)         {}
func (f *fakeStoppedPort) NoteModes(string, string, string) {}
func (f *fakeStoppedPort) ClearMemoryModel(string)          { f.clearedModel = true }
func (f *fakeStoppedPort) NoteModel(_ string, m string)     { f.notedModel = m }
func (f *fakeStoppedPort) FollowResumeMode(_ string, m string) {
	f.followedMode = m
}
func (f *fakeStoppedPort) ForgetOfflineScan()  {}
func (f *fakeStoppedPort) NotifySessions()     { f.notified++ }
func (f *fakeStoppedPort) Logf(string, ...any) {}

func TestStoppedChoiceEngine(t *testing.T) {
	base := func() *fakeStoppedPort {
		return &fakeStoppedPort{
			validID: true, stateAvail: true, hasState: true,
			state: NewStoppedState("claude", "claude-opus-4-6"), launcherOK: true,
			prevMode: "default", nowNano: 42,
		}
	}

	t.Run("mode change writes once and follows the resume command", func(t *testing.T) {
		p := base()
		saved, changed, err := SaveStoppedSettings(context.Background(), p, &p.choice, "sid-a", "default", proto.ModeBypass, "high")
		if err != nil || !saved || !changed {
			t.Fatalf("Save = (%v,%v,%v), want true/true/nil", saved, changed, err)
		}
		if p.choice.calls != 1 || p.choice.mode != proto.ModeBypass || p.choice.prevMode != "default" || p.choice.effort != "high" || p.choice.storedModel != "" {
			t.Fatalf("choice = %+v", p.choice)
		}
		if !p.clearedModel || p.followedMode != proto.ModeBypass || p.notified != 1 {
			t.Fatalf("cleared=%v follow=%q notified=%d", p.clearedModel, p.followedMode, p.notified)
		}
	})

	t.Run("same values report unchanged but still commit once", func(t *testing.T) {
		p := base()
		saved, changed, err := SaveStoppedSettings(context.Background(), p, &p.choice, "sid-a", "", "default", "")
		if err != nil || !saved || changed {
			t.Fatalf("Save = (%v,%v,%v), want true/false/nil", saved, changed, err)
		}
		if p.choice.calls != 1 || p.choice.mode != "default" {
			t.Fatalf("choice = %+v", p.choice)
		}
	})

	t.Run("a choice is compared with what the conversation has now", func(t *testing.T) {
		for _, c := range []struct {
			name, model, effort, stored string
			changed                     bool
		}{
			{"the picked model again, not the recorded one", "picked-model", "", "picked-model", false},
			{"the recorded model, which another was picked over", "claude-opus-4-6", "", "claude-opus-4-6", true},
			{"a name for the picked model", "alias", "", "picked-model", false},
			{"the launcher's default", "default", "", "", true},
			{"another effort", "", "high", "", true},
			{"the same effort", "", "low", "", false},
		} {
			p := base()
			p.state, p.prevEffort, p.pickedModel = NewStoppedState("gw", "claude-opus-4-6"), "low", "picked-model"
			p.resolveModel = func(_, model string) (string, error) {
				if model == "alias" {
					return "picked-model", nil
				}
				return model, nil
			}
			saved, changed, err := SaveStoppedSettings(context.Background(), p, &p.choice, "sid-a", c.model, "", c.effort)
			if err != nil || !saved || changed != c.changed {
				t.Fatalf("%s: saved %v, changed %v, want %v: %v", c.name, saved, changed, c.changed, err)
			}
			if got := p.choice; got.calls != 1 || got.reqModel != c.model || got.storedModel != c.stored || got.effort != c.effort || got.modeAt != p.nowNano {
				t.Fatalf("%s: recorded %+v", c.name, got)
			}
		}
	})

	t.Run("unresolved model writes nothing", func(t *testing.T) {
		p := base()
		p.state = NewStoppedState("gw", "route/prev")
		p.resolveModel = func(string, string) (string, error) {
			return "", &rpc.Error{Code: "assistant_model_unresolved", Message: "unmapped"}
		}
		saved, changed, err := SaveStoppedSettings(context.Background(), p, &p.choice, "sid-a", "opus", "", "")
		if err == nil || saved || changed || p.choice.calls != 0 {
			t.Fatalf("expected refusal, got saved=%v changed=%v choice=%d err=%v", saved, changed, p.choice.calls, err)
		}
	})

	t.Run("no row creates from transcript cwd once", func(t *testing.T) {
		p := &fakeStoppedPort{validID: true, stateAvail: true, transcriptPath: "/tmp/t.jsonl", transcriptCwd: "/work/ext", nowNano: 99}
		saved, changed, err := SaveStoppedSettings(context.Background(), p, &p.choice, "sid-a", "", proto.ModeBypass, "high")
		if err != nil || !saved || !changed {
			t.Fatalf("Save = (%v,%v,%v)", saved, changed, err)
		}
		if p.choice.calls != 1 || p.choice.had || p.choice.cwd != "/work/ext" {
			t.Fatalf("choice = %+v", p.choice)
		}
	})

	t.Run("unknown session writes nothing", func(t *testing.T) {
		p := &fakeStoppedPort{validID: true, stateAvail: true}
		saved, changed, err := SaveStoppedSettings(context.Background(), p, &p.choice, "sid-b", "", proto.ModeBypass, "")
		if err != nil || saved || changed || p.choice.calls != 0 {
			t.Fatalf("unknown = (%v,%v,%v) choice=%d", saved, changed, err, p.choice.calls)
		}
	})
}
