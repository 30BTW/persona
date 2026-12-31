package featurechanneladapt

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
)

// settingsWith is the Labs choices and record whose only choice is the field name set to choice ("null", "true" or
// "false"), wherever the manager keeps that field.
func settingsWith(t *testing.T, name, choice string) (assistantwire.UILabs, Record) {
	t.Helper()
	doc := []byte(`{"` + name + `":` + choice + `}`)
	var r Record
	strict := json.NewDecoder(bytes.NewReader(doc))
	strict.DisallowUnknownFields()
	if strict.Decode(&r) == nil {
		return assistantwire.UILabs{}, r
	}
	var labs assistantwire.UILabs
	strict = json.NewDecoder(bytes.NewReader(doc))
	strict.DisallowUnknownFields()
	if err := strict.Decode(&labs); err != nil {
		t.Fatalf("%s is in neither the Labs choices nor the record: %v", name, err)
	}
	return labs, r
}

// On the stable channel, every feature a manager setting stores is on exactly when the owner turned it on, as the
// manager read these settings before featurechannel: no choice and off are off.
func TestOnTheStableChannelAChoiceIsWhatTheSettingSays(t *testing.T) {
	for _, field := range managerFields() {
		for _, tc := range []struct {
			choice string
			want   bool
		}{{"null", false}, {"false", false}, {"true", true}} {
			labs, r := settingsWith(t, field.name, tc.choice)
			if got := FromSettings(featurechannel.ChannelStable(), labs, r).On(field.feature); got != tc.want {
				t.Errorf("%s = %s: on is %v, want %v", field.name, tc.choice, got, tc.want)
			}
		}
	}
}

// The Labs choices and the record hold every feature managerFields lists, and nothing else: no defect.
func TestTheSettingsHoldEveryManagerField(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("FromSettings raised %v", r)
		}
	}()
	FromSettings(featurechannel.ChannelStable(), assistantwire.UILabs{}, Record{})
}

// A channel past stable turns on what the owner did not choose, by stage; a choice still wins.
func TestTheChannelDecidesWhatTheOwnerDidNotChoose(t *testing.T) {
	labs, r := settingsWith(t, "review_report", "false")
	beta := FromSettings(featurechannel.ChannelBeta(), labs, r)
	if beta.On(featurechannel.FeatureReviewReport()) {
		t.Error("an explicit off lost to the beta channel")
	}
	if !beta.On(featurechannel.FeatureVerifyDrawer()) {
		t.Error("a beta feature nobody chose is off on the beta channel")
	}
}

// Retired Labs keys still decode from old profiles and client requests. Every historical choice must
// pass the settings/spec drift check and leave the listed feature set unchanged.
func TestRetiredLabsChoiceIsToleratedAndIgnored(t *testing.T) {
	health := domaintest.Ok(t, ModuleFromWire("health"))
	wantCount := len(managerFields()) + len(deviceFeatures())
	for _, name := range []string{"health_main_chat", "health_strength_atlas", "hide_leader_view_bar", "sidebar_derived_nav", "todo_detail_layout"} {
		for _, choice := range []string{"null", "false", "true"} {
			labs, r := settingsWith(t, name, choice)
			r.FeatureChannel = "stable"
			func() {
				defer func() {
					if rec := recover(); rec != nil {
						t.Fatalf("%s=%s raised %v", name, choice, rec)
					}
				}()
				view := Channels(labs, r)
				if got := len(view.Features); got != wantCount {
					t.Fatalf("%s=%s listed %d features, want %d", name, choice, got, wantCount)
				}
				if name == "health_strength_atlas" && !FromSettings(featurechannel.ChannelStable(), labs, r).On(featurechannel.FeatureHealthStrengthAtlas()) {
					t.Fatalf("health_strength_atlas=%s: graduated feature must stay on", choice)
				}
				if name == "health_main_chat" && FromSettings(featurechannel.ChannelDev(), labs, r, health).On(featurechannel.FeatureHealthMainChat()) {
					t.Fatalf("health_main_chat=%s: withdrawn feature must stay off on dev with Health", choice)
				}
			}()
		}
	}
}
