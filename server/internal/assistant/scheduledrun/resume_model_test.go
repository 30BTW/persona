package scheduledrun

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type testPick struct {
	machine string
	pick    proto.ModelPick
}

func (p testPick) ProtoPick() *proto.ModelPick { return &p.pick }

// testPicks keeps picks by session id, each for one computer, as models.Component.ModelPickOf reads them.
type testPicks map[string]testPick

func (b testPicks) ModelPickOf(_ context.Context, machine, sid string) (testPick, bool) {
	p, ok := b[sid]
	return p, ok && p.machine == machine
}

// A routine that names no model resumes its conversation on the model picked for it, not the launcher's default;
// a routine that names one keeps its own. Effort follows the same order.
func TestResumeBindingPrefersTaskThenConversationPick(t *testing.T) {
	pinned := proto.ModelPick{Launcher: "claude", Model: "pinned-model", Effort: "medium"}
	bare := assistantwire.ModelBinding{Provider: "launcher.claude"}
	for _, tc := range []struct {
		name     string
		run      assistantwire.ModelBinding
		override assistantwire.ModelBinding
		pick     proto.ModelPick
		want     assistantwire.ModelBinding
	}{
		{"no task model follows the pick", bare, assistantwire.ModelBinding{}, pinned,
			assistantwire.ModelBinding{Provider: "launcher.claude", Model: "pinned-model", Effort: "medium"}},
		{"pick over an inherited default", assistantwire.ModelBinding{Provider: "launcher.claude", Model: "default-model", Effort: "low"}, assistantwire.ModelBinding{}, pinned,
			assistantwire.ModelBinding{Provider: "launcher.claude", Model: "pinned-model", Effort: "medium"}},
		{"task model wins", assistantwire.ModelBinding{Provider: "launcher.claude", Model: "task-model", Effort: "high"},
			assistantwire.ModelBinding{Model: "task-model", Effort: "high"}, pinned,
			assistantwire.ModelBinding{Provider: "launcher.claude", Model: "task-model", Effort: "high"}},
		{"task model without effort leaves the pick's effort for another model", assistantwire.ModelBinding{Provider: "launcher.claude", Model: "task-model"},
			assistantwire.ModelBinding{Model: "task-model"}, pinned,
			assistantwire.ModelBinding{Provider: "launcher.claude", Model: "task-model"}},
		{"task effort only takes the pick's model", assistantwire.ModelBinding{Provider: "launcher.claude", Effort: "high"},
			assistantwire.ModelBinding{Effort: "high"}, pinned,
			assistantwire.ModelBinding{Provider: "launcher.claude", Model: "pinned-model", Effort: "high"}},
		{"effort-only pick", assistantwire.ModelBinding{Provider: "launcher.claude", Model: "default-model"}, assistantwire.ModelBinding{},
			proto.ModelPick{Launcher: "claude", Effort: "xhigh"},
			assistantwire.ModelBinding{Provider: "launcher.claude", Model: "default-model", Effort: "xhigh"}},
		{"pick for another launcher is left alone", bare, assistantwire.ModelBinding{},
			proto.ModelPick{Launcher: "codex", Model: "other-model", Effort: "high"}, bare},
	} {
		t.Run(tc.name, func(t *testing.T) {
			picks := testPicks{"own-chat": {machine: "mac", pick: tc.pick}}
			if got := ResumeBinding(t.Context(), picks, "mac", "own-chat", "claude", tc.run, tc.override); got != tc.want {
				t.Fatalf("ResumeBinding = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// Without a pick for the conversation on its computer, the run keeps the defaults it resolved.
func TestResumeBindingWithoutAPickKeepsTheResolvedDefaults(t *testing.T) {
	run := assistantwire.ModelBinding{Provider: "launcher.claude", Model: "default-model", Effort: "low"}
	picks := testPicks{
		"elsewhere":  {machine: "other", pick: proto.ModelPick{Launcher: "claude", Model: "elsewhere-model", Effort: "high"}},
		"other-chat": {machine: "mac", pick: proto.ModelPick{Launcher: "claude", Model: "unrelated-model"}},
	}
	for _, sid := range []string{"elsewhere", "unpicked"} {
		if got := ResumeBinding(t.Context(), picks, "mac", sid, "claude", run, assistantwire.ModelBinding{}); got != run {
			t.Fatalf("%s: ResumeBinding = %+v, want %+v", sid, got, run)
		}
	}
}
