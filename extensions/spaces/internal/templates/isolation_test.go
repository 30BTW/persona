package templates

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

// A returned board is mutable. Editing it must not edit the shared
// template or any other space made earlier or later in the same process.
func TestAppliedSubscriptionBoardsOwnNestedFields(t *testing.T) {
	snapshot := func(v any) string {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	before := snapshot(All())
	a, first, _ := applied(t, "subscription", true)
	_, second, _ := applied(t, "subscription", true)
	original := snapshot(second)
	changed := map[string]bool{}
	for _, typ := range first.Types {
		for i, p := range typ.Props {
			switch p.Key {
			case "price":
				typ.Props[i].Name = "Renewal price"
			case "cycle":
				slices.Reverse(typ.Props[i].Options)
			case "amount":
				typ.Props[i].Unit = "credits"
			default:
				continue
			}
			changed[p.Key] = true
		}
		if typ.Key == "sub" {
			typ.Card.Pills[0] = "category"
			typ.Views[0].Name = "Workflow"
			typ.Views[1].Sort[0].Desc = true
			typ.Flow[0].Name = "Sample"
			for _, row := range first.Entities {
				if row.Status == "试用" {
					row.Status = "Sample"
				}
			}
		}
	}
	if len(changed) != 3 {
		t.Fatal(changed)
	}
	if err := a.Check(); err != nil {
		t.Fatal(err)
	}
	if snapshot(second) != original {
		t.Error("editing one board changed a sibling")
	}
	if snapshot(All()) != before {
		t.Error("a saved field mutated template data")
	}
	_, third, _ := applied(t, "subscription", true)
	if snapshot(third) != original {
		t.Error("a future board inherited previous edits")
	}
}

func TestTemplateIsolationAcrossEveryStarter(t *testing.T) {
	for _, tmpl := range All() {
		t.Run(tmpl.Key, func(t *testing.T) {
			first, err := Apply(&kernel.Base{Format: 1}, tmpl.Key, "", false, testNow)
			if err != nil {
				t.Fatal(err)
			}
			second, err := Apply(&kernel.Base{Format: 1}, tmpl.Key, "", false, testNow)
			if err != nil {
				t.Fatal(err)
			}
			prior, _ := json.Marshal(second.Types)
			for _, typ := range first.Types {
				for i := range typ.Props {
					typ.Props[i].Name = "Changed"
				}
				for i := range typ.Views {
					typ.Views[i].Name = "Renamed"
				}
			}
			after, _ := json.Marshal(second.Types)
			if string(after) != string(prior) {
				t.Fatal("new spaces share type data")
			}
		})
	}
}
