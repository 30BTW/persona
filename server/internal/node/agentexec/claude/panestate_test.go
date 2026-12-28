package claude

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestClaudeDesktopUsesProcessCompactionBudget(t *testing.T) {
	s := proto.Session{ContextTokens: 180000, ContextWindow: 1000000}
	SetClaudeProcessWindow(&s, map[string]string{"CLAUDE_CODE_AUTO_COMPACT_WINDOW": "500000", "CLAUDE_CODE_MAX_CONTEXT_TOKENS": "1000000"})
	if s.ContextWindow != 500000 || s.ContextTokens != 180000 {
		t.Fatal(s.ContextWindow, s.ContextTokens)
	}
	SetClaudeProcessWindow(&s, nil)
	if s.ContextWindow != 500000 {
		t.Fatal("unknown override erased the budget")
	}
}

func TestPaneTitles(t *testing.T) {
	for _, c := range []struct {
		title            string
		spinner, waiting bool
	}{
		{"◐ fix", true, false}, {"◓ fix", true, false}, {" ⠋ fix", true, false},
		{"✳ fix", false, true}, {"fix ◐", false, false}, {"fix ✳", false, false}, {"", false, false},
	} {
		if s, w := SpinnerTitle(c.title), WaitingTitle(c.title); s != c.spinner || w != c.waiting {
			t.Errorf("%q: spinner %v, waiting %v; want %v, %v", c.title, s, w, c.spinner, c.waiting)
		}
	}
}
