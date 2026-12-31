//go:build !node_shard || node_assistant

package node

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAdoptSpareWithMatchingPolicy(t *testing.T) {
	for _, agent := range []string{"claude", "codex", "dsh"} {
		t.Run(agent, func(t *testing.T) {
			n := assistantNode(t)
			p := testProc(agentexec.ProcessStart{ID: "spare", Agent: agent, Launcher: agent, Cwd: n.home, Born: time.Now(), Fingerprint: n.executionFingerprint(agent, modelExecution{})})
			n.processes.KeepSpare(p)
			if n.adoptSpareFor(n.home, agent, "") != p || n.processes.Spare() != nil || n.processes.Session(p.ID()) != p {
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
			proc := testProc(agentexec.ProcessStart{ID: "spare", Agent: agent, Launcher: agent, Cwd: n.home, Born: time.Now(), Fingerprint: n.executionFingerprint(agent, main)})
			n.mu.Lock()
			n.processes.KeepSpare(proc)
			n.setPolicy(n.policyConfig(), time.Now())
			n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary.Mode = proto.AssistantWriteEnforce })
			n.mu.Unlock()
			if got := n.adoptSpareFor(n.home, agent, "", main); got != nil || n.processes.Spare() != proc {
				t.Fatal("enabled side adopted an unprotected spare")
			}
			protected := n.assistantWriteLaunchPolicy(t.Context(), main)
			proc = startedLike(proc, func(s *procNow) { s.WritePolicy = protected })
			n.mu.Lock()
			n.processes.TakeSpare()
			n.processes.KeepSpare(proc)
			n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary.Mode = proto.AssistantWriteOff })
			n.mu.Unlock()
			if got := n.adoptSpareFor(n.home, agent, "", main); got != nil || n.processes.Spare() != proc {
				t.Fatal("rollback adopted a protected spare")
			}
		})
	}
}
