//go:build !node_shard || node_assistant

package node

import (
	"context"
	"strings"
	"testing"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
)

// The policy arrives with the main conversation's messages, is kept on its record, and the reaper reads it from
// there; a side conversation's record never applies one.
func TestIdleReleasePolicyComesFromTheMainRecord(t *testing.T) {
	n, p, _ := idleCompactFixture(t)
	if got := n.assistantReleases([]string{p.ID()}); len(got) != 0 {
		t.Fatalf("a policy without release fields gave %+v", got)
	}
	policy := idleCompactPolicy
	policy.Enabled = false // no compaction before this message: only the policy is under test
	policy.ReleaseMinutes, policy.ReleaseTokens = 45, 200000
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := idleCompactCall(ctx, n, p, policy, nil); err != nil {
		t.Fatal(err)
	}
	want := nodeassistant.NewReleaseWindow(45*time.Minute, 200000)
	if got := n.assistantReleases([]string{p.ID(), "unknown"}); len(got) != 1 || got[p.ID()] != want {
		t.Fatalf("release policy from the record: %+v, want %+v", got, want)
	}
	recordtest.Edit(n.state, p.ID(), func(st *recordtest.Row) bool { st.IsMain = false; return true })
	if got := n.assistantReleases([]string{p.ID()}); len(got) != 0 {
		t.Fatalf("a side conversation's record applied a release policy: %+v", got)
	}
}

// One sweep of the reaper, as reapAssistants runs it once a minute, with the policy on the main conversation's record.
func TestIdleReleaseSweep(t *testing.T) {
	for _, c := range []struct {
		name          string
		main          bool
		minutes       int
		tokens        int
		idle          time.Duration
		window        int
		context       int
		wantCompacted bool
		wantKept      bool
	}{
		{name: "nothing saved: let go after 20 minutes below 75% of the window", main: true, idle: 21 * time.Minute, window: 750000, context: 250000},
		{name: "nothing saved: compacted at 75% of the window", main: true, idle: 21 * time.Minute, window: 300000, context: 300000, wantCompacted: true, wantKept: true},
		{name: "release minutes keep it past 20 minutes", main: true, minutes: 45, idle: 21 * time.Minute, window: 750000, context: 250000, wantKept: true},
		{name: "release minutes let it go once past", main: true, minutes: 45, idle: 46 * time.Minute, window: 750000, context: 250000},
		{name: "release tokens compact below the window's threshold", main: true, tokens: 200000, idle: 21 * time.Minute, window: 750000, context: 250000, wantCompacted: true, wantKept: true},
		{name: "release tokens above the window's threshold", main: true, tokens: 800000, idle: 21 * time.Minute, window: 300000, context: 400000},
		{name: "both, before the time", main: true, minutes: 45, tokens: 200000, idle: 30 * time.Minute, window: 750000, context: 250000, wantKept: true},
		{name: "both, after the time", main: true, minutes: 45, tokens: 200000, idle: 46 * time.Minute, window: 750000, context: 250000, wantCompacted: true, wantKept: true},
		{name: "a side conversation keeps the node's rule", minutes: 45, tokens: 200000, idle: 21 * time.Minute, window: 750000, context: 250000},
	} {
		t.Run(c.name, func(t *testing.T) {
			n, p, sink := idleCompactFixture(t, func(v *procNow) {
				v.LastActive, v.CompactIdleAt, v.Context = time.Now().Add(-c.idle), c.window, c.context
			})
			policy := idleCompactPolicy
			policy.ReleaseMinutes, policy.ReleaseTokens = c.minutes, c.tokens
			recordtest.Edit(n.state, p.ID(), func(st *recordtest.Row) bool {
				st.IsMain = c.main
				a := *st.IdleCompaction
				a.Policy = policy
				st.IdleCompaction = &a
				return true
			})
			n.sweepAssistants()
			compacted := strings.Contains(sink.String(), `"/compact"`)
			n.mu.Lock()
			kept := n.processes.Session(p.ID()) == p
			n.mu.Unlock()
			if compacted != c.wantCompacted || kept != c.wantKept {
				t.Fatalf("compacted %v kept %v, want compacted %v kept %v", compacted, kept, c.wantCompacted, c.wantKept)
			}
		})
	}
}
