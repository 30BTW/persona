package agy

import (
	"strings"
	"testing"
)

// Wrappers and aliases pick a remote project with --remote-agent --project <p>; a project that is no literal ID or
// name, or --project without --remote-agent, is not a launcher.
func TestFixedAgyArgsRemoteProject(t *testing.T) {
	for _, tc := range []struct {
		args []string
		ok   bool
	}{
		{[]string{"--remote-agent"}, true},
		{[]string{"--remote-agent", "--project", "my-project-1", "$@"}, true},
		{[]string{"--remote-agent", "--project=research.team:42", "--model", "m", "$@"}, true},
		{[]string{"--project", "my-project", "--remote-agent"}, true},
		{[]string{"--project", "my-project"}, false},
		{[]string{"--remote-agent", "--project"}, false},
		{[]string{"--remote-agent", "--project", "-x"}, false},
		{[]string{"--remote-agent", "--project", "$PROJECT"}, false},
		{[]string{"--remote-agent", "--project", "a b"}, false},
		{[]string{"--remote-agent", "--project", "p;rm"}, false},
		{[]string{"--remote-agent", "--project", "p`x`"}, false},
		{[]string{"--remote-agent", "--project", "_p"}, false},
		{[]string{"--remote-agent", "--project", strings.Repeat("p", 129)}, false},
		{[]string{"--remote-agent", "--project", "a", "--project", "b"}, false},
		{[]string{"--remote-agent", "--new-project"}, false},
		{[]string{"--remote-control"}, false},
	} {
		if got := FixedArgs(tc.args, true); got != tc.ok {
			t.Errorf("fixedAgyArgs(%q) = %v, want %v", tc.args, got, tc.ok)
		}
	}
}
