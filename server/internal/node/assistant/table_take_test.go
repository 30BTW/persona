package assistant

import (
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

const tableTakeIterations = 300

// tableTakeCase prepares an idle, removable process for one Table method and its concurrent "work appears" mutation.
type tableTakeCase struct {
	id    string
	codex bool
	// prepare configures a fresh process/table; take runs the atomic Table method.
	prepare func(p *Process)
	take    func(o *Owner, p *Process) bool
	// mutate is the work a reader can acquire p.mu (and c.mu for Codex) to add while the take is in flight.
	mutate func(p *Process)
}

func tableTakeCases() []tableTakeCase {
	turn := agentexec.QuietTurn{ID: "turn-1", Out: 0}
	timing := StaleTurnTiming{}
	return []tableTakeCase{
		{
			id:      "overflow",
			prepare: func(p *Process) {},
			take:    func(o *Owner, p *Process) bool { return o.TakeWarmOverflowHeal(p.id, p) },
			mutate:  func(p *Process) { p.busy = true },
		},
		{
			id:    "restart",
			codex: true,
			prepare: func(p *Process) {
				p.cx = &CodexConn{key: "provisional-restart"}
			},
			take: func(o *Owner, p *Process) bool {
				return o.DetachForRestart(p, nil, false)
			},
			mutate: func(p *Process) { p.busy = true },
		},
		{
			id:    "stale",
			codex: true,
			prepare: func(p *Process) {
				p.cx = &CodexConn{key: "provisional-stale", turnID: string(turn.ID)}
				p.busy = true // a quiet turn is a running turn that is ending
				p.tasksObserved = true
			},
			take: func(o *Owner, p *Process) bool {
				return o.EndQuietCodexTurn(p, true, &sessionexec.Input{}, turn, timing, true)
			},
			// A background task appearing inside the idle-commit window makes recycle abort.
			mutate: func(p *Process) { p.tasks = append(p.tasks, "background task") },
		},
		{
			id:      "settle",
			prepare: func(p *Process) {},
			take: func(o *Owner, p *Process) bool {
				s, _ := o.LetGoAndTake(p, false, 0)
				return s.Stop
			},
			mutate: func(p *Process) { p.busy = true },
		},
	}
}

func newTableTakeProcess(id string) *Process {
	p := newProcess(agentexec.ProcessStart{ID: agentexec.SessionID(id), Agent: "claude"})
	return p
}

// TestTableTakeRemovesIdleProcess checks each method succeeds and removes both indexes when no reader added work.
func TestTableTakeRemovesIdleProcess(t *testing.T) {
	for _, tc := range tableTakeCases() {
		t.Run(tc.id, func(t *testing.T) {
			p := newTableTakeProcess(tc.id)
			tc.prepare(p)
			table := &Owner{}
			table.Register(p.id, p.cxKey(), p)
			if !tc.take(table, p) {
				t.Fatalf("idle process was not taken")
			}
			if table.Session(p.id) != nil {
				t.Fatal("session entry remains after take")
			}
			if key := p.cxKey(); key != "" && table.Provisional(key) != nil {
				t.Fatal("provisional key entry remains after take")
			}
		})
	}
}

// TestTableTakeAtomicWithConcurrentReader runs each method against a reader that holds the same process lock to mark
// work appearing. The check-and-removal critical section must make the two outcomes consistent: if the reader saw the
// process in the table and mutated it, the take must fail and leave it registered; a successful take must leave the
// table empty.
func TestTableTakeAtomicWithConcurrentReader(t *testing.T) {
	for _, tc := range tableTakeCases() {
		t.Run(tc.id, func(t *testing.T) {
			for i := 0; i < tableTakeIterations; i++ {
				p := newTableTakeProcess(tc.id)
				tc.prepare(p)
				table := &Owner{}
				table.Register(p.id, p.cxKey(), p)

				var wg sync.WaitGroup
				var taken, markedPresent bool
				start := make(chan struct{})
				wg.Add(2)
				go func() {
					defer wg.Done()
					<-start
					taken = tc.take(table, p)
				}()
				go func() {
					defer wg.Done()
					<-start
					table.mu.Lock()
					defer table.mu.Unlock()
					p.mu.Lock()
					if tc.codex {
						p.cx.mu.Lock()
					}
					if table.bySession[p.id] == p {
						markedPresent = true
						tc.mutate(p)
					}
					if tc.codex {
						p.cx.mu.Unlock()
					}
					p.mu.Unlock()
				}()
				close(start)
				wg.Wait()

				if markedPresent {
					if taken {
						t.Fatalf("iteration %d: reader marked work while present but process was removed", i)
					}
					if table.Session(p.id) != p {
						t.Fatalf("iteration %d: process removed after reader marked work", i)
					}
				} else if !taken {
					t.Fatalf("iteration %d: take failed without a concurrent mutation", i)
				} else if table.Session(p.id) != nil {
					t.Fatalf("iteration %d: successful take left the process in the table", i)
				}
			}
		})
	}
}

// cxKey returns the provisional key when present without taking the connection lock; tests run in the same package.
func (p *Process) cxKey() string {
	if p.cx != nil {
		return p.cx.key
	}
	return ""
}

// A turn that began since the conversation was looked at keeps its process.
func TestAProcessIsNotTakenFromItsTurn(t *testing.T) {
	var o Owner
	p := newProcess(agentexec.ProcessStart{ID: "conv"})
	o.Register("conv", "", p)
	p.HoldTurn()
	if got, busy := o.TakeUnlessTurning("conv"); got != nil || !busy || o.Session("conv") != p {
		t.Fatalf("took %v from its turn (busy %v)", got, busy)
	}
	p.ReleaseTurn()
	if got, busy := o.TakeUnlessTurning("conv"); got != p || busy || o.Has("conv") {
		t.Fatalf("took %v (busy %v)", got, busy)
	}
}
