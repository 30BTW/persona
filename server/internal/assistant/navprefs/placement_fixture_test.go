package navprefs_test

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/navprefs"
)

func TestPlacementFixtureLegacyNavigationWrite(t *testing.T) {
	data, err := os.ReadFile("../../../../spec/fixtures/ui-placements/activation.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []struct {
			Input struct {
				RetiredNavigation navprefs.Record `json:"retired_navigation"`
				LegacyWrite       navprefs.Record `json:"legacy_write"`
			}
			Expected struct {
				LegacyNavigation navprefs.Record `json:"legacy_navigation"`
			}
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	c := fixture.Cases[0]
	if err := c.Input.LegacyWrite.Check(); err != nil {
		t.Fatal(err)
	}
	navigation := c.Input.RetiredNavigation
	changed := map[string]any{}
	navigation.Apply(c.Input.LegacyWrite, changed)
	if want := c.Expected.LegacyNavigation; !reflect.DeepEqual(navigation, want) {
		t.Fatalf("navigation after reconnect = %+v, want %+v", navigation, want)
	}
	if len(changed) != 2 || changed["pages"] == nil || changed["overview"] == nil {
		t.Fatalf("reconnect must only write pages and overview: %+v", changed)
	}
	if navigation.Tabs == nil || len(*navigation.Tabs) != 0 {
		t.Fatal("reconnect lost the explicit empty phone pins")
	}
}
