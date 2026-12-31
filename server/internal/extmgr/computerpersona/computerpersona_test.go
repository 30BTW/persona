package computerpersona

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestResolveDeterministicBackendAndFailClosed(t *testing.T) {
	all := func(string) bool { return true }
	none := func(string) bool { return false }
	cases := []struct {
		name        string
		configured  string
		tool        string
		capable     Capability
		detected    string
		wantBackend string
		wantClosed  bool
	}{
		{"explicit native tree capable", nodeproto.PersonaControlBackend, "tree", all, "", nodeproto.PersonaControlBackend, false},
		{"explicit native batch capable", nodeproto.PersonaControlBackend, "batch", all, "", nodeproto.PersonaControlBackend, false},
		{"explicit native unavailable", nodeproto.PersonaControlBackend, "tree", none, "", nodeproto.PersonaControlBackend, true},
		{"explicit native run_steps unsupported", nodeproto.PersonaControlBackend, "run_steps", all, "", nodeproto.PersonaControlBackend, true},
		{"cua unchanged", "cua", "run_steps", all, "", "cua", false},
		{"lcu unchanged", "lcu", "run_steps", all, "", "lcu", false},
		{"auto prefers native tree", "auto", "tree", all, "", nodeproto.PersonaControlBackend, false},
		{"auto prefers native batch", "auto", "batch", all, "", nodeproto.PersonaControlBackend, false},
		{"auto tree falls back to lcu", "auto", "tree", none, "lcu", "lcu", false},
		{"auto tree falls back to auto", "auto", "tree", none, "", "auto", false},
		{"auto run_steps stays legacy", "auto", "run_steps", all, "lcu", "lcu", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := Resolve(tc.configured, tc.tool, tc.capable, func() *proto.Computer {
				if tc.detected == "" {
					return nil
				}
				return &proto.Computer{Backend: tc.detected}
			})
			if d.Backend != tc.wantBackend || d.FailClosed != tc.wantClosed {
				t.Fatalf("Resolve = %+v, want backend=%q failClosed=%v", d, tc.wantBackend, tc.wantClosed)
			}
			if d.FailClosed && d.Reason == "" {
				t.Fatal("fail-closed decision has no actionable reason")
			}
		})
	}
}

func TestFailurePreservesAmbiguousTarget(t *testing.T) {
	r := &proto.ComputerResult{Output: json.RawMessage(`{"ok":false,"op":"tree","code":"ambiguous_target","reason":"ambiguous target app \"Calculator\": 2 running processes"}`)}
	res := Failure(r)
	if res == nil || !res.IsError {
		t.Fatalf("Failure = %+v", res)
	}
	text := ""
	for _, c := range res.Content {
		text += c.Text
	}
	if !strings.Contains(text, "ambiguous_target") || !strings.Contains(text, "2 running processes") {
		t.Fatalf("refusal text = %q", text)
	}
	if Failure(&proto.ComputerResult{Output: json.RawMessage(`{"ok":true}`)}) != nil {
		t.Fatal("ok result treated as failure")
	}
	if Failure(&proto.ComputerResult{Output: json.RawMessage(`{"snapshot":"x"}`)}) != nil {
		t.Fatal("non-control JSON treated as failure")
	}
	if Failure(nil) != nil {
		t.Fatal("nil result treated as failure")
	}
}

func TestRunUnsupported(t *testing.T) {
	if !RunUnsupported(nodeproto.PersonaControlBackend) {
		t.Fatal("explicit persona_native must refuse run_steps/run_script")
	}
	for _, b := range []string{"cua", "lcu", "auto", ""} {
		if RunUnsupported(b) {
			t.Fatalf("RunUnsupported(%q) = true", b)
		}
	}
}
