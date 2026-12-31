//go:build !node_shard || node_session

package node

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTaskStrictBusyExecutionNeverAdoptsOldModel(t *testing.T) {
	for _, background := range []bool{false, true} {
		for _, strict := range []bool{false, true} {
			for _, inherited := range []bool{false, true} {
				for _, change := range []string{"model", "effort", "fingerprint", "launcher", "interactive", "interactive effort", "matching", "round model"} {
					if inherited && change == "launcher" {
						continue // an omitted launcher inherits rather than asking for a different launcher
					}
					if change == "round model" && !background {
						continue // background-only work reaches the new round-tool fallback without a foreground wait
					}
					name := change + "/busy"
					if background {
						name = change + "/background"
					}
					if strict {
						name += "/strict"
					}
					if inherited {
						name += "/inherited"
					}
					t.Run(name, func(t *testing.T) {
						n := codexTestNode(t)
						n.setManaged([]proto.ManagedLauncher{{Name: "other"}})
						withFakeHub(t, n)
						old := modelExecution{Strict: strict, Model: "old", Effort: "low", UseEffort: true, Fingerprint: "before", Origin: "task"}
						if change == "interactive effort" {
							old.Interactive = true
						}
						asked := old
						launcher := "claude"
						switch change {
						case "interactive":
							asked.Interactive = true
						case "model", "round model":
							asked.Model = "new"
						case "effort":
							asked.Effort = "high"
						case "fingerprint":
							asked.Fingerprint = "after"
						case "launcher":
							launcher = "other"
						}
						if inherited {
							launcher = ""
						}
						modelProbeCache.Lock()
						modelProbeCache.results[n.home+"\x00claude\x00"+asked.Model] = modelProbeResult{at: time.Now(), agent: "claude"}
						modelProbeCache.Unlock()
						in := &stdinBuf{}
						start := agentexec.ProcessStart{ID: testThread, Agent: "claude", Launcher: "claude", Cwd: t.TempDir(), Stdin: in, Born: time.Now(), Mode: "default", Effort: old.Effort, Fingerprint: n.executionFingerprint("claude", old)}
						if change == "interactive effort" {
							// Its execution fingerprint still matches, but the interactive process started at another effort.
							start.TUI, start.Effort = true, "high"
						}
						if change == "round model" {
							start.Round, start.ToolSet = true, roundToolSet
						}
						run := agentexec.ProcessRun{Busy: !background}
						if background {
							run.Tasks = []string{"background work"}
						}
						p := testProcAt(start, run, old)
						n.processes.Register(testThread, "", p)
						recordtest.Put(n.state, testThread, recordtest.Row{Launcher: "claude", Cwd: p.StartedWith().Cwd, StartedAt: time.Now().UTC(), Model: old.Model, ModelEffort: old.Effort, ModelFingerprint: old.Fingerprint, Tasks: nowOf(p).Tasks, Origin: "task"})
						_, err := n.admitAssistant(context.Background(), assistantMessage{id: testThread, cwd: p.StartedWith().Cwd, launcher: launcher, text: "scheduled request", mode: "default"}, asked)
						refused := strict && change != "matching"
						if refused {
							if err == nil || err.Error() != "task execution context differs from this conversation; start a new conversation" || in.String() != "" {
								t.Fatalf("strict mismatch delivered or wrong refusal: error=%v stdin=%q", err, in.String())
							}
						} else if err != nil || !strings.Contains(in.String(), "scheduled request") {
							t.Fatalf("matching/legacy send refused: error=%v stdin=%q", err, in.String())
						}
						if !p.Alive() || n.processes.Session(testThread) != p || nowOf(p).Model != old || (len(nowOf(p).Tasks) != 0) != background {
							t.Fatal("active process or its background work changed")
						}
						retire := p.Retiring()
						if retire != (change == "round model" && !strict) {
							t.Fatalf("round process retirement changed: %v", retire)
						}
						state, _ := recordtest.Get(n.state, testThread)
						if state.Model != old.Model || state.ModelEffort != old.Effort || state.ModelFingerprint != old.Fingerprint || state.Origin != "task" {
							t.Fatalf("running execution was misreported: %+v", state)
						}
					})
				}
			}
		}
	}
}
