package rexhost

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/modules/engines-extra/rexcli"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRexNativeProgramStatus(t *testing.T) {
	for _, tc := range []struct {
		name, program, argv0, record, agent, state, attention string
	}{
		{"idle", "2.1.329", "claude", `"app":"claude-code","state":"idle"`, "claude", proto.StatusIdle, ""},
		{"working", "node", "node", `"app":"pi","state":"working"`, "pi", proto.StatusWorking, ""},
		{"blocked message", "opencode", "opencode", `"app":"opencode","state":"blocked","kind":"permission","msg":"Approve?\nAnother line"`, "opencode", proto.StatusBlocked, "Approve?"},
		{"blocked kind", "amp", "amp", `"app":"amp","state":"blocked","kind":"auth"`, "amp", proto.StatusBlocked, "auth"},
		{"done", "droid", "droid", `"app":"droid","state":"done"`, "droid", proto.StatusDone, ""},
		{"error", "claude", "claude", `"app":"claude-code","state":"error","msg":"failed"`, "claude", proto.StatusUnknown, ""},
		{"TRAE reports as Codex", "traex", "traex", `"app":"codex","state":"working"`, "traex", proto.StatusWorking, ""},
		{"app omitted", "codex", "codex", `"state":"done"`, "codex", proto.StatusDone, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := sampleRex()
			f.procs["block:b1"] = fmt.Sprintf(`{"foreground":{"pid":42,"name":%q,"argv0":%q}}`, tc.program, tc.argv0)
			f.statuses = map[string]string{
				"block:b1": fmt.Sprintf(`{"records":[{%s,"owner":{"pid":42,"name":%q}}]}`, tc.record, tc.program),
			}
			h := New(f.client())
			layout, err := h.Snapshot(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			pane := host.PaneRef{Kind: host.Rex, ID: "block:b1"}
			one, err := h.Agent(t.Context(), pane)
			if err != nil {
				t.Fatal(err)
			}
			for _, a := range []host.Agent{layout.Panes[0], *one} {
				if a.Agent != tc.agent || a.AgentStatus != tc.state || a.Attention != tc.attention || a.ForegroundPID != 42 {
					t.Errorf("agent = %+v, want %s/%s (%q)", a, tc.agent, tc.state, tc.attention)
				}
			}
		})
	}
}

func TestRexNativeProgramStatusGuardsAndFallback(t *testing.T) {
	const (
		claude = `{"foreground":{"pid":42,"name":"claude","argv0":"claude","cwd":"/tmp/project"}}`
		live   = `{"records":[{"app":"claude-code","state":"blocked","owner":{"pid":42,"name":"claude"}}]}`
	)
	for _, tc := range []struct {
		name, process, reply, agent string
		wantLookup                  bool
	}{
		{"foreground shell", `{"foreground":{"pid":42,"name":"bash","argv0":"-bash"}}`, strings.ReplaceAll(live, `"name":"claude"`, `"name":"bash"`), "", false},
		{"shell executable path", `{"foreground":{"pid":42,"name":"wrapper","path":"/bin/bash"}}`, strings.ReplaceAll(live, `"name":"claude"`, `"name":"wrapper"`), "", false},
		{"PowerShell", `{"foreground":{"pid":42,"name":"powershell"}}`, strings.ReplaceAll(live, `"name":"claude"`, `"name":"powershell"`), "", false},
		{"nested herdr", `{"foreground":{"pid":42,"name":"wrapper","argv0":"/bin/herdr"}}`, strings.ReplaceAll(live, `"name":"claude"`, `"name":"wrapper"`), "", false},
		{"exited program", `{"last_exit":{"exit_code":0},"foreground":null}`, live, "", false},
		{"old PID", claude, strings.ReplaceAll(live, `"pid":42`, `"pid":41`), "claude", true},
		{"reused PID", claude, strings.ReplaceAll(live, `"name":"claude"`, `"name":"node"`), "claude", true},
		{"unattributed", claude, `{"records":[{"app":"codex","state":"blocked"}]}`, "claude", true},
		{"conflicting app", claude, strings.ReplaceAll(live, `"claude-code"`, `"codex"`), "claude", true},
		{"non-agent app", `{"foreground":{"pid":42,"name":"make","argv0":"make"}}`, `{"records":[{"app":"make","state":"blocked","owner":{"pid":42,"name":"make"}}]}`, "", true},
		{"no report", claude, `{"records":[]}`, "claude", true},
		{"unavailable method", claude, "", "claude", true},
		{"invalid response", claude, `{"records":{}}`, "claude", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := sampleRex()
			f.procs["block:b1"] = tc.process
			f.statuses = map[string]string{"block:b1": tc.reply}
			if tc.reply == "" {
				f.errs = map[string]error{"program_status": errors.New("unknown block method program_status")}
			}
			h := New(f.client())
			layout, err := h.Snapshot(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			a := layout.Panes[0]
			wantState := ""
			if tc.agent != "" {
				wantState = proto.StatusUnknown
			}
			if a.Agent != tc.agent || a.AgentStatus != wantState || a.Attention != "" || a.ForegroundPID != 0 {
				t.Errorf("agent = %+v, want fallback %q/%q", a, tc.agent, wantState)
			}
			calls := f.calledMethod("program_status")
			lookedUp := slices.ContainsFunc(calls, func(c fakeRexCall) bool { return slices.Contains(c.args, "block:b1") })
			if lookedUp != tc.wantLookup {
				t.Errorf("program_status called = %v, want %v", lookedUp, tc.wantLookup)
			}
		})
	}
}

func TestRexBlockedChildProgramStatus(t *testing.T) {
	f := sampleRex()
	f.statuses = map[string]string{"block:b1": `{"records":[
		{"state":"working","app":"claude-code","owner":{"pid":101,"name":"2.1.329"}},
		{"id":"old","state":"blocked","kind":"permission","effective_app":"claude-code","owner":{"pid":22,"name":"2.1.329"}},
		{"id":"other","state":"blocked","app":"codex","owner":{"pid":101,"name":"2.1.329"}},
		{"id":"task","state":"blocked","kind":"question","effective_app":"claude-code","owner":{"pid":101,"name":"2.1.329"}}
	]}`}
	a, err := New(f.client()).Agent(t.Context(), host.PaneRef{Kind: host.Rex, ID: "block:b1"})
	if err != nil || a.Agent != "claude" || a.AgentStatus != proto.StatusBlocked || a.Attention != "question" {
		t.Fatalf("agent = %+v, %v", a, err)
	}
}

func TestRexWatchProgramStatusUrgency(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a shell executable")
	}
	blockEvent := func(block, name, payload string) string {
		return fmt.Sprintf(`{"type":"session_event","payload":{"session_id":"session:1","event":{"type":"block_event","payload":{"block_id":%q,"creator_name":"com.superlogical.terminal","name":%q,"payload":%s}}}}`, block, name, payload)
	}
	report := func(block, id, state string) string {
		return blockEvent(block, "program_status_changed", fmt.Sprintf(`{"id":%q,"record":{"state":%q},"reason":"report"}`, id, state))
	}
	events := []string{
		report("block:1", "", "working"), // First report may replace a pre-subscription block.
		report("block:1", "", "done"),
		report("block:1", "", "blocked"),
		report("block:1", "", "blocked"),
		report("block:2", "", "working"),
		report("block:2", "", "done"),
		report("block:1", "task", "working"),
		blockEvent("block:1", "program_status_removed", `{"ids":["task"],"reason":"clear"}`),
		report("block:1", "", "working"),
		report("block:1", "", "blocked"),
		blockEvent("block:1", "process_changed", `{}`),
		blockEvent("block:1", "program_status_removed", `{"ids":[""],"reason":"foreground"}`),
		report("block:1", "", "working"),
		blockEvent("block:1", "program_status_removed", `{"ids":[""],"reason":"clear"}`),
	}
	bin := filepath.Join(t.TempDir(), "rex")
	script := "#!/bin/sh\ncat <<'EVENTS'\n" + strings.Join(events, "\n") + "\nEVENTS\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	h := New(rexcli.NewWith(func() string { return bin }, nil))
	var got []bool
	if err := h.Watch(t.Context(), nil, func(urgent bool) { got = append(got, urgent) }); err != nil {
		t.Fatal(err)
	}
	want := []bool{false, true, false, true, false, true, false, true, false, true, true, true, true, true, false}
	if !slices.Equal(got, want) {
		t.Fatalf("Watch urgency = %v, want %v", got, want)
	}
}
