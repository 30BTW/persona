package rulebooks

import (
	"context"
	"slices"
	"testing"
)

type callerHost struct{ leaderHost }

func (callerHost) MainConversation(context.Context) string { return "main-1" }

func TestCallerRoles(t *testing.T) {
	h := callerHost{leaderHost{
		kept:    &leaderKept{},
		leaders: map[string]bool{"lead-1": true, "solo": true, "alpha": true, "ended": true, "missing": true},
		directions: map[string]leaderDirection{
			"lead-1": {"alpha", true}, "solo": {"", true}, "alpha": {"alpha", true}, "ended": {"beta", false},
		},
	}}
	c := &Component{host: h}
	for session, want := range map[string][]string{
		"main-1": {"main"}, "lead-1": {"leader", "leader:lead-1", "leader:alpha"},
		"solo": {"leader", "leader:solo"}, "alpha": {"leader", "leader:alpha"},
		"ended": nil, "missing": nil, "side": nil, "": nil, " main-1": nil, "main-1 ": nil,
		"machine/main-1": nil, "machine/lead-1": nil, "/lead-1": nil, "lead-1\t": nil, "Main-1": nil,
	} {
		if got := c.CallerRoles(t.Context(), session); !slices.Equal(got, want) {
			t.Errorf("roles for %q = %v, want %v", session, got, want)
		}
	}
}
