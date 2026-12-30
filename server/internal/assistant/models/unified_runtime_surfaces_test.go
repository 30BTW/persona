package models

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A single connected runtime has the same identity on three read surfaces. It is not a
// credentialed provider and a session-capable runtime does not automatically acquire model.run.
func TestUnifiedRuntimeSourceAcrossModelSettings(t *testing.T) {
	c, host := purposeRuntimeFixture(t)
	const id = purposeRuntimeProvider
	start := modelRecordOf(t, c, "agent.new")
	background := modelRecordOf(t, c, "kb")
	readConnections := func(query, role string) json.RawMessage {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/launchers"+query, nil)
		if role != "" {
			r.Header.Set(assistantwire.RoleHeader, role)
		}
		w := httptest.NewRecorder()
		host.ServeHTTP(w, r)
		var root map[string]json.RawMessage
		readPurposeRuntimeJSON(t, w, &root)
		return root["runtime_sources"]
	}
	for _, tc := range [][2]string{{"", "full"}, {"?runtime_sources=1", ""}, {"?runtime_sources=1", roleExtension}} {
		if extra := readConnections(tc[0], tc[1]); extra != nil {
			t.Errorf("unrequested or scoped runtime inventory: %s", extra)
		}
	}
	var rows []struct {
		Machine   string `json:"machine_id"`
		Name      string `json:"name"`
		Assistant bool   `json:"assistant"`
		Start     bool   `json:"agent_start"`
		OneShot   bool   `json:"single_call"`
	}
	if err := json.Unmarshal(readConnections("?runtime_sources=1", "full"), &rows); err != nil {
		t.Fatal(err)
	}
	matching := 0
	for _, row := range rows {
		if row.Name == purposeRuntimeExternal {
			t.Fatal("external inventory exposed by the connections picker")
		}
		if row.Machine == "server" && "launcher."+row.Name == id {
			matching++
			if !row.Start || !row.Assistant || row.OneShot {
				t.Errorf("unexpected capabilities: %+v", row)
			}
		}
	}
	if matching != 1 {
		t.Fatalf("expected exactly one machine runtime, found %d", matching)
	}
	for _, use := range []string{"agent.new", "assistant", PurposeMain, "kb"} {
		detail := getPurposeRuntimeDetail(t, host, use, "full")
		if have, want := slices.Contains(detail.Purpose.ProviderIDs, id), use != "kb"; have != want {
			t.Errorf("%s offers runtime: %v, want %v", use, have, want)
		}
	}
	var sw assistantwire.ModelSwitchSources
	readPurposeRuntimeJSON(t, purposeRuntimeRequest(host, http.MethodGet, "/switch-sources?runtime_sources=1", "full", ""), &sw)
	if !slices.ContainsFunc(sw.Sources, func(row assistantwire.ModelSwitchSource) bool { return row.Provider == id }) {
		t.Error("switch source missing for the bound runtime")
	}
	if !reflect.DeepEqual(start, modelRecordOf(t, c, "agent.new")) || !reflect.DeepEqual(background, modelRecordOf(t, c, "kb")) {
		t.Error("opening settings changed defaults")
	}
}
