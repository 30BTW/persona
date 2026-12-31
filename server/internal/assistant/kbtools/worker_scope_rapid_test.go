package kbtools

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

const (
	scopeGeneralDoc = "remember-00000000000000000000000a"
	scopeBetaDoc    = "remember-00000000000000000000000b"
	scopeMixedDoc   = "remember-00000000000000000000000c"
)

// scopeSources maps every candidate reference to the projects it draws on.
// A nil list marks a reference that no worker may read in any state.
var scopeSources = map[string][]string{
	"project:beta": {"beta"}, "project:gamma": {"gamma"}, "project:bare": {"bare"}, "project:restricted": nil, "project:merged": nil, "project:missing": nil,
	"shared:" + scopeGeneralDoc: {}, "shared:" + scopeBetaDoc: {"beta"}, "shared:" + scopeMixedDoc: {"beta", "gamma"},
	"remember-" + scopeGeneralDoc: nil, "external:foreign.md": nil, "person:beta": nil, "chat:beta": nil, "": nil,
}

// scopeState is the live host state: how each project stands and which notes are shared.
type scopeState struct {
	Projects map[string]string // open, local or ignored
	Unshared []string          // documents without a worker grant
}

type scopeEntry struct {
	Refs, Tags, Places []string
	Observation        bool
}

func openScope() scopeState {
	return scopeState{Projects: map[string]string{"beta": "open", "gamma": "open", "bare": "open"}}
}

// allowed restates the rule from the inputs alone: every source must be open
// now, and every project tag or location must belong to one of those sources.
func (s scopeState) allowed(in scopeEntry) ([]string, bool) {
	projects := []string{}
	for _, ref := range in.Refs {
		from := scopeSources[ref]
		if from == nil || slices.ContainsFunc(s.Unshared, func(id string) bool { return ref == "shared:"+id }) {
			return nil, false
		}
		for _, slug := range from {
			if s.Projects[slug] != "open" {
				return nil, false
			}
			projects = append(projects, slug)
		}
	}
	for _, slug := range slices.Concat(in.Tags, in.Places) {
		if !slices.Contains(projects, slug) {
			return nil, false
		}
	}
	slices.Sort(projects)
	return slices.Compact(projects), len(in.Places) <= 1
}

type scopeFixture struct{ e *kb.Engine }

var scopeDocs = map[string][]string{scopeGeneralDoc: nil, scopeBetaDoc: {"beta"}, scopeMixedDoc: {"beta", "gamma"}}

func newScopeFixture(t *testing.T) scopeFixture {
	t.Helper()
	f := scopeFixture{newHost(t).e}
	for _, slug := range []string{"beta", "gamma", "bare", "restricted", "merged"} {
		p := &kb.Project{Slug: slug, Name: slug, Status: "active"}
		switch slug { // Ordinary writes never undo these two, so they are not toggled states.
		case "restricted":
			p.SensitiveCategories = []string{"health"}
		case "merged":
			p.Status = "merged"
		}
		if err := f.e.Store.PutProject(p); err != nil {
			t.Fatal(err)
		}
		if slug != "bare" { // A live project can have no summary.
			if err := f.e.Store.PutSummary(kb.KindProject, slug, "Browser gate"); err != nil {
				t.Fatal(err)
			}
		}
	}
	return f
}

func (f scopeFixture) apply(t rapid.TB, s scopeState) {
	t.Helper()
	for slug, mode := range s.Projects {
		p := &kb.Project{Slug: slug, Name: slug, Status: "active"}
		switch mode {
		case "local":
			p.LocalOnly = true
		case "ignored":
			p.Status = mode
		}
		if err := f.e.Store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}
	for id, projects := range scopeDocs {
		tags := []string{kb.RememberTag}
		shared := !slices.Contains(s.Unshared, id)
		if shared {
			tags = append(tags, kb.WorkerShareTag)
		}
		if _, err := f.e.PutUserDoc(kb.DocWrite{ID: kbwire.DocID(id), Title: "Release", Body: "Browser gate", Tags: tags}, time.Now()); err != nil {
			t.Fatal(err)
		}
		doc, ok := f.e.Store.Item(kb.KindDoc, id)
		if !ok {
			t.Fatal("missing document", id)
		}
		doc.Projects = projects
		if err := f.e.Store.PutItem(doc); err != nil {
			t.Fatal(err)
		}
		// A store rule that kept the old state would make the verdict below meaningless.
		if doc, _ = f.e.Store.Item(kb.KindDoc, id); kb.SharedRemember(doc) != shared || !slices.Equal(doc.Projects, projects) {
			t.Fatalf("fixture document %s: %+v", id, doc)
		}
	}
	for slug, mode := range s.Projects {
		p, ok := f.e.Store.Project(slug)
		if !ok || p.LocalOnly != (mode == "local") || (p.Status == "active") != (mode != "ignored") {
			t.Fatalf("fixture project %s is not %s: %+v", slug, mode, p)
		}
	}
}

func (in scopeEntry) entry(t rapid.TB) memoryapp.Entry {
	t.Helper()
	w := wire.MemoryEntry{ID: "hit", Layer: "fact", Status: "active", Text: "Browser gate", SourceRef: in.Refs[0], SourceRefs: in.Refs, Observation: in.Observation}
	for i, slug := range in.Tags {
		w.Subjects = append(w.Subjects, []string{"project:", "scope:project:"}[i%2]+slug)
	}
	if len(in.Places) > 0 {
		w.Where = &wire.MemoryWhere{Mode: "limited"}
		for _, slug := range in.Places {
			w.Where.Places = append(w.Where.Places, wire.MemoryPlaceRef{Kind: "project", ID: wire.MemoryPlaceID(slug)})
		}
	}
	e, ok, _ := memoryapp.FromWire(w)
	if !ok {
		t.Fatalf("fixture entry rejected before the gate: %+v", in)
	}
	// The host marks a tagged live query result this way before the gate.
	return e.AtSource("memory", true, true)
}

func (f scopeFixture) check(t rapid.TB, s scopeState, in scopeEntry) ([]string, bool) {
	t.Helper()
	f.apply(t, s)
	facts := (workerScope{project: "atlas", all: true}).visible(context.Background(), nil, f.e, []memoryapp.Entry{in.entry(t)}, &workerRecallCounts{})
	if len(facts) == 0 {
		return nil, false
	}
	slices.Sort(facts[0].projects)
	return facts[0].projects, true
}

func drawScopeState(t *rapid.T, label string) scopeState {
	// Half the projects stay open, so mixed and fully open entries both occur.
	mode := rapid.SampledFrom([]string{"open", "open", "open", "open", "open", "local", "local", "ignored"})
	return scopeState{
		Projects: map[string]string{"beta": mode.Draw(t, label+" beta"), "gamma": mode.Draw(t, label+" gamma"), "bare": mode.Draw(t, label+" bare")},
		Unshared: rapid.SliceOfNDistinct(rapid.SampledFrom([]string{scopeGeneralDoc, scopeBetaDoc, scopeMixedDoc}), 0, 2, rapid.ID).Draw(t, label+" unshared"),
	}
}

func drawScopeEntry(t *rapid.T) scopeEntry {
	var open, all []string
	for ref, from := range scopeSources {
		all = append(all, ref)
		if from != nil {
			open = append(open, ref)
		}
	}
	slices.Sort(open)
	slices.Sort(all)
	ref := rapid.OneOf(rapid.SampledFrom(open), rapid.SampledFrom(open), rapid.SampledFrom(all))
	slug := rapid.SampledFrom([]string{"beta", "gamma", "restricted", "merged", "missing"})
	return scopeEntry{
		Refs:        rapid.SliceOfN(ref, 1, 4).Draw(t, "refs"),
		Tags:        rapid.SliceOfN(slug, 0, 2).Draw(t, "tags"),
		Places:      rapid.SliceOfNDistinct(slug, 0, 2, rapid.ID).Draw(t, "places"),
		Observation: rapid.Bool().Draw(t, "observation"),
	}
}

// One source, tag or location outside the open projects denies the whole
// entry, and a later change of state decides again without memory of the first.
func TestWorkerScopeDeniesAnyClosedSource(t *testing.T) {
	f := newScopeFixture(t)
	// Minimized examples: each has one closed part beside an open one.
	closed := func(slug, mode string) scopeState {
		s := openScope()
		s.Projects[slug] = mode
		return s
	}
	for _, tc := range []struct {
		name  string
		state scopeState
		in    scopeEntry
		want  bool
	}{
		{"no summary", openScope(), scopeEntry{Refs: []string{"project:bare"}}, true},
		{"local without summary", closed("bare", "local"), scopeEntry{Refs: []string{"project:bare"}}, false},
		{"both open", openScope(), scopeEntry{Refs: []string{"project:beta", "project:gamma"}, Tags: []string{"gamma"}, Places: []string{"beta"}}, true},
		{"second source closed", closed("gamma", "local"), scopeEntry{Refs: []string{"project:beta", "project:gamma"}}, false},
		{"second source private", openScope(), scopeEntry{Refs: []string{"project:beta", "remember-" + scopeGeneralDoc}}, false},
		{"note names a closed project", closed("gamma", "ignored"), scopeEntry{Refs: []string{"shared:" + scopeMixedDoc}}, false},
		{"note no longer shared", scopeState{Projects: openScope().Projects, Unshared: []string{scopeBetaDoc}}, scopeEntry{Refs: []string{"project:beta", "shared:" + scopeBetaDoc}}, false},
		{"second tag outside", openScope(), scopeEntry{Refs: []string{"project:beta"}, Tags: []string{"beta", "gamma"}}, false},
		{"location outside", openScope(), scopeEntry{Refs: []string{"project:beta"}, Places: []string{"gamma"}}, false},
	} {
		if projects, got := f.check(t, tc.state, tc.in); got != tc.want {
			t.Fatalf("%s: allowed=%v projects=%v", tc.name, got, projects)
		}
	}
	seen := map[string]int{}
	rapid.Check(t, func(t *rapid.T) {
		in := drawScopeEntry(t)
		verdicts := ""
		for _, label := range []string{"before", "after"} {
			s := drawScopeState(t, label)
			want, allow := s.allowed(in)
			projects, got := f.check(t, s, in)
			if got != allow || allow && !slices.Equal(projects, want) {
				t.Fatalf("%s: allowed=%v projects=%v, want %v %v\nstate=%+v\nentry=%+v", label, got, projects, allow, want, s, in)
			}
			verdicts += fmt.Sprintf("%v ", got)
		}
		seen[verdicts]++
	})
	t.Logf("before/after verdicts: %v", seen)
}
