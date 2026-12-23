package devices

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestBundleManagedMachineSnapshotAndSkipsRawPush(t *testing.T) {
	d, m, u, _ := linkedDeployFixture(t, kindLink)
	d.opts.Store = newMemStore()

	m.mu.Lock()
	m.info = proto.NodeInfo{
		OS:               "darwin",
		Arch:             "arm64",
		Version:          "0.9.1",
		NodeUpdate:       false,
		NodeUpdateReason: "常驻 node 位于 macOS .app 应用包内，不能原地替换单个二进制文件：请更新或重新安装完整的 Persona Link.app",
		UpdateManagedBy:  proto.UpdateManagedByPersonaLinkApp,
		Capabilities:     []string{nodeproto.Sessions, nodeproto.MacBundleUpdate},
	}
	m.mu.Unlock()

	snap := m.snapshot()
	if snap.UpdateManagedBy != proto.UpdateManagedByPersonaLinkApp {
		t.Fatalf("snapshot().UpdateManagedBy = %q, want %q", snap.UpdateManagedBy, proto.UpdateManagedByPersonaLinkApp)
	}
	if snap.CanDeploy == nil || *snap.CanDeploy {
		t.Fatalf("snapshot().CanDeploy = %v, want false", snap.CanDeploy)
	}
	if snap.DeployReason == "" {
		t.Fatal("expected actionable DeployReason for bundle-managed node")
	}

	m.updateOnConnect(t.Context())
	d.updateNodes(t.Context())
	m.nodeUpdateConnected(t.Context(), m.peer, m.info)
	if err := m.queueOfflineNodeUpdate(t.Context()); err != nil {
		t.Fatalf("queueOfflineNodeUpdate returned %v, want nil skip", err)
	}
	if err := m.startDeploy(); err == nil {
		t.Fatal("startDeploy() succeeded on bundle-managed machine")
	}

	u.mu.Lock()
	begins := u.begin
	u.mu.Unlock()
	if begins != 0 {
		t.Fatalf("bundle-managed machine received %d node.update.begin calls, want 0", begins)
	}
	if snapAfter := m.snapshot(); snapAfter.DeployError != "" || snapAfter.Deploying {
		t.Fatalf("bundle-managed skip left deploy error/active state: %+v", snapAfter)
	}
	var rec nodeDeployRecord
	found, err := d.opts.Store.Setting(t.Context(), m.deployRecordKey(), &rec)
	if err != nil || found {
		t.Fatalf("unexpected deploy record for bundle-managed skip: found=%v err=%v rec=%+v", found, err, rec)
	}
}

func TestDevicesTriggerBundleUpdate(t *testing.T) {
	d, m, u, _ := linkedDeployFixture(t, kindLink)
	var seenChannel string
	oldHandler := u.peer.OnRequest
	u.peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method == nodeproto.MethodUpdateTriggerBundle {
			var p proto.NodeUpdateTriggerBundleParams
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
			seenChannel = p.Channel
			return proto.NodeUpdateTriggerBundleResult{Triggered: true}, nil
		}
		return oldHandler(ctx, method, params)
	}

	// Non-bundle-managed machine is rejected cleanly.
	if _, err := d.TriggerBundleUpdate(t.Context(), m.cfg.ID, "beta"); err == nil {
		t.Fatal("expected error triggering bundle update on non-bundle machine")
	}

	m.mu.Lock()
	m.info.UpdateManagedBy = proto.UpdateManagedByPersonaLinkApp
	m.info.Capabilities = []string{nodeproto.Sessions, nodeproto.MacBundleUpdate}
	m.mu.Unlock()

	res, err := d.TriggerBundleUpdate(t.Context(), m.cfg.ID, "beta")
	if err != nil {
		t.Fatalf("TriggerBundleUpdate error: %v", err)
	}
	if !res.Triggered || seenChannel != "beta" {
		t.Fatalf("TriggerBundleUpdate = %+v (channel %q), want triggered + beta", res, seenChannel)
	}

	m.mu.Lock()
	m.online = false
	m.mu.Unlock()
	if _, err := d.TriggerBundleUpdate(t.Context(), m.cfg.ID, "beta"); err == nil {
		t.Fatal("expected error triggering bundle update while offline")
	}
}

func TestNodeVersionMismatchLogForBundleManagedNode(t *testing.T) {
	wantSkipped := "managed by Persona Link.app; hub node update skipped"
	if got := nodeVersionMismatchLog(kindLink, "", proto.NodeInfo{UpdateManagedBy: proto.UpdateManagedByPersonaLinkApp}); got != wantSkipped {
		t.Fatalf("UpdateManagedBy log = %q, want %q", got, wantSkipped)
	}
	if got := nodeVersionMismatchLog(kindLink, "", proto.NodeInfo{Protocol: nodeproto.Version, Capabilities: []string{nodeproto.MacBundleUpdate}}); got != wantSkipped {
		t.Fatalf("MacBundleUpdate capability log = %q, want %q", got, wantSkipped)
	}
	if got := nodeVersionMismatchLog(kindLink, "", proto.NodeInfo{}); got != "an update is offered" {
		t.Fatalf("standalone link node log = %q, want %q", got, "an update is offered")
	}
}

func TestNodeVersionMismatchLogForThisComputer(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("a resident node of this computer runs on Linux and macOS")
	}
	resident := proto.NodeInfo{Protocol: nodeproto.Version, Capabilities: []string{nodeproto.NodeResume}}
	updatable := proto.NodeInfo{Protocol: nodeproto.Version, NodeUpdate: true, Capabilities: []string{nodeproto.NodeUpdate}}
	perConnection := proto.NodeInfo{Protocol: nodeproto.Version, Capabilities: []string{nodeproto.NodeUpdate}}
	pending := proto.NodeInfo{Protocol: nodeproto.Version, Capabilities: []string{nodeproto.NodeUpdate, nodeproto.ResidentPending}}
	for _, c := range []struct {
		name, manager string
		info          proto.NodeInfo
		want          string
	}{
		{"the hub's resident node", "", resident, "the resident node has not switched"},
		{"the hub's resident node by its manager id", "assistant", updatable, "the resident node has not switched"},
		{"another manager's resident node", "m-one", updatable, "an update is offered"},
		{"another manager's resident node started by hand", "m-one", resident, "this resident node has no automatic updates"},
		{"the hub's resident node started by hand", "assistant", resident, "the resident node has not switched"},
		{"no resident node", "", perConnection, "no resident node serves this connection"},
		{"a resident node not reached yet", "", pending, "no resident node serves this connection"},
		{"a node that announced nothing", "", proto.NodeInfo{}, "no resident node serves this connection"},
		{"no resident node of another manager", "m-one", perConnection, "no resident node serves this connection"},
	} {
		if got := nodeVersionMismatchLog("local", c.manager, c.info); !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
