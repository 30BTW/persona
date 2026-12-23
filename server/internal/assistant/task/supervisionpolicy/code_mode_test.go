package supervisionpolicy

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodeModeGuidanceOnStartAndResume(t *testing.T) {
	on := true
	for _, tc := range []struct {
		name, id, level string
		legacy          *bool
		params          map[string]any
		setup           func(*fake)
		want            bool
	}{
		{name: "off", id: main, level: "off"},
		{name: "legacy read", id: main, legacy: &on, want: true},
		{name: "primary start", level: "primary", want: true},
		{name: "write main resume", id: main, level: "write", want: true},
		{name: "ordinary assistant resume", id: "ordinary", level: "read", setup: func(f *fake) { f.list(assistantRow(home, "ordinary")) }, want: true},
		{name: "coding agent", id: "worker", level: "read", setup: func(f *fake) { f.list(proto.Session{MachineID: home, SessionID: "worker"}) }},
		{name: "guest start", level: "primary", params: map[string]any{"guest": "guest"}},
		{name: "guest resume", id: main, level: "primary", setup: func(f *fake) { f.guests = map[string]bool{"home/main": true} }},
		{name: "inbox start", level: "read", params: map[string]any{"origin": "inbox"}},
		{name: "meeting followup", level: "read", id: main, setup: func(f *fake) { f.origins = map[string]noted{main: {origin: "meeting_followup"}} }},
		{name: "background", id: bg, level: "primary"},
		{name: "restricted set", id: main, level: "primary", params: map[string]any{"tool_set": "supervise"}},
		{name: "routine", id: main, level: "primary", params: map[string]any{"task_execution": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			if tc.setup != nil {
				tc.setup(f)
			}
			p := tc.params
			if p == nil {
				p = map[string]any{}
			}
			p["supervision_instructions"] = "caller supplied"
			c := New(f)
			if err := c.PutInstructions(context.Background(), home, tc.id, p, tc.legacy, tc.level); err != nil {
				t.Fatal(err)
			}
			text := p["supervision_instructions"].(string)
			if strings.Contains(text, prompts.RenderCodeModeGuidance()) != tc.want || strings.Contains(text, "caller supplied") {
				t.Fatalf("guidance = %q, want enabled=%v", text, tc.want)
			}
			if tc.want {
				if err := c.PutInstructions(context.Background(), home, tc.id, p, tc.legacy, "off"); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(p["supervision_instructions"].(string), prompts.RenderCodeModeGuidance()) {
					t.Fatal("disabling Code Mode retained the previous turn's guidance")
				}
			}
		})
	}
}
