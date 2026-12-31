//go:build !windows

package fullclient

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func focusCalls(f *fakeHerdr) []string {
	return f.trace("pane.focus", "pane.get", "workspace.focus", "tab.focus")
}

func TestFocusRequestMovesHerdrFocusAndIsRememberedAsOurs(t *testing.T) {
	m, f, show, pushes := focusViews(t)
	fo := focuserOf(t, m)
	ctx := context.Background()
	m.reportFocus(ctx, fo)
	m.views.show(&client{id: "hc_1"})
	f.reset()

	// A plain shell by its address.
	m.requestFocus(json.RawMessage(`{"client_id":"hc_1","session_id":"pane:w2:p3"}`))
	fullWait(t, 3*time.Second, "pane.focus", func() bool { return len(focusCalls(f)) > 0 })
	if got := focusCalls(f); len(got) != 1 || got[0] != `pane.focus {"pane_id":"w2:p3"}` {
		t.Fatalf("herdr calls = %v", got)
	}
	// The echo of our own focus comes back as Persona's, naming the view that asked.
	show("w2", "w2:t1", "w2:p3")
	m.reportFocus(ctx, fo)
	if p := nextFocus(t, pushes); p["source"] != "persona" || p["client_id"] != "hc_1" || p["pane_id"] != "w2:p3" {
		t.Fatalf("the echo = %v", p)
	}

	// An agent by its session id.
	f.reset()
	m.requestFocus(json.RawMessage(`{"client_id":"hc_1","session_id":"` + sidA + `"}`))
	fullWait(t, 3*time.Second, "pane.focus", func() bool { return len(focusCalls(f)) > 0 })
	if got := focusCalls(f); len(got) != 1 || got[0] != `pane.focus {"pane_id":"w1:p1"}` {
		t.Fatalf("herdr calls = %v", got)
	}
}

func TestFocusRequestIsRefusedWithoutAViewOrForAPaneThatIsNotThere(t *testing.T) {
	m, f, _, _ := focusViews(t)
	f.reset()
	m.requestFocus(json.RawMessage(`{"client_id":"hc_nobody","session_id":"pane:w2:p3"}`))
	m.views.show(&client{id: "hc_1"})
	m.requestFocus(json.RawMessage(`{"client_id":"hc_1","session_id":"pane:w9:p9"}`))
	m.requestFocus(json.RawMessage(`{"client_id":"hc_1","session_id":""}`))
	time.Sleep(300 * time.Millisecond) // sleep-ok: the queue runs on its own; herdr must not be asked meanwhile
	if got := focusCalls(f); len(got) != 0 {
		t.Fatalf("herdr was asked to focus: %v", got)
	}
}

func TestFocusRequestsOfOneViewReplaceEachOther(t *testing.T) {
	m, f, _, _ := focusViews(t)
	m.views.show(&client{id: "hc_1"})
	f.reset()
	for _, id := range []string{"pane:w1:p2", "pane:w2:p3", sidA} {
		m.requestFocus(json.RawMessage(`{"client_id":"hc_1","session_id":"` + id + `"}`))
	}
	fullWait(t, 3*time.Second, "the last focus", func() bool {
		got := focusCalls(f)
		return len(got) > 0 && got[len(got)-1] == `pane.focus {"pane_id":"w1:p1"}`
	})
}

func TestFocusFallsBackToWorkspaceAndTabOnAnOlderHerdr(t *testing.T) {
	m, f, _, _ := focusViews(t)
	m.views.show(&client{id: "hc_1"})
	f.reply("pane.focus", herdrFail{Code: "invalid_request", Message: "unknown variant `pane.focus`"})
	f.reply("pane.get", map[string]any{"pane": map[string]any{"pane_id": "w2:p3", "tab_id": "w2:t1", "workspace_id": "w2"}})
	f.reset()
	m.requestFocus(json.RawMessage(`{"client_id":"hc_1","session_id":"pane:w2:p3"}`))
	want := []string{`pane.focus {"pane_id":"w2:p3"}`, `pane.get {"pane_id":"w2:p3"}`, `workspace.focus {"workspace_id":"w2"}`, `tab.focus {"tab_id":"w2:t1"}`}
	fullWait(t, 3*time.Second, "the fallback", func() bool { return len(focusCalls(f)) >= len(want) })
	got := focusCalls(f)
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("herdr calls = %v, want %v", got, want)
		}
	}
}
