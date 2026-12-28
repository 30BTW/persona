//go:build !node_shard || node_launcher

package node

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestProviderModelArg keeps the Node-side claudeModelArg guard. The gateway
// argv rewrite itself moved to modelswitch as TestGatewayModelArgsFor.
func TestProviderModelArg(t *testing.T) {
	withTiers := proto.ManagedLauncher{Name: "gw", BaseURL: "https://gw.example.com", Model: "route/claude-opus-5-5", HaikuModel: "small", OpusModel: "opus"}
	n := managedNode(withTiers)
	if got := n.claudeModelArg("gw", "opus"); got != "route/claude-opus-5-5" {
		t.Errorf("claudeModelArg(gw, opus) = %q", got)
	}
	if got := n.claudeModelArg("claude", "opus"); got != "opus" {
		t.Errorf("plain claude: %q", got)
	}
}
