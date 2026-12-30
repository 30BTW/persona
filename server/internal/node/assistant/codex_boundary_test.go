package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// An approval the hook remembered stands only under the policy it was decided under, at that generation: a policy
// changed and changed back meanwhile has the approval Codex asks for checked afresh.
func TestCodexBoundaryApprovalStaysWithItsPolicyGeneration(t *testing.T) {
	c := &CodexConn{}
	enforce := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}
	c.RememberBoundaryApproval("use", "turn", "/work", "git commit -m x", nil, enforce, 1)
	if c.TakeBoundaryApproval("use", "turn", "/work", "git commit -m x", nil, enforce, 2) {
		t.Fatal("an approval outlived a change of the policy")
	}
	c.RememberBoundaryApproval("use", "turn", "/work", "git commit -m x", nil, enforce, 1)
	if c.TakeBoundaryApproval("use", "turn", "/work", "git commit -m x", nil, proto.AssistantWriteBoundary{Mode: proto.AssistantWriteConfirm}, 1) {
		t.Fatal("an approval stood under another policy")
	}
	c.RememberBoundaryApproval("use", "turn", "/work", "git commit -m x", nil, enforce, 1)
	if !c.TakeBoundaryApproval("use", "turn", "/work", "git commit -m x", nil, enforce, 1) {
		t.Fatal("an approval under the same policy and generation was not taken")
	}
}
