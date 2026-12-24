package featurechanneladapt

import (
	"fmt"
	"strconv"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The registry is built once and every read shares it, so reading or extending it never changes what later reads see.
func TestTheSharedRegistryIsBuiltOnceAndStaysUnchanged(t *testing.T) {
	if allocs := testing.AllocsPerRun(100, func() { _ = registryAll() }); allocs != 0 {
		t.Errorf("registryAll allocates %v times per read, want 0", allocs)
	}
	before := FromSettings(featurechannel.ChannelDev(), assistantwire.UILabs{}, Record{})
	func() {
		defer func() {
			if recover() == nil {
				t.Error("adding a feature the registry already holds is no defect")
			}
		}()
		registryAll().With(featurechannel.NewEntry(featurechannel.FeatureVerifyDrawer(), featurechannel.StageBeta()))
	}()
	if after := decideFromSettings(featurechannel.ChannelDev(), assistantwire.UILabs{}, Record{}, nil); render(before) != render(after) {
		t.Errorf("the shared registry changed: %s became %s", render(before), render(after))
	}
}

// What the cache hands back is what the uncached decision says, for every choice of every setting, channel and module,
// on the first call and on the ones the cache answers.
func TestACachedDecisionIsTheUncachedDecision(t *testing.T) {
	modules := [][]featurechannel.Module{nil, {featurechannel.ModuleHealth()}}
	channels := []featurechannel.Channel{featurechannel.ChannelStable(), featurechannel.ChannelBeta(), featurechannel.ChannelDev()}
	for _, field := range managerFields() {
		for _, choice := range []string{"null", "true", "false"} {
			labs, r := settingsWith(t, field.name, choice)
			for _, c := range channels {
				for _, m := range modules {
					want := decideFromSettings(c, labs, r, m)
					for call := 0; call < 2; call++ {
						if got := FromSettings(c, labs, r, m...); render(got) != render(want) {
							t.Fatalf("%s = %s on %v with %d modules, call %d: got %s, want %s", field.name, choice, c, len(m), call, render(got), render(want))
						}
					}
				}
			}
		}
	}
}

// A choice that changes is read at once: no earlier answer outlives it, in either direction, for any setting.
func TestAChangedSettingIsReadAtOnce(t *testing.T) {
	needsModule := map[string]bool{"health_main_chat": true, "health_strength_atlas": true}
	for _, field := range managerFields() {
		for _, choice := range []string{"true", "false", "true", "null", "false", "true"} {
			labs, r := settingsWith(t, field.name, choice)
			want := choice == "true" && !needsModule[field.name]
			if got := FromSettings(featurechannel.ChannelStable(), labs, r).On(field.feature); got != want {
				t.Errorf("%s = %s read back as %v, want %v", field.name, choice, got, want)
			}
			if got := FromSettings(featurechannel.ChannelStable(), labs, r, featurechannel.ModuleHealth()).On(field.feature); got != (choice == "true") {
				t.Errorf("%s = %s with the health module read back as %v, want %v", field.name, choice, got, choice == "true")
			}
		}
	}
	kept := Record{FeatureKeptPrevious: []string{"verify_drawer"}}
	if FromSettings(featurechannel.ChannelStable(), assistantwire.UILabs{}, kept).On(featurechannel.FeatureVerifyDrawer()) {
		t.Error("a kept previous behavior is not off")
	}
	if !FromSettings(featurechannel.ChannelBeta(), assistantwire.UILabs{}, Record{}).On(featurechannel.FeatureVerifyDrawer()) {
		t.Error("a feature turned on by its channel is off after one kept it off")
	}
}

// Every input the decision reads is part of the cache key: changing any one of them, alone, gives another key. The
// key reads Record through the same choices() the decision reads, so a setting cannot reach the decision and miss the key.
func TestEveryInputOfTheDecisionIsPartOfTheKey(t *testing.T) {
	stable := featurechannel.ChannelStable()
	base := keyOf(stable, assistantwire.UILabs{}, Record{}, nil)

	names := map[string]bool{}
	for _, c := range (Record{}).choices() {
		if c.name == "" || names[c.name] {
			t.Fatalf("choices() holds %q twice or none: recordChoices is %d", c.name, recordChoices)
		}
		names[c.name] = true
	}
	for name := range labsByName(assistantwire.UILabs{}) {
		names[name] = true
	}
	for name := range names {
		for _, choice := range []string{"true", "false"} {
			labs, r := settingsWith(t, name, choice)
			if keyOf(stable, labs, r, nil) == base {
				t.Errorf("%s = %s is not part of the key", name, choice)
			}
		}
	}

	others := map[string]settingsKey{
		"channel":     keyOf(featurechannel.ChannelBeta(), assistantwire.UILabs{}, Record{}, nil),
		"kept":        keyOf(stable, assistantwire.UILabs{}, Record{FeatureKeptPrevious: []string{"verify_drawer"}}, nil),
		"more kept":   keyOf(stable, assistantwire.UILabs{}, Record{FeatureKeptPrevious: []string{"verify_drawer", "code_projects"}}, nil),
		"module":      keyOf(stable, assistantwire.UILabs{}, Record{}, []featurechannel.Module{featurechannel.ModuleHealth()}),
		"two modules": keyOf(stable, assistantwire.UILabs{}, Record{}, []featurechannel.Module{featurechannel.ModuleHealth(), featurechannel.ModuleHealth()}),
	}
	seen := map[settingsKey]string{base: "base"}
	for name, k := range others {
		if prev, dup := seen[k]; dup {
			t.Errorf("%s and %s have the same key", name, prev)
		}
		seen[k] = name
	}
}

// render is every feature's answer in order, to compare two decisions.
func render(fs featurechannel.Features) string {
	var out renderer
	fs.Accept(&out)
	return out.text
}

type renderer struct{ text string }

func (r *renderer) VisitFeature(f featurechannel.Feature, stage featurechannel.Stage, on featurechannel.Toggle, from featurechannel.Source) {
	r.text += fmt.Sprintf("%s %T %v %v;", f.Wire(), stage, on == featurechannel.ToggleOn(), from == featurechannel.SourceOverride())
}

// Readers and writers of different settings at once: no data race (go test -race), and every reader sees the answer
// for its own settings.
func TestConcurrentReadersEachSeeTheirOwnSettings(t *testing.T) {
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				on := (g+i)%2 == 0
				r := Record{AgentsHighlights: &on, FeatureKeptPrevious: []string{strconv.Itoa(g % 3)}}
				labs := assistantwire.UILabs{CodeProjects: assistantwire.LabChoiceOf(&on)}
				fs := FromSettings(featurechannel.ChannelStable(), labs, r)
				if got := fs.On(featurechannel.FeatureAgentsHighlights()); got != on {
					t.Errorf("agents_highlights = %v read back as %v", on, got)
					return
				}
				if got := fs.On(featurechannel.FeatureCodeProjects()); got != on {
					t.Errorf("code_projects = %v read back as %v", on, got)
					return
				}
			}
		}()
	}
	wg.Wait()
}

// The cache never holds more than its limit, however many different settings it sees, and still answers right.
func TestTheCacheStaysBounded(t *testing.T) {
	var d decisionCache
	var fs featurechannel.Features
	for i := 0; i < 3*decisionCacheLimit; i++ {
		d.put(settingsKey{kept: strconv.Itoa(i)}, fs)
		if len(d.m) > decisionCacheLimit {
			t.Fatalf("after %d puts the cache holds %d", i+1, len(d.m))
		}
	}
	last := settingsKey{kept: strconv.Itoa(3*decisionCacheLimit - 1)}
	if _, ok := d.get(last); !ok {
		t.Error("the latest decision is not kept")
	}
}

// A repeated read of the same settings allocates nothing (the cache answers) where the decision it replaces allocates
// dozens of times: the regression this cache exists for (the manager asks on every read of a feature switch).
func TestARepeatedReadAllocatesNothing(t *testing.T) {
	on := true
	labs := assistantwire.UILabs{CodeProjects: assistantwire.LabOn}
	r := Record{AgentsHighlights: &on, FeatureKeptPrevious: []string{"verify_drawer"}}
	c, m := featurechannel.ChannelStable(), featurechannel.ModuleHealth()
	FromSettings(c, labs, r, m)
	hit := testing.AllocsPerRun(200, func() { _ = FromSettings(c, labs, r, m).On(featurechannel.FeatureCollaborationRoles()) })
	miss := testing.AllocsPerRun(50, func() {
		_ = decideFromSettings(c, labs, r, []featurechannel.Module{m}).On(featurechannel.FeatureCollaborationRoles())
	})
	t.Logf("allocations per read: cached %v, uncached %v", hit, miss)
	if hit > 0 {
		t.Errorf("a cached read allocates %v times, want 0", hit)
	}
	if miss < 30 {
		t.Errorf("the uncached decision allocates %v times; the comparison no longer shows the saving", miss)
	}
}

func BenchmarkFromSettingsCached(b *testing.B) {
	on := true
	labs, r := assistantwire.UILabs{CodeProjects: assistantwire.LabOn}, Record{AgentsHighlights: &on}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		FromSettings(featurechannel.ChannelStable(), labs, r, featurechannel.ModuleHealth()).On(featurechannel.FeatureCollaborationRoles())
	}
}

func BenchmarkFromSettingsUncached(b *testing.B) {
	on := true
	labs, r := assistantwire.UILabs{CodeProjects: assistantwire.LabOn}, Record{AgentsHighlights: &on}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		decideFromSettings(featurechannel.ChannelStable(), labs, r, []featurechannel.Module{featurechannel.ModuleHealth()}).On(featurechannel.FeatureCollaborationRoles())
	}
}
