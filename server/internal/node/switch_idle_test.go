package node

import "testing"

func TestSwitchRejectsMissingAuthorityAndUnlistedRuntime(t *testing.T) {
	n := new(Node)
	if n.verifySwitchIdle(t.Context()) {
		t.Fatal("missing sources declared idle")
	}
	b := &runtimeRegistry{conns: map[int]*runtimeConn{1: {ready: true}}}
	if b.switchQuiet() {
		t.Fatal("unlisted runtime declared idle")
	}
	b.conns = nil
	turn := &agyCompanionTurn{inFlight: 1}
	b.agyWork = map[string]*agyCompanionTurn{"conversation": turn}
	if b.switchQuiet() {
		t.Fatal("unlisted AGY turn did not block")
	}
	turn.inFlight = 0
	turn.active = true
	if b.switchQuiet() {
		t.Fatal("settling AGY turn did not block")
	}
	turn.active = false
	if !b.switchQuiet() {
		t.Fatal("settled turn still blocking")
	}
}
