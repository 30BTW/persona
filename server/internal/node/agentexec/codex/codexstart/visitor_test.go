package codexstart

import (
	"slices"
	"testing"
)

func TestVisitorServerArgs(t *testing.T) {
	args, err := visitorServerArgs([]byte(`[{"name":"personal"},{"name":"persona"}]`))
	if err != nil || !slices.Equal(args, []string{"-c", "mcp_servers.personal.enabled=false"}) {
		t.Fatalf("inherited server restriction: %v %v", args, err)
	}
	for _, bad := range []string{"null", "bad", `[{}]`, `[{"name":"a.b"}]`} {
		if _, err := visitorServerArgs([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
