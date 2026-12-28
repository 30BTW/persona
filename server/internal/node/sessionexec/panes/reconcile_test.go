package panes

import "testing"

func TestForgetAliasesMatchesPane(t *testing.T) {
	type alias struct{ pane string }
	aliases := map[string]alias{
		"fallback": {pane: "orca:t1:l1"},
		"keep":     {pane: "orca:t2:l2"},
	}
	ForgetAliases(aliases, "orca:t1:l1", func(a alias) string { return a.pane })
	if _, ok := aliases["fallback"]; ok {
		t.Fatal("exited pane alias remains")
	}
	if _, ok := aliases["keep"]; !ok {
		t.Fatal("another pane's alias was removed")
	}
}
