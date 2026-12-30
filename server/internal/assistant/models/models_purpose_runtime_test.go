package models

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	purposeRuntimePath     = "/api/v1/model-config"
	purposeRuntimeProvider = "launcher.dsh"
	purposeRuntimeOther    = "other-box"
	purposeRuntimeExternal = proto.ExternalLauncherPrefix + "0123456789abcdef0123456789abcdef"
)

func purposeRuntimeFixture(t *testing.T) (*Component, *serviceHost) {
	t.Helper()
	s, f, _ := modelService(t)
	f.sessions[purposeRuntimeOther] = nil
	f.zshrc = map[string][]proto.Launcher{
		"server": {
			{Name: "claude", Source: "builtin", Agent: "claude"},
			{Name: "dsh", Source: "dsh", Agent: "dsh", Assistant: true, Model: "Runtime display label"},
			{Name: "agent-only", Source: "dsh", Agent: "dsh"},
			{Name: purposeRuntimeExternal, Source: proto.ExternalLauncherSource, Assistant: true,
				External: &proto.ExternalLauncher{ID: "0123456789abcdef0123456789abcdef", Name: "External fixture"}},
		},
		purposeRuntimeOther: {
			{Name: "dsh", Source: "dsh", Agent: "dsh", Assistant: true},
			{Name: "other-runtime", Source: "dsh", Agent: "dsh", Assistant: true},
		},
	}
	return s, f
}

type purposeRuntimeDetail struct {
	Purpose   ModelPurpose    `json:"purpose"`
	Providers []ModelProvider `json:"providers"`
}

func purposeRuntimeRequest(f *serviceHost, method, path, role, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, purposeRuntimePath+path, strings.NewReader(body))
	if role != "" {
		r.Header.Set(assistantwire.RoleHeader, role)
	}
	w := httptest.NewRecorder()
	f.ServeHTTP(w, r)
	return w
}

func readPurposeRuntimeJSON(t *testing.T, w *httptest.ResponseRecorder, dst any) {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", w.Code, w.Body)
	}
	if err := json.Unmarshal(w.Body.Bytes(), dst); err != nil {
		t.Fatal(err)
	}
}

func getPurposeRuntimeDetail(t *testing.T, f *serviceHost, id, role string) purposeRuntimeDetail {
	t.Helper()
	var out purposeRuntimeDetail
	readPurposeRuntimeJSON(t, purposeRuntimeRequest(f, http.MethodGet, "/purposes/"+id, role, ""), &out)
	return out
}

func purposeRuntimeHasProvider(providers []ModelProvider, id string) bool {
	return slices.ContainsFunc(providers, func(p ModelProvider) bool { return p.ID == id })
}

func TestAssistantPurposeRuntimeCandidates(t *testing.T) {
	s, f := purposeRuntimeFixture(t)
	if purposeRuntimeHasProvider(s.ModelProviders(t.Context()), purposeRuntimeProvider) {
		t.Fatal("fixture already has DSH in the global provider catalog")
	}
	parentBefore := modelRecordOf(t, s, "assistant")
	childBefore := modelRecordOf(t, s, PurposeMain)

	for _, id := range []string{"assistant", PurposeMain} {
		t.Run(id, func(t *testing.T) {
			baseline := getPurposeRuntimeDetail(t, f, id+"?view=inheritance", "full")
			got := getPurposeRuntimeDetail(t, f, id, "full")
			p := got.Purpose
			if p.MachineID != "server" || !slices.Contains(p.ProviderIDs, purposeRuntimeProvider) {
				t.Fatalf("purpose %s on %q offers %v, want %s on server", id, p.MachineID, p.ProviderIDs, purposeRuntimeProvider)
			}
			var n int
			for _, v := range got.Providers {
				if v.ID == purposeRuntimeProvider {
					n++
					if v.Kind != "launcher" || v.Agent != "dsh" || v.Model != "" || !slices.Equal(v.Machines, []string{"server"}) {
						t.Errorf("invalid runtime provider: %+v", v)
					}
				}
			}
			if n != 1 {
				t.Errorf("response has %d runtime provider rows, want 1", n)
			}
			for _, excluded := range []string{"launcher.other-runtime", "launcher.agent-only", "launcher." + purposeRuntimeExternal} {
				if slices.Contains(p.ProviderIDs, excluded) || purposeRuntimeHasProvider(got.Providers, excluded) {
					t.Errorf("purpose %s exposes ineligible provider %s", id, excluded)
				}
			}
			// A caller-supplied machine cannot override the purpose's binding.
			other := getPurposeRuntimeDetail(t, f, id+"?machine="+purposeRuntimeOther, "full")
			if other.Purpose.MachineID != p.MachineID || !slices.Equal(other.Purpose.ProviderIDs, p.ProviderIDs) {
				t.Errorf("machine query changed %s's candidate scope to %q with %v", id, other.Purpose.MachineID, other.Purpose.ProviderIDs)
			}
			if p.Revision != baseline.Purpose.Revision || p.Override != baseline.Purpose.Override || p.Effective != baseline.Purpose.Effective {
				t.Errorf("opening %s changed its binding: got (%d, %+v, %+v), want (%d, %+v, %+v)",
					id, p.Revision, p.Override, p.Effective, baseline.Purpose.Revision, baseline.Purpose.Override, baseline.Purpose.Effective)
			}
		})
	}
	for _, tc := range []struct{ id, role string }{
		{"assistant?view=inheritance", "full"}, {PurposeMain + "?view=inheritance", "full"},
		{"agent.new?view=inheritance", "full"}, {PurposeAgent, "full"}, {"assistant", roleExtension},
	} {
		got := getPurposeRuntimeDetail(t, f, tc.id, tc.role)
		if slices.Contains(got.Purpose.ProviderIDs, purposeRuntimeProvider) || purposeRuntimeHasProvider(got.Providers, purposeRuntimeProvider) {
			t.Errorf("purpose %s (%s) was enriched with %s", tc.id, tc.role, purposeRuntimeProvider)
		}
	}
	agent := getPurposeRuntimeDetail(t, f, "agent.new", "full")
	for _, id := range []string{purposeRuntimeProvider, "launcher.agent-only"} {
		i := slices.IndexFunc(agent.Providers, func(v ModelProvider) bool { return v.ID == id })
		if i < 0 || !slices.Contains(agent.Purpose.ProviderIDs, id) {
			t.Fatalf("agent.new did not offer %q: %+v", id, agent)
		}
		if provider := agent.Providers[i]; provider.Model != "" || !slices.Equal(provider.Machines, []string{"server"}) {
			t.Errorf("agent.new provider = %+v, want only the server catalog and no inferred model", provider)
		}
	}
	var catalog inheritanceCatalog
	readPurposeRuntimeJSON(t, purposeRuntimeRequest(f, http.MethodGet, "?view=inheritance", "full", ""), &catalog)
	if purposeRuntimeHasProvider(catalog.Providers, purposeRuntimeProvider) {
		t.Error("inheritance catalog exposed the runtime provider row")
	}
	for _, id := range []string{"assistant", PurposeMain, "agent.new", PurposeAgent} {
		if p := inheritanceTestRow(t, catalog, id); slices.Contains(p.ProviderIDs, purposeRuntimeProvider) {
			t.Errorf("inheritance catalog purpose %s was enriched with %s", id, purposeRuntimeProvider)
		}
	}
	if parentAfter, childAfter := modelRecordOf(t, s, "assistant"), modelRecordOf(t, s, PurposeMain); !reflect.DeepEqual(parentAfter, parentBefore) || !reflect.DeepEqual(childAfter, childBefore) {
		t.Fatalf("opening editors changed persisted bindings: assistant %+v -> %+v; main %+v -> %+v", parentBefore, parentAfter, childBefore, childAfter)
	}
	markPurposeRuntimeMachineOffline(f)
	for _, id := range []string{"assistant", PurposeMain} {
		got := getPurposeRuntimeDetail(t, f, id, "full")
		if slices.Contains(got.Purpose.ProviderIDs, purposeRuntimeProvider) || purposeRuntimeHasProvider(got.Providers, purposeRuntimeProvider) {
			t.Errorf("purpose %s still offers the runtime while its bound machine is offline", id)
		}
	}
}

func markPurposeRuntimeMachineOffline(f *serviceHost) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.devices = []assistantwire.Device{
		{ID: "server"}, {ID: purposeRuntimeOther, Online: true, Reachable: true},
	}
}

func TestLegacyAntigravityProviderCatalogRemainsAvailable(t *testing.T) {
	_, f := purposeRuntimeFixture(t)
	f.mu.Lock()
	f.zshrc["server"] = append(f.zshrc["server"], proto.Launcher{Name: "agy", Agent: "agy", Source: "agy", Assistant: true})
	f.mu.Unlock()
	const modelID = "gemini-4-neon-high"
	f.answerNode(assistantwire.DeviceLaunchersModels, func(device string, raw json.RawMessage) (any, error) {
		var p struct{ Name, Purpose string }
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if device != "server" || p.Name != "agy" || p.Purpose != "" {
			return nil, fmt.Errorf("legacy agy catalog changed routing: %s %+v", device, p)
		}
		return proto.LauncherModels{Agent: "agy", Models: []proto.AgentModel{{ID: modelID}}}, nil
	})
	for _, query := range []string{"", "?machine=server"} {
		var out struct {
			proto.LauncherModels
			Machine string `json:"machine"`
		}
		readPurposeRuntimeJSON(t, purposeRuntimeRequest(f, http.MethodGet, "/providers/launcher.agy/models"+query, "full", ""), &out)
		if out.Machine != "server" || out.Agent != "agy" || len(out.Models) != 1 || out.Models[0].ID != modelID || out.ModelPolicy != proto.ModelPolicyFixed {
			t.Fatalf("legacy agy catalog %q lost policy or rows: %+v", query, out)
		}
	}
	markPurposeRuntimeMachineOffline(f)
	got := getPurposeRuntimeDetail(t, f, "assistant", "full")
	if !purposeRuntimeHasProvider(got.Providers, "launcher.agy") {
		t.Errorf("legacy agy provider missing while its machine is offline: %+v", got.Providers)
	}
}

func TestAgentDefaultRuntimeRequiresCompleteFleetInventory(t *testing.T) {
	s, f := purposeRuntimeFixture(t)
	for _, scenario := range []string{"timeout", "partial", "missing", "conflicting"} {
		t.Run(scenario, func(t *testing.T) {
			f.answerNode(assistantwire.DeviceLaunchersList, func(device string, _ json.RawMessage) (any, error) {
				if device == "server" {
					return LauncherListing{Launchers: []proto.Launcher{{Name: "agent-only", Source: "dsh", Agent: "dsh"}}}, nil
				}
				switch scenario {
				case "timeout":
					return nil, context.DeadlineExceeded
				case "partial":
					return LauncherListing{Partial: true, Launchers: []proto.Launcher{}}, nil
				case "missing":
					return LauncherListing{}, nil
				default:
					return LauncherListing{Launchers: []proto.Launcher{{Name: "agent-only", Source: "kiro", Agent: "kiro"}}}, nil
				}
			})
			before := modelRecordOf(t, s, "agent.new")
			detail := getPurposeRuntimeDetail(t, f, "agent.new", "full")
			if purposeRuntimeHasProvider(detail.Providers, "launcher.agent-only") || slices.Contains(detail.Purpose.ProviderIDs, "launcher.agent-only") {
				t.Fatalf("unsafe global candidate survived %s: %+v", scenario, detail)
			}
			patch := fmt.Sprintf(`{"revision":%d,"provider":"launcher.agent-only","model":"fixture/coding"}`, before.Revision)
			w := purposeRuntimeRequest(f, http.MethodPatch, "/purposes/agent.new", "full", patch)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("global save accepted %s inventory: %d %s", scenario, w.Code, w.Body)
			}
			if after := modelRecordOf(t, s, "agent.new"); !reflect.DeepEqual(after, before) {
				t.Fatalf("refused global save changed the record: %+v -> %+v", before, after)
			}
			f.mu.Lock()
			probed := slices.ContainsFunc(f.calls, func(call assistantwire.DeviceCall) bool {
				return call.Method == assistantwire.DeviceLaunchersModelCheck
			})
			f.mu.Unlock()
			if probed {
				t.Fatal("unsafe global save reached a model check")
			}
		})
	}
}

func TestAgentDefaultRuntimeReaderPrecondition(t *testing.T) {
	s, f := purposeRuntimeFixture(t)
	initial := getPurposeRuntimeDetail(t, f, "agent.new", "full")
	if !slices.ContainsFunc(initial.Providers, func(p ModelProvider) bool {
		return p.ID == purposeRuntimeProvider && p.RuntimeMachine == "server"
	}) {
		t.Fatalf("agent.new did not advertise the server reader: %+v", initial.Providers)
	}
	before := modelRecordOf(t, s, "agent.new")
	markPurposeRuntimeMachineOffline(f) // other-box still offers DSH, but must not stand in for server
	patch := fmt.Sprintf(`{"revision":%d,"provider":%q,"model":"fixture/coding","runtime_machine":"server"}`, before.Revision, purposeRuntimeProvider)
	w := purposeRuntimeRequest(f, http.MethodPatch, "/purposes/agent.new", "full", patch)
	if w.Code != http.StatusConflict || !reflect.DeepEqual(modelRecordOf(t, s, "agent.new"), before) {
		t.Fatalf("stale reader should conflict before writing: %d %s", w.Code, w.Body)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if slices.ContainsFunc(f.calls, func(call assistantwire.DeviceCall) bool {
		return call.Method == assistantwire.DeviceLaunchersModelCheck
	}) {
		t.Fatal("stale reader reached a model check")
	}
}

func TestMachineRuntimeSourcesRequireCompleteLane(t *testing.T) {
	s, f := purposeRuntimeFixture(t)
	for _, partial := range []bool{true, false} {
		f.answerNode(assistantwire.DeviceLaunchersList, func(string, json.RawMessage) (any, error) {
			return LauncherListing{Partial: partial, Launchers: []proto.Launcher{{Name: "dsh", Source: "dsh", Agent: "dsh", Assistant: true}}}, nil
		})
		s.InvalidateLauncherListCache("server")
		sources, err := s.runtimeModelSources(t.Context(), "server")
		if err != nil || len(sources) != 1 || sources[0].Assistant == partial || sources[0].AgentStart == partial {
			t.Fatalf("partial=%v: expected one descriptive row, selectable only when complete; got %+v, %v", partial, sources, err)
		}
	}
}

func TestAssistantPurposeRuntimeModelCatalog(t *testing.T) {
	_, f := purposeRuntimeFixture(t)
	want := []proto.AgentModel{
		{ID: "fixture/alpha", Name: "Fixture Alpha", Default: true, Efforts: []string{"medium", "high"}, DefaultEffort: "medium"},
		{ID: "fixture/beta", Name: "Fixture Beta", Efforts: []string{"low"}, DefaultEffort: "low"},
	}
	agentModels := []proto.AgentModel{{ID: "fixture/coding", Name: "Fixture Coding", Efforts: []string{"high"}}}
	f.answerNode(assistantwire.DeviceLaunchersModels, func(device string, raw json.RawMessage) (any, error) {
		var p struct{ Name, Purpose string }
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if device == "server" && p.Name == "dsh" && p.Purpose == "assistant" {
			return proto.LauncherModels{Agent: "dsh", Models: want, EffortRule: proto.EffortRuleListed}, nil
		}
		if device == "server" && p.Name == "agent-only" && p.Purpose == "" {
			return proto.LauncherModels{Agent: "dsh", Models: agentModels, EffortRule: proto.EffortRuleListed}, nil
		}
		// A query that is routed anywhere else appears successful but returns a different catalog.
		return proto.LauncherModels{Agent: "dsh", Models: []proto.AgentModel{{ID: "fixture/unrelated"}}}, nil
	})
	countModelCalls := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		n := 0
		for _, c := range f.calls {
			if c.Method == assistantwire.DeviceLaunchersModels {
				n++
			}
		}
		return n
	}
	path := func(name, query string) string { return "/providers/launcher." + name + "/models" + query }
	var out struct {
		proto.LauncherModels
		Machine string `json:"machine"`
	}
	readPurposeRuntimeJSON(t, purposeRuntimeRequest(f, http.MethodGet, path("dsh", "?machine=server"), "full", ""), &out)
	if out.Machine != "server" || out.Agent != "dsh" || out.EffortRule != proto.EffortRuleListed || !reflect.DeepEqual(out.Models, want) {
		t.Fatalf("catalog = %+v on %q, want exact DSH rows %+v on server", out.LauncherModels, out.Machine, want)
	}
	if n := countModelCalls(); n != 1 {
		t.Fatalf("successful catalog used %d model discovery calls, want 1", n)
	}
	for _, tc := range []struct{ label, name, query, role string }{
		{"no machine", "dsh", "", "full"},
		{"unbound online machine also has DSH", "dsh", "?machine=" + purposeRuntimeOther, "full"},
		{"unknown machine", "dsh", "?machine=missing-box", "full"},
		{"other machine's runtime", "other-runtime", "?machine=server", "full"},
		{"runtime without assistant capability", "agent-only", "?machine=server", "full"},
		{"coding query without machine", "agent-only", "?purpose=agent.new", "full"},
		{"coding query on non-reader machine", "dsh", "?purpose=agent.new&machine=" + purposeRuntimeOther, "full"},
		{"extension coding query", "agent-only", "?purpose=agent.new&machine=server", roleExtension},
		{"external adapter", purposeRuntimeExternal, "?machine=server", "full"},
		{"extension role", "dsh", "?machine=server", roleExtension},
		{"missing role", "dsh", "?machine=server", ""},
	} {
		t.Run(tc.label, func(t *testing.T) {
			w := purposeRuntimeRequest(f, http.MethodGet, path(tc.name, tc.query), tc.role, "")
			if w.Code != http.StatusNotFound {
				t.Errorf("status = %d, want 404: %s", w.Code, w.Body)
			}
			if n := countModelCalls(); n != 1 {
				t.Errorf("refused lookup reached a model catalog: %d total calls, want 1", n)
			}
		})
	}
	// Decode into a fresh destination: JSON decoding reuses slice elements, leaving omitted fields intact.
	var coding struct {
		proto.LauncherModels
		Machine string `json:"machine"`
	}
	readPurposeRuntimeJSON(t, purposeRuntimeRequest(f, http.MethodGet, path("agent-only", "?purpose=agent.new&machine=server"), "full", ""), &coding)
	if coding.Machine != "server" || !reflect.DeepEqual(coding.Models, agentModels) || countModelCalls() != 2 {
		t.Fatalf("agent-only catalog returned %+v; calls = %d", coding, countModelCalls())
	}

	// The bound machine's cached launcher must not let an offline lookup reach either node.
	markPurposeRuntimeMachineOffline(f)
	w := purposeRuntimeRequest(f, http.MethodGet, path("dsh", "?machine=server"), "full", "")
	if w.Code != http.StatusNotFound || countModelCalls() != 2 {
		t.Fatalf("offline runtime lookup: status %d, total catalog calls %d; want 404 with no new call", w.Code, countModelCalls())
	}
}

func TestAssistantPurposeRuntimeSaveAndInheritance(t *testing.T) {
	s, f := purposeRuntimeFixture(t)
	var checked []string // protected by f.mu, held when the fake answers a node call
	f.answerNode(assistantwire.DeviceLaunchersModelCheck, func(device string, raw json.RawMessage) (any, error) {
		var p struct{ Name, Model, Purpose string }
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if device != "server" || p.Name != "dsh" || p.Purpose != "assistant" {
			return nil, fmt.Errorf("unexpected model check on %q: %+v", device, p)
		}
		checked = append(checked, p.Model)
		if p.Model != "fixture/alpha" && p.Model != "fixture/beta" {
			return nil, fmt.Errorf("fixture rejected model %q", p.Model)
		}
		return map[string]string{"agent": "dsh"}, nil
	})
	patch := func(id string, rev int64, model, effort string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"revision":%d,"provider":%q,"model":%q,"effort":%q}`, rev, purposeRuntimeProvider, model, effort)
		return purposeRuntimeRequest(f, http.MethodPatch, "/purposes/"+id, "full", body)
	}
	parent := getPurposeRuntimeDetail(t, f, "assistant", "full").Purpose
	for _, tc := range []struct{ model, effort string }{
		{"fixture/unlisted", "high"}, {"fixture/alpha", "bogus"},
	} {
		w := patch("assistant", parent.Revision, tc.model, tc.effort)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid model/effort (%s, %s): %d %s", tc.model, tc.effort, w.Code, w.Body)
		}
		if rec := modelRecordOf(t, s, "assistant"); rec.Revision != parent.Revision || rec.Binding != parent.Override {
			t.Fatalf("invalid selection changed parent: %+v", rec)
		}
	}
	var saved purposeRuntimeDetail
	readPurposeRuntimeJSON(t, patch("assistant", parent.Revision, "fixture/alpha", "high"), &saved)
	want := assistantwire.ModelBinding{Provider: purposeRuntimeProvider, Model: "fixture/alpha", Effort: "high"}
	if saved.Purpose.Revision != parent.Revision+1 || saved.Purpose.Override != want {
		t.Fatalf("saved parent = %+v, want override %+v at revision %d", saved.Purpose, want, parent.Revision+1)
	}
	child := getPurposeRuntimeDetail(t, f, PurposeMain, "full").Purpose
	if child.Effective != want || child.Override != (assistantwire.ModelBinding{}) || child.Inheritance == nil || child.Inheritance.ParentID.String() != "assistant" {
		t.Fatalf("main did not inherit the saved assistant selection: %+v", child)
	}
	readPurposeRuntimeJSON(t, patch(PurposeMain, child.Revision, "fixture/beta", "low"), &saved)
	wantChild := assistantwire.ModelBinding{Provider: purposeRuntimeProvider, Model: "fixture/beta", Effort: "low"}
	if got := getPurposeRuntimeDetail(t, f, PurposeMain, "full").Purpose; got.Override != wantChild || got.Effective != wantChild || got.Revision != child.Revision+1 {
		t.Fatalf("main's override did not round-trip: %+v", got)
	}
	if got := getPurposeRuntimeDetail(t, f, "assistant", "full").Purpose; got.Override != want || got.Revision != parent.Revision+1 {
		t.Fatalf("saving main changed its parent: %+v", got)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if want := []string{"fixture/unlisted", "fixture/alpha", "fixture/beta"}; !slices.Equal(checked, want) {
		t.Errorf("node checked %v, want %v (invalid effort must stop before the node check)", checked, want)
	}
}
