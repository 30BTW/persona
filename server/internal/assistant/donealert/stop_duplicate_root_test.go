package donealert

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// The same completion must not push twice: a repeated Stop reply with no new prompt is the same turn end; a new prompt, different reply or no reply is new.
func TestStopDuplicate(t *testing.T) {
	b := &Book{}
	event := func(sid, name, sig string) {
		b.NoteHook("mac", sid, name, sig)
	}
	for _, step := range []struct {
		name string
		do   func()
		sid  string
		dup  bool
	}{
		{"a session without hooks", func() {}, "plain", false},
		{"the first Stop", func() { event("s1", "Stop", "aaaa") }, "s1", false},
		{"the same Stop again", func() { event("s1", "Stop", "aaaa") }, "s1", true},
		{"another session is its own", func() { event("s2", "Stop", "aaaa") }, "s2", false},
		{"the same reply after a new prompt", func() { event("s1", "UserPromptSubmit", ""); event("s1", "Stop", "aaaa") }, "s1", false},
		{"and again", func() {}, "s1", true},
		{"a different reply", func() { event("s1", "Stop", "bbbb") }, "s1", false},
		{"a Stop with no reply is never held back", func() { event("s1", "Stop", "") }, "s1", false},
		{"nor again", func() {}, "s1", false},
	} {
		step.do()
		if got := b.FinishedDuplicate("mac", proto.Session{SessionID: step.sid}); got != step.dup {
			t.Errorf("%s: duplicate %v, want %v", step.name, got, step.dup)
		}
	}
}
