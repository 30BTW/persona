//go:build !windows

package planstarttest_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// An Antigravity start that asked for auto and runs with bypassPermissions says so, also after the node restarts. One
// that asked for bypassPermissions does not.
func TestAgyStartRecordsTheModeItBecame(t *testing.T) {
	const degraded, native = "agy-degraded", "agy-native"
	h := newVisitorNodeHarness(t, "", nil)
	// An earlier test may have left its own agy in the package's launcher cache, which would start in a terminal.
	if _, err := h.call("launchers.list", map[string]any{"refresh": true}); err != nil {
		t.Fatalf("refresh launchers: %v", err)
	}
	rt := connectRORuntime(t, h, "agy", "agy", "agy", roCaps(true, true, true, false, false))
	rt.mu.Lock()
	rt.startPermMode = proto.ModeBypass
	rt.mu.Unlock()
	stored := map[string]json.RawMessage{}
	for id, mode := range map[string]string{degraded: "auto", native: proto.ModeBypass} {
		started, raw, err := roStart(t, h, "agy", id, map[string]any{"permission_mode": mode, "enforce_readonly": false})
		if err != nil || started.AutoDegraded != (id == degraded) {
			t.Fatalf("start in %s: %v %s", mode, err, raw)
		}
		state := waitROState(t, h, id, "app_mode")
		if state["app_mode"] != proto.ModeBypass || state["auto_degraded"] == true != (id == degraded) || state["launcher"] != "agy" {
			t.Fatalf("recorded of a start in %s: %v", mode, state)
		}
		stored[id], _ = json.Marshal(state)
	}

	h = newVisitorNodeHarness(t, "", stored)
	rt = connectRORuntime(t, h, "agy", "agy", "agy", roCaps(true, true, true, false, false))
	for id := range stored {
		rt.notifySession(id, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h, id, rt.id)
		raw, err := h.call("sessions.list", map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		var list struct {
			Sessions []proto.Session `json:"sessions"`
		}
		_ = json.Unmarshal(raw, &list)
		for _, row := range list.Sessions {
			if row.SessionID == id && row.AutoDegraded != (id == degraded) {
				t.Errorf("%s after a restart: auto_degraded %v", id, row.AutoDegraded)
			}
		}
	}
}

// A runtime's accepted start fills in the directory a session's record lacks and leaves one it has, whatever directory
// the runtime reports.
func TestAcceptedStartKeepsTheRecordedDirectory(t *testing.T) {
	const known, lacking, recorded = "agy-known-directory", "agy-no-directory", "/recorded/project"
	h := newVisitorNodeHarness(t, "", map[string]json.RawMessage{
		known:   json.RawMessage(`{"launcher":"agy","cwd":"` + recorded + `"}`),
		lacking: json.RawMessage(`{"launcher":"agy"}`),
	})
	// An earlier test may have left its own agy in the package's launcher cache, which would start in a terminal.
	if _, err := h.call("launchers.list", map[string]any{"refresh": true}); err != nil {
		t.Fatalf("refresh launchers: %v", err)
	}
	connectRORuntime(t, h, "agy", "agy", "agy", roCaps(true, true, true, false, false))
	for id, want := range map[string]string{known: recorded, lacking: h.cwd} {
		if _, raw, err := roStart(t, h, "agy", id, map[string]any{"permission_mode": proto.ModeBypass, "enforce_readonly": false}); err != nil {
			t.Fatalf("start %s: %v %s", id, err, raw)
		}
		if state := waitROState(t, h, id, "app_mode"); state["cwd"] != want {
			t.Errorf("%s started in %s is recorded in %v, want %s", id, h.cwd, state["cwd"], want)
		}
	}
}
