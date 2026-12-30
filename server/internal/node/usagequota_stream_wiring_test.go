package node

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
)

// The conversation reader hands a rate_limit_event among the stream's other
// lines to the quota owner: a reply in a Claude assistant conversation updates
// the windows of its launcher and config directory choice (#12855).
func TestReadAssistantFeedsClaudeStreamUsage(t *testing.T) {
	n := assistantNode(t)
	n.dir = t.TempDir()
	now := time.Now().Truncate(time.Second)
	r5, r7 := now.Add(2*time.Hour).Unix(), now.Add(4*24*time.Hour).Unix()
	line := `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":` +
		strconv.FormatInt(r5, 10) + `,"rateLimitType":"five_hour","overageStatus":"rejected","isUsingOverage":false,` +
		`"unifiedWindows":{"five_hour":{"utilization":0.42,"resetsAt":` + strconv.FormatInt(r5, 10) + `,"status":"allowed"},` +
		`"seven_day":{"utilization":0.07,"resetsAt":` + strconv.FormatInt(r7, 10) + `,"status":"allowed"}}},` +
		`"uuid":"00000000-0000-4000-8000-000000000001","session_id":"00000000-0000-4000-8000-000000000002"}`
	p := testProcAt(agentexec.ProcessStart{ID: "11111111-2222-3333-4444-555555555555", Launcher: "claude-work"}, agentexec.ProcessRun{}, modelExecution{ConfigDir: "private"})
	n.readAssistant(p, strings.NewReader(strings.Join([]string{
		`{"type":"stream_event","event":{"type":"message_start"}}`,
		line,
		`{"type":"result","subtype":"success"}`,
	}, "\n")+"\n"))

	snap := n.quotaWindows().Snapshot()
	if !snap.Enabled || len(snap.Accounts) != 1 {
		t.Fatalf("snapshot: %+v", snap)
	}
	wantKey := usagequota.ClaudeStreamUsageKey("claude-work", "private")
	if snap.Accounts[0].SourceKey != wantKey || len(snap.Accounts[0].Windows) != 2 ||
		snap.Accounts[0].Windows[0].UsedPercent != 42 || snap.Accounts[0].Windows[1].UsedPercent != 7 {
		t.Fatalf("stream event did not reach quota windows: %+v", snap.Accounts[0])
	}
}
