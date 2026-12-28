package claude

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestBusyCLIPaneActivity(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000001"
	live := BgProc{sessionID: id, pid: 42, kind: "interactive", entrypoint: "cli", status: "busy"}
	row := proto.Session{Agent: "claude", SessionID: id, PaneID: "w1:p1", Status: proto.StatusUnknown}
	if !BusyCLI(live) {
		t.Fatal("a busy terminal claude does not count")
	}
	for _, tc := range []struct {
		name string
		edit func(*BgProc)
	}{
		{"idle", func(c *BgProc) { c.status = "idle" }},
		{"waiting", func(c *BgProc) { c.status = "waiting" }},
		{"spare", func(c *BgProc) { c.spare = true }},
		{"parked", func(c *BgProc) { c.parkedJobID = "job" }},
		{"background", func(c *BgProc) { c.kind = "bg" }},
		{"SDK", func(c *BgProc) { c.entrypoint = "sdk-go" }},
		{"missing PID", func(c *BgProc) { c.pid = 0 }},
	} {
		c := live
		tc.edit(&c)
		if BusyCLI(c) {
			t.Errorf("%s counted as busy", tc.name)
		}
	}
	for _, status := range []string{proto.StatusUnknown, proto.StatusOffline, "", proto.StatusBlocked, proto.StatusIdle, proto.StatusDone, proto.StatusInterrupted} {
		s := row
		s.Status = status
		want := status == proto.StatusUnknown || status == proto.StatusOffline || status == ""
		if LacksPaneActivity(s) != want {
			t.Errorf("host status %q is overridden: %v, want %v", status, !want, want)
		}
	}
	for name, edit := range map[string]func(*proto.Session){
		"another agent": func(s *proto.Session) { s.Agent = "codex" },
		"no pane":       func(s *proto.Session) { s.PaneID = "" },
		"outside row":   func(s *proto.Session) { s.SourceKind = proto.SourceClaudeBg },
		"starting":      func(s *proto.Session) { s.Starting = true },
		"assistant":     func(s *proto.Session) { s.Assistant = true },
	} {
		s := row
		edit(&s)
		if LacksPaneActivity(s) {
			t.Errorf("%s: its status is overridden", name)
		}
	}
}
