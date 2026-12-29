package featurechoice

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/settingshape"
)

func TestTrialsAreEveryChoiceWithASettingOfItsOwn(t *testing.T) {
	var want []string
	labs := settingshape.Keys[assistantwire.UILabs]()
	for _, key := range (&Settings{}).SegmentKeys() {
		if !slices.Contains(labs, key) && !strings.HasPrefix(key, "feature_") && key != "labs_seen" {
			want = append(want, key)
		}
	}
	if got := Trials(); !slices.Equal(got, want) {
		t.Fatalf("trials %v, stored %v", got, want)
	}
	for _, name := range Trials() {
		var s Settings
		s.Try(name, new(false))
		raw, err := json.Marshal(s)
		if err != nil || !strings.Contains(string(raw), `"`+name+`":false`) || s.Trial(name) == nil || *s.Trial(name) || !s.Tries() {
			t.Errorf("%s is saved as %s (%v)", name, raw, err)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("an unknown trial was read")
		}
	}()
	Settings{}.Trial("no_such_trial")
}

func TestApplyTakesOnlyTheTrialsARequestMakes(t *testing.T) {
	var saved, request Settings
	for raw, into := range map[string]*Settings{
		`{"feature_channel":"beta","verify_drawer":true,"covered_by_task":true,"agents_highlights":true}`: &saved,
		`{"feature_channel":"dev","verify_drawer":false,"covered_by_task":false}`:                         &request,
	} {
		if err := json.Unmarshal([]byte(raw), into); err != nil {
			t.Fatal(err)
		}
	}
	saved.Apply(request)
	if saved.Channel() != "beta" || saved.Labs().VerifyDrawer != assistantwire.LabOn || *saved.Trial("covered_by_task") || !*saved.Trial("agents_highlights") {
		t.Fatalf("applied %+v", saved)
	}
}

func TestTheMainTrayFilterFollowsTheOwnersChoice(t *testing.T) {
	for _, c := range []struct {
		name, stored string
		want         bool
	}{
		{"no choice on stable", `{}`, false},
		{"on, on stable", `{"main_tray_exclude_directions":true}`, true},
		{"off, on dev", `{"feature_channel":"dev","main_tray_exclude_directions":false}`, false},
	} {
		var s Settings
		if err := json.Unmarshal([]byte(c.stored), &s); err != nil {
			t.Fatal(c.name, err)
		}
		if got := s.On(featurechannel.FeatureMainTrayExcludeDirections()); got != c.want {
			t.Errorf("%s: on = %v, want %v", c.name, got, c.want)
		}
	}
}
