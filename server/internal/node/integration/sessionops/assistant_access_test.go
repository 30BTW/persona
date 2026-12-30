package sessionops_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

// The assistant access queries are the value-only boundary of the package that
// owns the processes: from outside they return snapshots and comparable refs,
// never the process. These tests exercise them on a real
// headless Claude process started through the manager entry.

func startedAccessNode(t *testing.T) (*testNode, string) {
	t.Helper()
	n := startNode(t, nil)
	n.configure()
	id, _ := n.startClaude()
	n.until("the process is indexed", func() bool {
		_, ok := n.node.Assistants().Current(id)
		return ok
	})
	return n, id
}

func TestAssistantAccessSnapshotsRunningProcess(t *testing.T) {
	n, id := startedAccessNode(t)

	ref, ok := n.node.Assistants().Current(id)
	if !ok {
		t.Fatal("Current missed the registered session")
	}
	status := n.node.Assistants().Status(id)
	if !status.Registered || !status.Alive || status.Agent != "claude" {
		t.Fatalf("Status = %+v, want a live registered claude", status)
	}
	identity, ok := n.node.Assistants().Read(ref)
	if !ok {
		t.Fatal("Read lost the current ref")
	}
	if identity.ID != agentexec.SessionID(id) || identity.Agent != "claude" || identity.PID <= 0 || !identity.Alive {
		t.Fatalf("Identity = %+v, want the live claude session", identity)
	}
	if want := filepath.Join(os.Getenv("HOME"), ".persona", "assistant"); identity.Cwd != want {
		t.Fatalf("Cwd = %q, want %q", identity.Cwd, want)
	}
	roots := n.node.Assistants().PIDRoots()
	if !slices.ContainsFunc(roots, func(r agentexec.PIDRoot) bool {
		return r.PID == identity.PID && r.ID == agentexec.SessionID(id)
	}) {
		t.Fatalf("PIDRoots %+v do not name pid %d for %s", roots, identity.PID, id)
	}
	set, digest := n.node.Assistants().UpdateSet()
	if digest == "" {
		t.Fatal("UpdateSet digest is empty")
	}
	if !slices.Contains(set, ref) {
		t.Fatalf("UpdateSet %v does not contain the current ref", set)
	}
	if local, ok := n.node.Assistants().Local(id); !ok || local.ID != agentexec.SessionID(id) {
		t.Fatalf("Local(%q) = %+v, %v; want the session", id, local, ok)
	}
	if _, ok := n.node.Assistants().Local("no-such-provisional-key"); ok {
		t.Fatal("Local resolved an unknown key")
	}
	for _, provisional := range n.node.Assistants().ProvisionalIdentities() {
		if provisional.Identity().ID == agentexec.SessionID(id) {
			t.Fatalf("a Claude session has no provisional key, got %+v", provisional)
		}
	}
}

func TestAssistantAccessExitSignalAndStatusAfterClose(t *testing.T) {
	n, id := startedAccessNode(t)
	ref, ok := n.node.Assistants().Current(id)
	if !ok {
		t.Fatal("Current missed the session before close")
	}
	signal := ref.ExitSignal()
	if signal == nil {
		t.Fatal("ExitSignal returned nil for a live ref")
	}
	n.ask(closing, id, nil)
	select {
	case <-signal:
	case <-time.After(patience):
		t.Fatal("exit signal did not close after session.close")
	}
	if status := n.node.Assistants().Status(id); status.Registered && status.Alive {
		t.Fatalf("Status still reports the closed process alive: %+v", status)
	}
}

func TestAssistantAccessEmptyIndexAndZeroRefs(t *testing.T) {
	n := startNode(t, nil)
	n.configure()

	if _, ok := n.node.Assistants().Current("missing"); ok {
		t.Fatal("Current found a process in an empty node")
	}
	if _, ok := n.node.Assistants().Local("missing"); ok {
		t.Fatal("Local found a process in an empty node")
	}
	if status := n.node.Assistants().Status("missing"); status.Alive || status.Registered {
		t.Fatalf("Status = %+v for an unknown id", status)
	}
	if _, ok := n.node.Assistants().Read(nodeassistant.Ref{}); ok {
		t.Fatal("Read accepted the zero Ref")
	}
	if got := (nodeassistant.Ref{}).ExitSignal(); got != nil {
		t.Fatalf("ExitSignal(zero) = %v, want nil", got)
	}
	if got := n.node.Assistants().ProvisionalIdentities(); len(got) != 0 {
		t.Fatalf("Provisional = %+v, want none", got)
	}
	if roots := n.node.Assistants().PIDRoots(); len(roots) != 0 {
		t.Fatalf("PIDRoots = %+v, want none", roots)
	}
	if set, _ := n.node.Assistants().UpdateSet(); len(set) != 0 {
		t.Fatalf("UpdateSet on an empty node = %v, want no refs", set)
	}
}
