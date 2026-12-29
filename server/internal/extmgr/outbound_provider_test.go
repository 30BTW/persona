package extmgr

import "testing"

// The Manager keeps the outbound source entry points the assistant uses; the
// adaptation, binding and discovery rules and their tests live in
// extmgr/outboundhooks. This root test only covers the Manager-level wiring:
// the started-state gate and nil-receiver safety.
func TestManagerOutboundSourcesEmptyBeforeStart(t *testing.T) {
	h := newTestManager(t)
	if got := h.OutboundProviders(); len(got) != 0 {
		t.Fatalf("unstarted manager must not expose live providers, got %d", len(got))
	}
	if got := h.OutboundContributors(); len(got) != 0 {
		t.Fatalf("fresh manager must list no contributors, got %+v", got)
	}
	var nilManager *Manager
	if nilManager.OutboundProviders() != nil || nilManager.OutboundContributors() != nil {
		t.Fatal("nil manager must yield empty outbound sources")
	}
}
