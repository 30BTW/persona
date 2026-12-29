//go:build !node_shard || node_session

package node

import (
	"encoding/json"
	"strings"
	"testing"

	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/sessionhost/handover"
	"github.com/nwverse/persona/server/internal/sessionhost/handover/handovertest"
)

// Pure SessionHost, cursor/stream and handover-snapshot white-box tests moved to
// server/internal/node/agentexec/termhost/herdr/session_host_test.go. This file
// keeps the Node-side registration/wiring checks (*herdrHost, (*Node).handoverHerdr,
// handoverWriteHosts, PTYHandoverSupported and SetHandoverTargetPTY).

func TestHandoverSessionHostsRegistersHerdrOnlyWhenDriven(t *testing.T) {
	stdio := handovertest.StdioHost{}
	if hosts := termherdr.HandoverHosts(stdio, nil); len(hosts) != 1 || hosts[0].Kind() != sessionhost.KindStdio {
		t.Fatalf("without herdr: %d hosts", len(hosts))
	}
	if ptyHostOver(nil, true) != nil {
		t.Fatal("a pty host without a herdr host")
	}
	pty := ptyHostOver(&herdrHost{}, true)
	if pty == nil || !pty.Optional() {
		t.Fatalf("pty host over herdr = %+v, want an optional one", pty)
	}
	hosts := termherdr.HandoverHosts(stdio, pty)
	if len(hosts) != 2 || hosts[0].Kind() != sessionhost.KindStdio || hosts[1].Kind() != sessionhost.KindPTY {
		t.Fatalf("with herdr: %d hosts", len(hosts))
	}
	if _, err := handover.New(handover.NewStore(t.TempDir()), hosts, handovertest.Spawner{}, handovertest.Locker{}); err != nil {
		t.Fatalf("a coordinator over the registered hosts: %v", err)
	}
	var n *Node
	if hosts := handoverWriteHosts(stdio, n.handoverHerdr()); len(hosts) != 1 {
		t.Fatalf("a node without herdr writes with %d hosts", len(hosts))
	}
}

func TestNodeUpdateCheckSaysPTYHandover(t *testing.T) {
	b, err := json.Marshal(nodeupdate.Check{Version: "v2", PTYHandover: PTYHandoverSupported})
	if err != nil || !strings.Contains(string(b), `"pty_handover":true`) {
		t.Fatalf("check = %s, %v", b, err)
	}
	if b, _ := json.Marshal(nodeupdate.Check{Version: "v1"}); strings.Contains(string(b), "pty_handover") {
		t.Fatalf("an image without it says %s", b)
	}
	var old nodeupdate.Check
	if err := json.Unmarshal([]byte(`{"version":"v1","os":"linux","arch":"amd64"}`), &old); err != nil || old.PTYHandover {
		t.Fatalf("an older image's check = %+v, %v; want pty_handover false", old, err)
	}
	SetHandoverTargetPTY(false)
	t.Cleanup(func() { SetHandoverTargetPTY(false) })
	SetHandoverTargetPTY(true)
	if !termherdr.HandoverTargetPTY() {
		t.Fatal("the target's pty_handover was not recorded")
	}
}
