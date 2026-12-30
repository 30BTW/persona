package historyadapt

import (
	"testing"

	"github.com/nwverse/persona/server/internal/kb"
)

func TestEngineBridgeAuthorityNarrowing(t *testing.T) {
	p := newPairFeeds(t, t.TempDir(), 4, 2, &pairFeed{chats: []*pairChat{datedChat("a", "group", true)}, searches: true})
	a := p.h.assets
	set := func(width int) {
		rule := p.sel.Messages.Rules[kb.RuleMine]
		rule.Context = &width
		p.sel.Messages.Rules[kb.RuleMine] = rule
	}
	check := func(want bool) {
		t.Helper()
		ok, err := a.Handoff(t.Context(), "source0", "owner", false, nil, 0)
		if ok != want || want && err != nil {
			t.Fatalf("handoff=%t err=%v, want %t", ok, err, want)
		}
	}
	check(true)
	set(2)
	check(true)
	if got := *p.sel.Messages.Rules[kb.RuleMine].Context; got != 2 {
		t.Fatal("mutated selection", got)
	}
	set(5)
	check(false)
	set(2)
	mentions := p.sel.Messages.Rules[kb.RuleMentions]
	mentions.IncludeAll = new(true)
	p.sel.Messages.Rules[kb.RuleMentions] = mentions
	check(false)
}
