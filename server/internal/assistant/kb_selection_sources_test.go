package assistant

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The manager-advertised importable sources (K2b of #16266): with the knowledge-history module the
// list is the connectors.archives projection filtered to history-capable sources, sorted by id;
// without the importer layer the manager says unavailable instead of letting clients guess.
func TestKBSelectionSourcesAdvertisesHistorySources(t *testing.T) {
	needsKnowledgeUIModule(t)
	f := newFakeHub()
	f.answerApp(AppConnectors, assistantwire.ConnectorsArchives, func(json.RawMessage) (any, error) {
		return assistantwire.Archives{Archives: []assistantwire.ArchiveSource{
			{ID: "zebra", History: true},
			{ID: "anchors", History: true, HistoryAnchors: true},
			{ID: "archive-only", History: false},
			{ID: "mail", History: false, Media: true},
		}}, nil
	})
	s := kbServiceOn(t, f, newKBStore(), t.TempDir(), nil)

	w := selectionCall(t, s, "GET", "/api/v1/kb/selection/sources", "", roleFull)
	if w.Code != 200 {
		t.Fatalf("HTTP %d: %s", w.Code, w.Body)
	}
	var out selectionSourcesBody
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Available || out.Reason != "" {
		t.Fatalf("the importer is present: %+v", out)
	}
	if len(out.Sources) != 2 {
		t.Fatalf("only history sources are advertised: %+v", out.Sources)
	}
	if out.Sources[0].ID != "anchors" || !out.Sources[0].HistoryAnchors {
		t.Fatalf("sorted anchors first with its flag: %+v", out.Sources[0])
	}
	if out.Sources[1].ID != "zebra" || out.Sources[1].HistoryAnchors {
		t.Fatalf("zebra second without anchors flag: %+v", out.Sources[1])
	}
	if n := len(f.appParams(AppConnectors, assistantwire.ConnectorsArchives)); n != 1 {
		t.Fatalf("the archives projection was asked %d times", n)
	}
}

// Without the importer layer (compiled out under persona_core_only / persona_without_knowledge_history,
// or switched off) the advertisement is an explicit unavailable list, and the connectors are not asked.
func TestKBSelectionSourcesUnavailableWithoutImporter(t *testing.T) {
	f := newFakeHub()
	asked := false
	f.answerApp(AppConnectors, assistantwire.ConnectorsArchives, func(json.RawMessage) (any, error) {
		asked = true
		return assistantwire.Archives{Archives: []assistantwire.ArchiveSource{{ID: "chat", History: true}}}, nil
	})
	s := kbServiceOn(t, f, newKBStore(), t.TempDir(), nil)
	s.ui = nil // exactly the handler's predicate for a build without the module or a switched-off module

	w := selectionCall(t, s, "GET", "/api/v1/kb/selection/sources", "", roleFull)
	if w.Code != 200 {
		t.Fatalf("HTTP %d: %s", w.Code, w.Body)
	}
	var out selectionSourcesBody
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Available || out.Reason != knowledge.SelectionSourcesReasonHistoryUnavailable || len(out.Sources) != 0 {
		t.Fatalf("expected an explicit unavailable advertisement: %+v", out)
	}
	if asked {
		t.Fatal("the connectors projection must not be asked without the importer")
	}
}

// A disabled knowledge base answers the same 503 codes as the candidates route.
func TestKBSelectionSourcesKBOff(t *testing.T) {
	f := newFakeHub()
	f.hello.KB = &assistantwire.KBSettings{Off: true}
	s := kbServiceOn(t, f, newKBStore(), t.TempDir(), nil)

	w := selectionCall(t, s, "GET", "/api/v1/kb/selection/sources", "", roleFull)
	if w.Code != 503 {
		t.Fatalf("HTTP %d: %s", w.Code, w.Body)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["code"] != assistantwire.CodeKBDisabled {
		t.Fatalf("code %v body %s", body["code"], w.Body)
	}
}

// selectionSourcesBody is GET /api/v1/kb/selection/sources' answer, as a client reads it.
type selectionSourcesBody struct {
	Available bool   `json:"available"`
	Reason    string `json:"reason"`
	Sources   []struct {
		ID             string `json:"id"`
		HistoryAnchors bool   `json:"history_anchors"`
	} `json:"sources"`
}
