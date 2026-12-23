package lookupload

import (
	"encoding/json"
	"testing"
)

func TestLookWireAndPersistenceKeepBaselineIdentity(t *testing.T) {
	v := View{ID: "persona-visor", AppIcon: "persona-visor", Source: "builtin", Name: "Keep name"}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var old struct {
		ID   string `json:"id"`
		Icon string `json:"app_icon"`
	}
	json.Unmarshal(raw, &old)
	if old.ID != "jarvis" || old.Icon != "jarvis" {
		t.Fatal(string(raw))
	}
	var current View
	json.Unmarshal(raw, &current)
	if current.ID != "persona-visor" || current.Name != "Keep name" {
		t.Fatal(current)
	}
	raw, _ = json.Marshal(Choice{ID: "persona-circuit"})
	var kept map[string]any
	json.Unmarshal(raw, &kept)
	if kept["id"] != "jarvis-circuit" {
		t.Fatal(kept)
	}
}
