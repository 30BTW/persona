package export

import (
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"strings"
	"testing"
)

// Cover old stored stable rows before the next settlement pass. Check the written
// artifact so the tool index and skill rendering share the admission decision.
func TestToolSkillRequiresSupport(t *testing.T) {
	st := fixture()
	tool := st.Entries["t-0000000001"]
	tool.Count = 1
	dir := t.TempDir()
	skill := func() string {
		compile(t, st, dir, &echo{})
		return read(t, dir, "assistant/skills/enkeep-machines-and-tools/SKILL.md")
	}
	if strings.Contains(skill(), tool.Object) {
		t.Fatal("one tool result entered skill")
	}
	tool.Evidence = []entry.Evidence{{Source: entry.SrcAssistant, Authority: entry.AuthDirectSelfCorrection, Who: entry.WhoSelf, Role: "user", Quote: "Use the alternate reader"}}
	if !strings.Contains(skill(), tool.Object) {
		t.Fatal("direct user correction missing")
	}
	tool.Evidence = nil
	tool.Count = 2
	if !strings.Contains(skill(), tool.Object) {
		t.Fatal("independent observations missing")
	}
	tool.Fix = "Simply retry the same request."
	if strings.Contains(skill(), tool.Object) {
		t.Fatal("old unverified retry advice entered skill")
	}
}
