package assistant

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/compactbeforeinput"
)

func TestIdleCompactionDeliveryWaitFitsRelayBudget(t *testing.T) {
	if compactbeforeinput.DeliveryWait <= 0 || compactbeforeinput.DeliveryWait >= 90*time.Second {
		t.Fatalf("idle delivery wait %s does not fit the manager's 90s relay budget", compactbeforeinput.DeliveryWait)
	}
	if compactbeforeinput.DeliveryWait >= CompactTimeout {
		t.Fatal("delivery still waits for the entire compaction timeout")
	}
}

// A policy without release fields is what an older manager sends, and what a newer one sends while neither setting
// is saved: on the wire it stays the shape #8700 defined, so older nodes and stored records see nothing new.
func TestIdleReleasePolicyWireShape(t *testing.T) {
	idleCompactPolicy := assistantwire.IdleCompaction{Enabled: true, IdleMinutes: 30, ContextTokens: 300000}
	raw, _ := json.Marshal(idleCompactPolicy)
	if string(raw) != `{"enabled":true,"idle_minutes":30,"context_tokens":300000}` {
		t.Fatalf("policy without release fields: %s", raw)
	}
	withRelease := idleCompactPolicy
	withRelease.ReleaseMinutes, withRelease.ReleaseTokens = 45, 200000
	raw, _ = json.Marshal(withRelease)
	var old struct { // the type an older node decodes into
		Enabled       bool `json:"enabled"`
		IdleMinutes   int  `json:"idle_minutes"`
		ContextTokens int  `json:"context_tokens"`
	}
	if err := json.Unmarshal(raw, &old); err != nil || !old.Enabled || old.IdleMinutes != 30 || old.ContextTokens != 300000 {
		t.Fatalf("an older node reads %s as %+v (%v)", raw, old, err)
	}
}

func TestIdleReleaseOfKeepsOnlyValuesInRange(t *testing.T) {
	for _, c := range []struct {
		minutes, tokens int
		want            ReleaseWindow
	}{
		{0, 0, ReleaseWindow{}},
		{4, 9999, ReleaseWindow{}},
		{56, 10000001, ReleaseWindow{}},
		{-1, -1, ReleaseWindow{}},
		{5, 10000, NewReleaseWindow(5*time.Minute, 10000)},
		{55, 10000000, NewReleaseWindow(55*time.Minute, 10000000)},
		{45, 0, NewReleaseWindow(45*time.Minute, 0)},
		{0, 200000, NewReleaseWindow(0, 200000)},
	} {
		got := ReleaseOf(assistantwire.IdleCompaction{ReleaseMinutes: c.minutes, ReleaseTokens: c.tokens})
		if got != c.want {
			t.Fatalf("ReleaseOf(%d, %d) = %+v, want %+v", c.minutes, c.tokens, got, c.want)
		}
	}
}

// reapable and idleCompactable on their own: no release policy keeps 20 minutes and the window's threshold; a
// policy moves the time and replaces the threshold, above or below the window's.
func TestIdleReleaseTimeAndThreshold(t *testing.T) {
	goes := func(p *Process, at time.Time) bool {
		return reapable(p, at, false)
	}
	compactable := func(p *Process) bool {
		return idleCompactable(p)
	}

	now := time.Now()
	p := newProcess(agentexec.ProcessStart{Agent: "claude", LastActive: now, CompactIdleAt: 750000})
	p.context = 250000
	if goes(p, now.Add(IdleTimeout-time.Minute)) || !goes(p, now.Add(IdleTimeout+time.Minute)) {
		t.Fatal("without a release policy an idle process must still go after 20 minutes")
	}
	if compactable(p) {
		t.Fatal("without a release policy the threshold must stay the window's (750000)")
	}
	p.release = NewReleaseWindow(45*time.Minute, 200000)
	if goes(p, now.Add(44*time.Minute)) || !goes(p, now.Add(46*time.Minute)) {
		t.Fatal("a 45-minute release policy was not followed")
	}
	if !compactable(p) {
		t.Fatal("a 200000-token release threshold must compact a 250000-token context under a 1M window")
	}
	p.context = 199999
	if compactable(p) {
		t.Fatal("a context below the release threshold was compacted")
	}
	// Above the window's threshold: the absolute number stands, the window does not pull it down.
	p.compactIdleAt, p.context, p.release = 300000, 400000, NewReleaseWindow(45*time.Minute, 800000)
	if compactable(p) {
		t.Fatal("an 800000-token release threshold compacted a 400000-token context")
	}
	// What never compacts still doesn't: a supervision round, a process compacted once, one compacting now.
	p.release = NewReleaseWindow(45*time.Minute, 200000)
	for _, c := range []func(*Process){
		func(p *Process) { p.start.Round = true },
		func(p *Process) { p.compacted = true },
		func(p *Process) { p.compacting = true },
		func(p *Process) { p.start.Agent = "codex" },
	} {
		q := newProcess(agentexec.ProcessStart{Agent: "claude"})
		q.context, q.release = 400000, p.release
		c(q)
		if compactable(q) {
			t.Fatalf("release threshold compacted an excluded process: round %v, compacted %v, compacting %v, agent %s", q.start.Round, q.compacted, q.compacting, q.start.Agent)
		}
	}
	// Background tasks still keep a process past the release time.
	q := newProcess(agentexec.ProcessStart{Agent: "claude", LastActive: now})
	q.tasks, q.release = []string{"tail -f"}, NewReleaseWindow(5*time.Minute, 0)
	if goes(q, now.Add(time.Hour)) {
		t.Fatal("a release policy let a process with background tasks go")
	}
}

func TestInteractiveCompactionReapWindow(t *testing.T) {
	now := time.Now()
	p, interactive := newProcess(agentexec.ProcessStart{LastActive: now}), newProcess(agentexec.ProcessStart{LastActive: now, TUI: true})
	p.compacting, interactive.compacting = true, true
	reap := func(proc *Process, elapsed time.Duration) bool {
		return reapable(proc, now.Add(elapsed), false)
	}
	if reap(interactive, 13*time.Minute) || !reap(interactive, 17*time.Minute) || !reap(p, 11*time.Minute) {
		t.Fatal("the interactive bridge needs its full wait with a bounded fallback only for that bridge")
	}
}
