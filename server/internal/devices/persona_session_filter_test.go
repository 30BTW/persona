package devices

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

type personaFilterTestStore struct{ dirsStore }

func (s personaFilterTestStore) OlderPersonaStarts(_ context.Context, machine string) ([]string, error) {
	return []string{machine + "-old-start"}, nil
}

func supportPersonaFilter(m *Machine) {
	m.mu.Lock()
	m.info.Protocol = nodeproto.Version
	m.info.Capabilities = []string{nodeproto.PersonaStartedSessionsOnly}
	m.mu.Unlock()
}

func TestPersonaSessionFilterOverridesAllMachineDefaults(t *testing.T) {
	d, store, first, _ := dirsHub(t)
	d.opts.Store = personaFilterTestStore{dirsStore{store}}
	second := newMachine(d, MachineConfig{ID: "other", PersonaStartedSessionsOnly: true})
	if first.personaSessionFilter(t.Context()) || !second.personaSessionFilter(t.Context()) {
		t.Fatal("unset manager preference should keep the two file defaults")
	}
	for _, m := range []*Machine{first, second} {
		f := connectDirsNode(t, m)
		supportPersonaFilter(m)
		if err := d.opts.Store.PutSetting(t.Context(), personaSessionFilterKey, true); err != nil {
			t.Fatal(err)
		}
		m.applyPersonaSessionFilter(t.Context())
		m.configureNode(t.Context(), m.peer, nil, true)
		if err := d.opts.Store.PutSetting(t.Context(), personaSessionFilterKey, false); err != nil {
			t.Fatal(err)
		}
		m.applyPersonaSessionFilter(t.Context())
		f.mu.Lock()
		const key = "persona_started_sessions_only"
		wantOlder := `["` + m.cfg.ID + `-old-start"]`
		if len(f.configure) != 3 || string(f.configure[0][key]) != "true" || string(f.configure[0]["older_persona_starts"]) != wantOlder ||
			string(f.configure[1][key]) != "true" || string(f.configure[2][key]) != "false" {
			t.Errorf("%s live and reconnect configurations = %v", m.cfg.ID, f.configure)
		}
		f.mu.Unlock()
	}
}

// Legacy global routes (#18480) stay functional as the inherited default for computers without their own setting.
func TestPersonaSessionFilterRoutes(t *testing.T) {
	d, store, m, _ := dirsHub(t)
	d.opts.Store = personaFilterTestStore{dirsStore{store}}
	f := connectDirsNode(t, m)
	supportPersonaFilter(m)
	mux := d.Handler(http.NotFoundHandler())
	const path = "/api/v1/machines/persona-session-filter"
	if code, body := call(t, mux, "GET", path, ""); code != http.StatusOK || body["configured"] != false || body["on"] != false {
		t.Fatalf("unset filter = %d %v", code, body)
	}
	if code, _ := call(t, mux, "PUT", path, `{}`); code != http.StatusBadRequest {
		t.Fatalf("missing on = %d", code)
	}
	req := httptest.NewRequest("PUT", path, strings.NewReader(`{"on":true}`))
	req.Header.Set(assistantwire.RoleHeader, "answer")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("an answer-only device changed the filter: %d", rec.Code)
	}
	for i, choice := range []struct {
		json string
		on   bool
	}{{`{"on":true}`, true}, {`{"on":false}`, false}} {
		if code, body := call(t, mux, "PUT", path, choice.json); code != http.StatusOK || body["configured"] != true || body["on"] != choice.on {
			t.Fatalf("save filter = %d %v", code, body)
		}
		if code, body := call(t, mux, "GET", path, ""); code != http.StatusOK || body["configured"] != true || body["on"] != choice.on {
			t.Fatalf("saved filter = %d %v", code, body)
		}
		eventually(t, 2*time.Second, "the computer configured with the switch", func() bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			return len(f.configure) == i+1 && string(f.configure[i]["persona_started_sessions_only"]) == map[bool]string{true: "true", false: "false"}[choice.on]
		})
		if got := d.host().broadcastsOf("persona_session_filter"); len(got) != i+1 {
			t.Fatalf("apps told %d times, want %d", len(got), i+1)
		}
	}
}

// Per-computer switch (#26244): each computer has its own setting overriding legacy global and config file defaults,
// toggling one computer leaves every other computer untouched, pushes node.configure only to that computer's node,
// sends each computer's own value on reconnect and state.load, and broadcasts machine_id.
func TestMachinePersonaSessionFilterIsolationInheritanceAndReconnect(t *testing.T) {
	d, store, first, _ := dirsHub(t)
	d.opts.Store = personaFilterTestStore{dirsStore{store}}
	second := newMachine(d, MachineConfig{ID: "other", Name: "Other", Kind: kindLink, PersonaStartedSessionsOnly: true})
	d.addEntry(second)

	f1 := connectDirsNode(t, first)
	f2 := connectDirsNode(t, second)
	supportPersonaFilter(first)
	supportPersonaFilter(second)
	mux := d.Handler(http.NotFoundHandler())

	firstPath := "/api/v1/machines/" + first.cfg.ID + "/persona-session-filter"
	secondPath := "/api/v1/machines/" + second.cfg.ID + "/persona-session-filter"
	const legacyPath = "/api/v1/machines/persona-session-filter"
	const key = "persona_started_sessions_only"

	// 1. No stored setting yet: each computer inherits its own config file default with source="default".
	if code, body := call(t, mux, "GET", firstPath, ""); code != http.StatusOK || body["on"] != false || body["source"] != string(devicewire.PersonaSessionFilterSourceDefault) {
		t.Fatalf("first initial = %d %v", code, body)
	}
	if code, body := call(t, mux, "GET", secondPath, ""); code != http.StatusOK || body["on"] != true || body["source"] != string(devicewire.PersonaSessionFilterSourceDefault) {
		t.Fatalf("second initial = %d %v", code, body)
	}

	// 2. Legacy global default overrides file defaults for computers without a per-computer setting, still source="default".
	if code, _ := call(t, mux, "PUT", legacyPath, `{"on":false}`); code != http.StatusOK {
		t.Fatalf("legacy PUT off = %d", code)
	}
	if code, body := call(t, mux, "GET", firstPath, ""); code != http.StatusOK || body["on"] != false || body["source"] != string(devicewire.PersonaSessionFilterSourceDefault) {
		t.Fatalf("first inheriting legacy off = %d %v", code, body)
	}
	if code, body := call(t, mux, "GET", secondPath, ""); code != http.StatusOK || body["on"] != false || body["source"] != string(devicewire.PersonaSessionFilterSourceDefault) {
		t.Fatalf("second inheriting legacy off = %d %v", code, body)
	}
	eventually(t, 2*time.Second, "both computers inherit legacy off", func() bool {
		f1.mu.Lock()
		n1 := len(f1.configure)
		f1.mu.Unlock()
		f2.mu.Lock()
		n2 := len(f2.configure)
		f2.mu.Unlock()
		return n1 == 1 && n2 == 1
	})

	// 3. Enabling only on first: first becomes {on:true, source:"machine"}, second stays {on:false, source:"default"},
	// only first receives node.configure (with older_persona_starts), and the broadcast carries machine_id.
	if code, body := call(t, mux, "PUT", firstPath, `{"on":true}`); code != http.StatusOK || body["on"] != true || body["source"] != string(devicewire.PersonaSessionFilterSourceMachine) {
		t.Fatalf("first PUT on = %d %v", code, body)
	}
	if code, body := call(t, mux, "GET", firstPath, ""); code != http.StatusOK || body["on"] != true || body["source"] != string(devicewire.PersonaSessionFilterSourceMachine) {
		t.Fatalf("first GET after PUT = %d %v", code, body)
	}
	if code, body := call(t, mux, "GET", secondPath, ""); code != http.StatusOK || body["on"] != false || body["source"] != string(devicewire.PersonaSessionFilterSourceDefault) {
		t.Fatalf("second GET must stay unchanged = %d %v", code, body)
	}
	eventually(t, 2*time.Second, "only first configured on", func() bool {
		f1.mu.Lock()
		defer f1.mu.Unlock()
		return len(f1.configure) == 2 &&
			string(f1.configure[1][key]) == "true" &&
			string(f1.configure[1]["older_persona_starts"]) == `["`+first.cfg.ID+`-old-start"]`
	})
	f2.mu.Lock()
	if len(f2.configure) != 1 {
		t.Fatalf("second received unexpected configure calls after toggling first: %v", f2.configure)
	}
	f2.mu.Unlock()

	broadcasts := d.host().broadcastsOf("persona_session_filter")
	if len(broadcasts) != 2 {
		t.Fatalf("broadcasts = %d, want 2 (%s)", len(broadcasts), broadcasts)
	}
	var ev struct {
		Type      string `json:"type"`
		MachineID string `json:"machine_id"`
	}
	if err := json.Unmarshal(broadcasts[1], &ev); err != nil || ev.MachineID != first.cfg.ID {
		t.Fatalf("per-machine broadcast = %s (err=%v), want machine_id=%q", broadcasts[1], err, first.cfg.ID)
	}

	// 4. Changing legacy global default to true affects second (inherited), but NOT first (which has its own setting).
	if code, _ := call(t, mux, "PUT", firstPath, `{"on":false}`); code != http.StatusOK {
		t.Fatalf("first PUT off = %d", code)
	}
	eventually(t, 2*time.Second, "first configured off", func() bool {
		f1.mu.Lock()
		defer f1.mu.Unlock()
		return len(f1.configure) == 3 && string(f1.configure[2][key]) == "false"
	})
	if code, _ := call(t, mux, "PUT", legacyPath, `{"on":true}`); code != http.StatusOK {
		t.Fatalf("legacy PUT on = %d", code)
	}
	eventually(t, 2*time.Second, "second inherits legacy on", func() bool {
		f2.mu.Lock()
		defer f2.mu.Unlock()
		return len(f2.configure) == 2 &&
			string(f2.configure[1][key]) == "true" &&
			string(f2.configure[1]["older_persona_starts"]) == `["`+second.cfg.ID+`-old-start"]`
	})
	if code, body := call(t, mux, "GET", firstPath, ""); code != http.StatusOK || body["on"] != false || body["source"] != string(devicewire.PersonaSessionFilterSourceMachine) {
		t.Fatalf("first must keep its own off over legacy on = %d %v", code, body)
	}
	if code, body := call(t, mux, "GET", secondPath, ""); code != http.StatusOK || body["on"] != true || body["source"] != string(devicewire.PersonaSessionFilterSourceDefault) {
		t.Fatalf("second must inherit legacy on = %d %v", code, body)
	}
	f1.mu.Lock()
	if len(f1.configure) != 3 {
		t.Fatalf("first received unexpected configure from legacy default change: %v", f1.configure)
	}
	f1.mu.Unlock()

	// 5. Reconnect (configureNode) and state.load send each computer its own effective setting.
	first.configureNode(t.Context(), first.peer, nil, true)
	second.configureNode(t.Context(), second.peer, nil, true)
	f1.mu.Lock()
	if len(f1.configure) != 4 || string(f1.configure[3][key]) != "false" {
		t.Fatalf("first reconnect configure = %v, want false", f1.configure)
	}
	f1.mu.Unlock()
	f2.mu.Lock()
	if len(f2.configure) != 3 || string(f2.configure[2][key]) != "true" {
		t.Fatalf("second reconnect configure = %v, want true", f2.configure)
	}
	f2.mu.Unlock()

	rawFirstLoad, err := first.onRequest(t.Context(), "state.load", nil)
	if err != nil {
		t.Fatalf("first state.load: %v", err)
	}
	if _, hasOlder := rawFirstLoad.(map[string]any)["older_persona_starts"]; hasOlder {
		t.Fatalf("first state.load should omit older_persona_starts when off: %v", rawFirstLoad)
	}
	rawSecondLoad, err := second.onRequest(t.Context(), "state.load", nil)
	if err != nil {
		t.Fatalf("second state.load: %v", err)
	}
	gotOlder, _ := rawSecondLoad.(map[string]any)["older_persona_starts"].([]string)
	if !slices.Equal(gotOlder, []string{second.cfg.ID + "-old-start"}) {
		t.Fatalf("second state.load older_persona_starts = %v, want [%s-old-start]", gotOlder, second.cfg.ID)
	}
}

func TestMachinePersonaSessionFilterValidationAndAuth(t *testing.T) {
	d, store, m, _ := dirsHub(t)
	d.opts.Store = personaFilterTestStore{dirsStore{store}}
	mux := d.Handler(http.NotFoundHandler())

	// Unknown computer returns 404 for both GET and PUT.
	if code, _ := call(t, mux, "GET", "/api/v1/machines/missing/persona-session-filter", ""); code != http.StatusNotFound {
		t.Fatalf("unknown machine GET = %d, want 404", code)
	}
	if code, _ := call(t, mux, "PUT", "/api/v1/machines/missing/persona-session-filter", `{"on":true}`); code != http.StatusNotFound {
		t.Fatalf("unknown machine PUT = %d, want 404", code)
	}

	path := "/api/v1/machines/" + m.cfg.ID + "/persona-session-filter"
	if code, _ := call(t, mux, "PUT", path, `{}`); code != http.StatusBadRequest {
		t.Fatalf("missing on = %d, want 400", code)
	}
	req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(`{"on":true}`))
	req.Header.Set(assistantwire.RoleHeader, "answer")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("answer-only device PUT = %d, want 403", rec.Code)
	}
}
