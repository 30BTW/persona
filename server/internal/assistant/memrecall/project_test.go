package memrecall

import (
	"slices"
	"testing"
)

func TestNormalizeProject(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"  Proj-Alpha \t ", "proj-alpha"},
		{"   \t\n ", ""},
		{"scope:project:Proj-Alpha", "proj-alpha"},
		{"  SCOPE:PROJECT:  Proj-Alpha  ", "proj-alpha"},
		{"project:Proj-Beta", "proj-beta"},
		{"scope:project:project:Proj-Gamma", "proj-gamma"},
		{"scope:project:", ""},
		{"scope:project:   ", ""},
		{"global", ""},
		{"scope:project:GLOBAL", ""},
		{"  Alpha   Platform ", "alpha platform"},
	}
	for _, tc := range cases {
		if got := NormalizeProject(tc.in); got != tc.want {
			t.Errorf("NormalizeProject(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestEntryProjectMatch verifies unified project matching invariants:
// prefix scope:project:<slug> and bare slug/display name equivalence, other-project
// exclusion without bare-mention bleed, multi-tag handling, and global preservation.
func TestEntryProjectMatch(t *testing.T) {
	cases := []struct {
		name      string
		subjects  []string
		slug      string
		projName  string
		wantScope bool
		wantMatch bool
	}{
		{"prefix exact slug", []string{"scope:project:proj-alpha", "deploy"}, "proj-alpha", "Alpha Platform", true, true},
		{"prefix case and whitespace normalized", []string{"  SCOPE:PROJECT: Proj-Alpha  "}, "  PROJ-ALPHA ", "", true, true},
		{"prefix exact display name", []string{"scope:project:Alpha Platform"}, "proj-alpha", "Alpha Platform", true, true},
		{"prefix non-matching other project", []string{"scope:project:proj-beta", "deploy"}, "proj-alpha", "Alpha Platform", true, false},
		{"prefix other project with bare target mention does not bleed", []string{"scope:project:proj-beta", "proj-alpha", "Alpha Platform"}, "proj-alpha", "Alpha Platform", true, false},
		{"prefix superstring is not a match", []string{"scope:project:proj-alpha-v2"}, "proj-alpha", "", true, false},
		{"multi-tag keeps match after other project", []string{"scope:project:proj-beta", "scope:project:proj-alpha", "deploy"}, "proj-alpha", "", true, true},
		{"multi-tag global plus other project excluded", []string{"scope:global", "scope:project:proj-beta"}, "proj-alpha", "", true, false},
		{"bare slug exact match equivalent to prefix", []string{"proj-alpha", "deploy"}, "proj-alpha", "Alpha Platform", false, true},
		{"bare display name exact match equivalent to prefix", []string{"Alpha  Platform", "deploy"}, "proj-alpha", "Alpha Platform", false, true},
		{"bare other project remains unscoped global", []string{"proj-beta", "deploy"}, "proj-alpha", "Alpha Platform", false, false},
		{"empty project prefix ignored as global", []string{"scope:project:", "scope:project:   "}, "proj-alpha", "", false, false},
		{"global tag only preserved", []string{"scope:global", "deploy"}, "proj-alpha", "", false, false},
		{"no tags preserved", nil, "proj-alpha", "", false, false},
		{"empty filter still detects explicit project scope", []string{"scope:project:proj-alpha"}, "", "", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hasScope, matches := EntryProjectMatch(tc.subjects, tc.slug, tc.projName)
			if hasScope != tc.wantScope || matches != tc.wantMatch {
				t.Fatalf("EntryProjectMatch(%v, %q, %q) = (%v, %v), want (%v, %v)",
					tc.subjects, tc.slug, tc.projName, hasScope, matches, tc.wantScope, tc.wantMatch)
			}
		})
	}
}

// TestResolveProject verifies project matching with leader auto-fallback and non-inference for main/unbound sessions.
func TestResolveProject(t *testing.T) {
	cases := []struct {
		name      string
		explicit  string
		isLeader  bool
		boundSlug string
		boundName string
		wantSlug  string
		wantName  string
	}{
		{"main empty explicit stays empty", "", false, "proj-alpha", "Alpha Platform", "", ""},
		{"main explicit normalized", "  Proj-Beta ", false, "proj-alpha", "Alpha Platform", "proj-beta", ""},
		{"leader empty explicit falls back to bound project", "", true, "proj-alpha", "Alpha Platform", "proj-alpha", "Alpha Platform"},
		{"leader explicit matching bound keeps display name", "  SCOPE:PROJECT:Proj-Alpha ", true, "proj-alpha", "Alpha Platform", "proj-alpha", "Alpha Platform"},
		{"leader explicit other project overrides bound", "  Proj-Beta ", true, "proj-alpha", "Alpha Platform", "proj-beta", ""},
		{"leader without bound project stays empty", "", true, "", "", "", ""},
		{"leader bound display name only fallback", "", true, "", "Alpha Platform", "alpha platform", "Alpha Platform"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotSlug, gotName := ResolveProject(tc.explicit, tc.isLeader, tc.boundSlug, tc.boundName)
			if gotSlug != tc.wantSlug || gotName != tc.wantName {
				t.Fatalf("ResolveProject(%q, %v, %q, %q) = (%q, %q), want (%q, %q)",
					tc.explicit, tc.isLeader, tc.boundSlug, tc.boundName, gotSlug, gotName, tc.wantSlug, tc.wantName)
			}
		})
	}
}

func TestUniqueQueryTermsAndScoreEntry(t *testing.T) {
	terms := UniqueQueryTerms("  Deploy \t ALPHA deploy rollback ")
	want := []string{"deploy", "alpha", "rollback"}
	if !slices.Equal(terms, want) {
		t.Fatalf("UniqueQueryTerms = %v, want %v", terms, want)
	}
	matched, subj, exact := ScoreEntry(
		"Verify proj-alpha deploy checklist",
		"workflow",
		[]string{"alpha", "deploy-notes"},
		[]string{"ops"},
		[]string{"alpha", "deploy", "workflow", "absent"},
	)
	if matched != 3 || subj != 3 || exact != 2 {
		t.Fatalf("ScoreEntry = (%d, %d, %d), want (3, 3, 2)", matched, subj, exact)
	}
}
