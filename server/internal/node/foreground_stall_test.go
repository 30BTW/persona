package node

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

func foregroundTestSession(at time.Time) proto.Session {
	return proto.Session{SessionID: "s1", PaneID: "w1:p1", Agent: "claude",
		Status: proto.StatusWorking, UpdatedAt: at, Rev: 100}
}

// Dialogs, approval overlays and background-terminal frames must not count as
// readable progressing screens; the watch itself lives in sessionexec/panes.
func TestForegroundScreenUsableInputs(t *testing.T) {
	claudeDialog, err := os.ReadFile("../screen/testdata/claude-2.1.316-danger-rm-120.txt")
	if err != nil {
		t.Fatal(err)
	}
	codexDialog, err := os.ReadFile("../screen/testdata/codex-0.163.0-exec-approval-120.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		agent string
		text  string
		want  bool
	}{
		{"claude", string(claudeDialog), false},
		{"codex", string(codexDialog), false},
		{"codex", "• Working (12s • esc to interrupt) · 1 background terminal running · /ps to view", false},
		{"claude", "✶ Thinking… (49s · ↓ 13 tokens)", true},
	} {
		if got := foregroundScreenUsable(tc.agent, tc.text); got != tc.want {
			t.Errorf("foregroundScreenUsable(%q) = %v, want %v", tc.agent, got, tc.want)
		}
	}
}

type foregroundReadOnlyHost struct {
	host.Host // any call other than Kind and Read fails the test
	calls     int
}

func (*foregroundReadOnlyHost) Kind() string { return host.Herdr }

func (h *foregroundReadOnlyHost) Read(_ context.Context, _ host.PaneRef, opts host.ReadOpts) (string, error) {
	h.calls++
	if opts.Source != "visible" || opts.ANSI {
		return "", errors.New("wrong pane read")
	}
	return "⠹ Working (30s)", nil
}

func TestForegroundStallProbeOnlyReadsPane(t *testing.T) {
	h := &foregroundReadOnlyHost{}
	n := Node{hosts: host.NewRegistry(h)}
	now := time.Now()
	rows := []proto.Session{foregroundTestSession(now)}
	n.foregroundStall.Observe(rows, now.Add(-30*time.Second), nil)
	probe := n.foregroundStall.Observe(rows, now, nil)
	if probe == nil {
		t.Fatal("missing probe")
	}
	n.captureForegroundStall(probe)
	if h.calls != 1 || n.foregroundStall.Observe(rows, now.Add(time.Second), nil) != nil {
		t.Fatal("probe did not make exactly one throttled read")
	}
}
