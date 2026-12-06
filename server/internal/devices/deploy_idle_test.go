package devices

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// An automatic update of a node that cannot hand over (a non-resident `personad node --stdio` over ssh) waits until
// nothing on the machine is at work: the upload and the reconnect that restarts the node would otherwise cut its
// Agents off mid-turn (#23086). A manual Redeploy still goes at once.

var busyRows = []proto.Session{{SessionID: "s1", State: proto.StateWorking, Status: proto.StatusWorking}}

// busyStdioMachine connects an ssh machine whose non-resident node runs another build than the hub's and has an Agent
// at work. The manager asks a busy node again after a millisecond, so the wait shows in the node's sessions.list calls.
func busyStdioMachine(t *testing.T, ctx context.Context, auto bool) (*Devices, *Machine, *buildNode, string) {
	t.Helper()
	hubNodeBinary(t, "linux", "amd64", "hub-build") // builds the binary with the go tool, before fakeSSH replaces PATH
	calls := fakeSSH(t)
	d := newTestDevices(t)
	d.mu.Lock()
	d.cfg.HubVersion = "hub-build"
	d.cfg.AutoUpdateNodes = auto
	d.ctx = ctx // the manager's context: the deployment runs under it
	d.mu.Unlock()
	n := &buildNode{
		info: proto.NodeInfo{Hostname: "box", OS: "linux", Arch: "amd64", Version: "old-build"},
		rows: busyRows,
	}
	m := newMachine(d, MachineConfig{ID: "box", Name: "box", Kind: "ssh", SSHHost: "box.invalid"})
	m.deployRetry = time.Millisecond
	m.dialNode = n.dial
	d.addEntry(m)
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.run(runCtx) }()
	t.Cleanup(func() { cancel(); <-done })
	eventually(t, 5*time.Second, "box connected", func() bool { return m.reachable() && n.seen("sessions.list") > 0 })
	m.mu.Lock()
	linked := m.rpcDeploymentLocked()
	m.mu.Unlock()
	if linked {
		t.Fatal("the fixture must exercise the non-RPC ssh deploy")
	}
	return d, m, n, calls
}

func deployState(m *Machine) (deploying bool, phase string, handoff bool, deployErr string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.deploying, m.deployPhase, m.updateHandoff, m.deployErr
}

func (n *buildNode) setRows(rows []proto.Session) {
	n.mu.Lock()
	n.rows = rows
	n.mu.Unlock()
}

// waitAskedAgain waits until the node has been asked whether it is idle three more times, or something was sent over
// ssh: the machine is then either held by the gate or already being restarted.
func waitAskedAgain(t *testing.T, n *buildNode, calls string) {
	t.Helper()
	base := n.seen("sessions.list")
	eventually(t, 5*time.Second, "the busy node asked again or the build sent", func() bool {
		return len(sshCalls(t, calls)) > 0 || n.seen("sessions.list") >= base+3
	})
}

func deployRecord(t *testing.T, d *Devices, m *Machine) (nodeDeployRecord, bool) {
	t.Helper()
	var record nodeDeployRecord
	found, err := d.opts.Store.(*memStore).Setting(context.Background(), m.deployRecordKey(), &record)
	if err != nil {
		t.Fatal(err)
	}
	return record, found
}

func TestAutoUpdateOfBusyStdioNodeWaitsForIdle(t *testing.T) {
	d, m, n, calls := busyStdioMachine(t, context.Background(), true)
	eventually(t, 5*time.Second, "the automatic update started", func() bool {
		deploying, _, _, _ := deployState(m)
		return deploying || len(sshCalls(t, calls)) > 0
	})
	waitAskedAgain(t, n, calls)
	if got := len(sshCalls(t, calls)); got != 0 {
		t.Fatalf("the build was sent while an Agent worked (%d ssh calls)", got)
	}
	deploying, phase, handoff, _ := deployState(m)
	if !deploying || phase != "waiting_idle" {
		t.Fatalf("busy machine: deploying=%v phase=%q, want waiting_idle", deploying, phase)
	}
	if handoff {
		t.Fatal("waiting for idle paused new headless turns")
	}
	if _, found := deployRecord(t, d, m); found {
		t.Fatal("an update still waiting recorded an outcome")
	}

	// The fleet update does not wait on a machine whose work goes on.
	fleet := make(chan struct{})
	go func() { defer close(fleet); d.updateNodes(context.Background()) }()
	select {
	case <-fleet:
	case <-time.After(10 * time.Second):
		t.Fatal("updateNodes held on a machine waiting for idle")
	}

	// Idle now: the build goes, and its outcome is kept (this fake ssh refuses, so it is a failure).
	n.setRows(nil)
	eventually(t, 5*time.Second, "the build sent once idle", func() bool { return len(sshCalls(t, calls)) > 0 })
	eventually(t, 5*time.Second, "the outcome kept", func() bool {
		record, found := deployRecord(t, d, m)
		return found && record.Target == "hub-build"
	})
	if record, _ := deployRecord(t, d, m); record.State != "failed" {
		t.Fatalf("record after an install the fake ssh refused: %+v", record)
	}
	if got := len(sshCalls(t, calls)); got != 1 {
		t.Fatalf("ssh called %d times, want 1", got)
	}
}

// A manual Redeploy is not held: the owner chose to restart the node now.
func TestManualRedeployOfBusyStdioNodeGoesAtOnce(t *testing.T) {
	d, _, n, calls := busyStdioMachine(t, context.Background(), false)
	before := n.seen("sessions.list")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := d.Redeploy(ctx, "box"); err == nil {
		t.Fatal("the fake ssh refuses every install, Redeploy reported success")
	}
	if got := len(sshCalls(t, calls)); got != 1 {
		t.Fatalf("Redeploy of a busy machine called ssh %d times, want 1", got)
	}
	if got := n.seen("sessions.list"); got > before+1 {
		t.Fatalf("Redeploy waited for idle: sessions.list asked %d times", got-before)
	}
}

// A manual Redeploy that joins an automatic update waiting for idle makes it go at once.
func TestManualRedeployPromotesAutoUpdateWaitingForIdle(t *testing.T) {
	d, m, n, calls := busyStdioMachine(t, context.Background(), true)
	eventually(t, 5*time.Second, "the automatic update started", func() bool {
		deploying, _, _, _ := deployState(m)
		return deploying || len(sshCalls(t, calls)) > 0
	})
	waitAskedAgain(t, n, calls)
	if got := len(sshCalls(t, calls)); got != 0 {
		t.Fatalf("the build was sent while an Agent worked (%d ssh calls)", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := d.Redeploy(ctx, "box"); err == nil {
		t.Fatal("the fake ssh refuses every install, Redeploy reported success")
	}
	if got := len(sshCalls(t, calls)); got != 1 {
		t.Fatalf("ssh called %d times, want 1", got)
	}
	if deploying, _, _, deployErr := deployState(m); deploying || deployErr == "" {
		t.Fatalf("after Redeploy: deploying=%v err=%q", deploying, deployErr)
	}
}

// A wait the hub gives up (here it shuts down) ends the run and records nothing, so the next connection or fleet
// update sends the same build again.
func TestAutoUpdateWaitingForIdleEndsOnShutdownWithoutRecord(t *testing.T) {
	ctx, shutdown := context.WithCancel(context.Background())
	defer shutdown()
	d, m, n, calls := busyStdioMachine(t, ctx, true)
	eventually(t, 5*time.Second, "the automatic update started", func() bool {
		deploying, _, _, _ := deployState(m)
		return deploying || len(sshCalls(t, calls)) > 0
	})
	waitAskedAgain(t, n, calls)
	shutdown()
	eventually(t, 5*time.Second, "the run ended", func() bool {
		deploying, _, _, _ := deployState(m)
		return !deploying
	})
	if got := len(sshCalls(t, calls)); got != 0 {
		t.Fatalf("the build was sent while an Agent worked (%d ssh calls)", got)
	}
	if record, found := deployRecord(t, d, m); found {
		t.Fatalf("a deferred update recorded %+v", record)
	}
	if _, _, _, deployErr := deployState(m); deployErr != "" {
		t.Fatalf("a deferred update shows an error: %q", deployErr)
	}
}
