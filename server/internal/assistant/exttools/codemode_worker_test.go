package exttools

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/codemode"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestWorkerCodeModeProjection(t *testing.T) {
	reads := []proto.Tool{{Name: "kb_search"}, {Name: "todo_list"}, {Name: "docs_find"}}
	provider := &fakeAccessProvider{
		known:    map[string]bool{"docs_find": true, "code_exec": true, "todo_update": true},
		readOnly: map[string]bool{"docs_find": true, "code_exec": true},
	}
	for _, tc := range []struct {
		name       string
		level      codemode.Level
		tools      []proto.Tool
		guest      bool
		toolSet    string
		trusted    bool
		want       codemode.Level
		checkTrust bool
	}{
		{name: "off", level: codemode.LevelOff, tools: reads, trusted: true, want: codemode.LevelOff},
		{name: "read", level: codemode.LevelRead, tools: reads, trusted: true, want: codemode.LevelRead, checkTrust: true},
		{name: "write", level: codemode.LevelWrite, tools: reads, trusted: true, want: codemode.LevelRead, checkTrust: true},
		{name: "primary", level: codemode.LevelPrimary, tools: reads, trusted: true, want: codemode.LevelRead, checkTrust: true},
		{name: "two reads", level: codemode.LevelPrimary, tools: reads[:2], trusted: true, want: codemode.LevelOff},
		{name: "duplicate or meta does not count", level: codemode.LevelRead, tools: []proto.Tool{reads[0], reads[1], reads[0], {Name: "code_exec"}}, trusted: true, want: codemode.LevelOff},
		{name: "unknown or write does not count", level: codemode.LevelRead, tools: []proto.Tool{reads[0], reads[1], {Name: "todo_update"}, {Name: "unknown", Access: proto.ToolAccessRead}}, trusted: true, want: codemode.LevelOff},
		{name: "guest", level: codemode.LevelPrimary, tools: reads, guest: true, trusted: true, want: codemode.LevelOff},
		{name: "restricted", level: codemode.LevelWrite, tools: reads, toolSet: "supervise", trusted: true, want: codemode.LevelOff},
		{name: "untrusted origin", level: codemode.LevelPrimary, tools: reads, want: codemode.LevelOff, checkTrust: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checked := false
			out := map[string]any{}
			tools, full, guest := DiscoveryToolsWithLevel(out, tc.tools, provider, tc.level, false, tc.guest, tc.toolSet, func() bool {
				checked = true
				return tc.trusted
			})
			if !full || guest != tc.guest || len(tools) != len(tc.tools) || checked != tc.checkTrust || out[CodeModeLevelWireKey] != tc.want || out[CodeModeWireKey] != tc.want.AllowsRead() {
				t.Fatalf("projection = %+v, trust checked = %v", out, checked)
			}
		})
	}
}

func TestWorkerCodeModeOrigin(t *testing.T) {
	for _, tc := range []struct {
		name, session, restriction, origin, listed string
		guest                                      bool
		err                                        error
		want                                       bool
	}{
		{name: "ordinary", session: "worker", want: true},
		{name: "anonymous", session: ""},
		{name: "guest", session: "worker", guest: true},
		{name: "inbox worker", session: "worker", restriction: "inbox"},
		{name: "meeting origin", session: "worker", origin: "meeting"},
		{name: "meeting followup", session: "worker", origin: "meeting_followup"},
		{name: "inbox before origin persistence", session: "worker", listed: "inbox"},
		{name: "unreadable origin", session: "worker", err: errors.New("unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := WorkerCodeModeCheck(t.Context(), "node", tc.session,
				func(context.Context, string) (string, bool) { return tc.restriction, tc.guest },
				func(context.Context, string, string) (string, string, string, string, bool, error) {
					return tc.origin, "", "", "", tc.origin != "", tc.err
				},
				func(context.Context, string, string) (proto.Session, bool) {
					return proto.Session{Origin: tc.listed}, true
				})
			if check() != tc.want {
				t.Fatalf("origin admission = %v, want %v", check(), tc.want)
			}
		})
	}
}
