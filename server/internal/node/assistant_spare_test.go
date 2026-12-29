//go:build !node_shard || node_assistant

package node

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAdoptSpareWithMatchingPolicy(t *testing.T) {
	for _, agent := range []string{"claude", "codex", "dsh"} {
		t.Run(agent, func(t *testing.T) {
			n := assistantNode(t)
			p := &assistantProc{id: "spare", agent: agent, launcher: agent, cwd: n.home, born: time.Now(), fingerprint: n.executionFingerprint(agent, modelExecution{})}
			n.spare = p
			if n.adoptSpare(n.home, agent) != p || n.spare != nil || n.processes.Session(p.id) != p {
				t.Fatal("matching spare did not become the conversation")
			}
		})
	}
}

func TestMainWriteBoundaryRejectsSpareWithPreviousProfile(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent, func(t *testing.T) {
			n := assistantNode(t)
			main := modelExecution{IsMain: true}
			proc := &assistantProc{id: "spare", agent: agent, launcher: agent, cwd: n.home, born: time.Now(),
				fingerprint: n.executionFingerprint(agent, main)}
			n.mu.Lock()
			n.spare = proc
			n.setPolicy(n.policyConfig(), time.Now())
			n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary.Mode = proto.AssistantWriteEnforce })
			n.mu.Unlock()
			if got := n.adoptSpare(n.home, agent, main); got != nil || n.spare != proc {
				t.Fatal("enabled side adopted an unprotected spare")
			}
			proc.writeLaunchPolicy = n.assistantWriteLaunchPolicy(t.Context(), main)
			n.mu.Lock()
			n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary.Mode = proto.AssistantWriteOff })
			n.mu.Unlock()
			if got := n.adoptSpare(n.home, agent, main); got != nil || n.spare != proc {
				t.Fatal("rollback adopted a protected spare")
			}
		})
	}
}
