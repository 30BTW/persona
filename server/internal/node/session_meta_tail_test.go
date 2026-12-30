//go:build !node_shard || node_session

package node

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Through the list of sessions not running: a session used a minute ago whose last line is a screenshot's result
// is listed as used a minute ago, not when it was started.
func TestOfflineRowIsLastUsedAtItsLastExchange(t *testing.T) {
	n, _ := claudeHome(t)
	n.transcriptMetaCache.ClearMetaAndScans()
	const id = "dddddddd-0000-0000-0000-00000000a001"
	now := time.Now().UTC().Truncate(time.Second)
	started, last := now.Add(-72*time.Hour), now.Add(-time.Minute)
	at := func(t time.Time) string { return t.Format(time.RFC3339) }
	lines := []string{
		`{"type":"user","uuid":"u1","timestamp":"` + at(started) + `","cwd":"/src/app","message":{"role":"user","content":"first question"}}`,
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","timestamp":"` + at(started.Add(5*time.Second)) + `","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"first answer"}]}}`,
		`{"type":"user","uuid":"u2","parentUuid":"a1","timestamp":"` + at(last.Add(-10*time.Second)) + `","message":{"role":"user","content":"take a screenshot"}}`,
		`{"type":"assistant","uuid":"a2","parentUuid":"u2","timestamp":"` + at(last.Add(-5*time.Second)) + `","message":{"id":"m2","role":"assistant","content":[{"type":"tool_use","id":"t1","name":"mcp__browser__screenshot","input":{}}]}}`,
		`{"type":"user","uuid":"r2","parentUuid":"a2","timestamp":"` + at(last) + `","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` +
			strings.Repeat("A", 500<<10) + `"}}]}]}}`,
	}
	writeLines(t, filepath.Join(n.home, ".claude", "projects", "-src-app", id+".jsonl"), lines)
	for _, s := range n.scanOffline() {
		if s.SessionID != id {
			continue
		}
		if !s.UpdatedAt.Equal(last) {
			t.Fatalf("updated_at %v, want its last exchange %v (it started at %v)", s.UpdatedAt, last, started)
		}
		return
	}
	t.Fatal("the session is not listed")
}
