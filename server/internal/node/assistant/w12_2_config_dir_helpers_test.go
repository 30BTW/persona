package assistant

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
)

func TestStartedOnAgentSDK(t *testing.T) {
	dir := t.TempDir()
	read := 64 << 10
	sdk, cli := `"entrypoint":"sdk-ts"`, `"entrypoint":"sdk-cli"`
	for name, c := range map[string]struct {
		text string
		want bool
	}{
		"the CLI's":               {`{` + cli + `}` + "\n" + `{` + sdk + `}` + "\n", false},
		"the SDK's":               {`{` + sdk + `}` + "\n" + `{` + cli + `}` + "\n", true},
		"after lines without one": {`{"type":"summary"}` + "\n" + `{` + sdk + `}` + "\n", true},
		"past the first read":     {`{"type":"user","text":"` + strings.Repeat("x", 2*read) + `",` + sdk + `}` + "\n", true},
		"its key cut by a read":   {strings.Repeat("x", read-10) + sdk + "\n", true},
		"its value cut by a read": {strings.Repeat("x", read-len(`"entrypoint":"`)-2) + sdk + "\n", true},
		"none":                    {`{"type":"summary"}` + "\n", false},
	} {
		p := filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".jsonl")
		if err := os.WriteFile(p, []byte(c.text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := StartedOnAgentSDK(p, claude.ReadFirstEntrypoint, claude.FirstEntrypointReach); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	if StartedOnAgentSDK("", claude.ReadFirstEntrypoint, claude.FirstEntrypointReach) {
		t.Error("empty path reported the SDK")
	}
	if StartedOnAgentSDK(filepath.Join(dir, "missing.jsonl"), claude.ReadFirstEntrypoint, claude.FirstEntrypointReach) {
		t.Error("missing transcript was started on the SDK")
	}
}
