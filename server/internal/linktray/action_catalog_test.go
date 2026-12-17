package linktray

import (
	"regexp"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
)

// allActionIDs is every action the catalog can project, including the menu-only open-panel entry.
var allActionIDs = []string{
	ActPanel, ActReconnect, ActPair, ActRename, ActInstall, ActRestart,
	ActLogs, ActAutostart, ActQuit,
}

// TestMenuProjectsTheSameCatalogAsThePanel is the positive consistency check: for every sample state and every
// language, the native menu model and the panel's View.Actions are two projections of one catalog with identical
// labels, disabled and checked state.
func TestMenuProjectsTheSameCatalogAsThePanel(t *testing.T) {
	for _, l := range i18n.Langs {
		for _, sample := range Samples(now) {
			s := sample.Snapshot
			v := Build(l, s)
			rows := menuModel(l, s)
			if problems := menuConsistencyProblems(v.Actions, rows); len(problems) > 0 {
				t.Errorf("%s/%s: menu/panel drift: %s", l, sample.Name, strings.Join(problems, "; "))
			}
			// The action rows occur in the catalog order, with the menu-only open entry first.
			var got []string
			for _, r := range rows {
				if r.Kind == menuAction {
					got = append(got, r.ID)
				}
			}
			want := append([]string{ActPanel}, actionIDs(v.Actions)...)
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("%s/%s: menu order %v, want %v", l, sample.Name, got, want)
			}
		}
	}
}

// TestMenuStructuralInvariants checks the header, separators and grouping on every state: one state header, no
// duplicated action, and separators only between the three groups (never leading, trailing or doubled).
func TestMenuStructuralInvariants(t *testing.T) {
	for _, sample := range Samples(now) {
		rows := menuModel(i18n.En, sample.Snapshot)
		if len(rows) < 2 || rows[0].Kind != menuHeader || !strings.HasPrefix(rows[0].Label, "Persona Link · ") {
			t.Fatalf("%s: first row must be the state header: %+v", sample.Name, rows[0])
		}
		seen := map[string]bool{}
		var prev int
		havePrev := false
		sep := 0
		for i, r := range rows {
			switch r.Kind {
			case menuAction:
				if seen[r.ID] {
					t.Errorf("%s: duplicate action %s", sample.Name, r.ID)
				}
				seen[r.ID] = true
				g := menuGroupOf[r.ID]
				if havePrev && g < prev {
					t.Errorf("%s: action %s moved backward across groups", sample.Name, r.ID)
				}
				prev, havePrev = g, true
			case menuSeparator:
				sep++
				// The header's own divider is the separator at index 1; two separators in a row are a gap.
				if i == 0 || rows[i-1].Kind == menuSeparator {
					t.Errorf("%s: adjacent or leading separator at %d", sample.Name, i)
				}
			}
		}
		if rows[1].Kind != menuSeparator {
			t.Errorf("%s: the header must be followed by a divider", sample.Name)
		}
		if rows[len(rows)-1].Kind == menuSeparator {
			t.Errorf("%s: trailing separator", sample.Name)
		}
		// One header divider plus at most the two inter-group dividers.
		if sep > 3 {
			t.Errorf("%s: more than three separators: %d", sample.Name, sep)
		}
	}
}

// TestMenuConsistencyCatchesDrift is the negative half: each mutation of one projection must be reported.
func TestMenuConsistencyCatchesDrift(t *testing.T) {
	s := Samples(now)[0].Snapshot
	actions := catalogActions(i18n.En, s, LookOf(s))
	rows := menuModel(i18n.En, s)
	if problems := menuConsistencyProblems(actions, rows); len(problems) != 0 {
		t.Fatalf("clean projection reported %v", problems)
	}

	cases := []struct {
		name string
		mut  func([]Action, []menuRow) ([]Action, []menuRow)
		want string
	}{
		{"missing catalog action in menu", func(a []Action, r []menuRow) ([]Action, []menuRow) {
			return a, filterRows(r, ActLogs)
		}, "menu missing catalog action open_logs"},
		{"menu label drift", func(a []Action, r []menuRow) ([]Action, []menuRow) {
			for i := range r {
				if r[i].ID == ActQuit {
					r[i].Label = "Exit"
				}
			}
			return a, r
		}, "quit: menu label differs"},
		{"menu disabled drift", func(a []Action, r []menuRow) ([]Action, []menuRow) {
			for i := range r {
				if r[i].ID == ActReconnect {
					r[i].Disabled = !r[i].Disabled
				}
			}
			return a, r
		}, "reconnect: menu disabled state differs"},
		{"menu checked drift", func(a []Action, r []menuRow) ([]Action, []menuRow) {
			for i := range r {
				if r[i].ID == ActAutostart {
					r[i].Checked = !r[i].Checked
				}
			}
			return a, r
		}, "autostart: menu checked state differs"},
		{"unknown menu action", func(a []Action, r []menuRow) ([]Action, []menuRow) {
			return a, append(r, menuRow{Kind: menuAction, ID: "mystery", Label: "Mystery"})
		}, "menu has action mystery absent"},
		{"duplicate menu action", func(a []Action, r []menuRow) ([]Action, []menuRow) {
			return a, append(r, menuRow{Kind: menuAction, ID: ActQuit, Label: "Quit"})
		}, "duplicate menu action quit"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a, r := c.mut(cloneActions(actions), cloneRows(rows))
			problems := menuConsistencyProblems(a, r)
			if !containsAny(problems, c.want) {
				t.Fatalf("expected a problem containing %q, got %v", c.want, problems)
			}
		})
	}
}

// TestWebView2FreeMenuKeepsEveryEssentialControl proves the native menu — the surface that works with no WebView2 —
// always carries pairing entry, status, reconnect, recovery and quit, with the right availability. It is the
// Linux-runnable stand-in for the Windows fallback path.
func TestWebView2FreeMenuKeepsEveryEssentialControl(t *testing.T) {
	critical := []struct {
		name string
		s    Snapshot
		// mustContain are the action ids that must be reachable in this state.
		mustContain []string
	}{
		{
			name:        "never paired, no service",
			s:           Snapshot{Now: now},
			mustContain: []string{ActPair, ActInstall, ActLogs, ActAutostart, ActQuit},
		},
		{
			name:        "unpaired with service",
			s:           Snapshot{Now: now, Task: Task{Installed: true}},
			mustContain: []string{ActPair, ActLogs, ActAutostart, ActQuit},
		},
		{
			name:        "paired but link down",
			s:           Snapshot{Now: now, Config: paired(), Task: Task{Installed: true, State: "Ready"}},
			mustContain: []string{ActPair, ActReconnect, ActRestart, ActLogs, ActAutostart, ActQuit},
		},
		{
			name:        "node missing while connected",
			s:           running(link.Status{State: "connected", Node: "offline"}),
			mustContain: []string{ActPair, ActReconnect, ActRestart, ActLogs, ActAutostart, ActQuit},
		},
		{
			name:        "service missing",
			s:           Snapshot{Now: now, Config: paired()},
			mustContain: []string{ActPair, ActInstall, ActLogs, ActAutostart, ActQuit},
		},
	}
	for _, c := range critical {
		t.Run(c.name, func(t *testing.T) {
			rows := menuModel(i18n.En, c.s)
			ids := map[string]menuRow{}
			for _, r := range rows {
				if r.Kind == menuAction {
					ids[r.ID] = r
				}
			}
			for _, id := range c.mustContain {
				r, ok := ids[id]
				if !ok {
					t.Errorf("no native menu entry for essential action %s", id)
					continue
				}
				if r.Kind != menuAction || r.Label == "" {
					t.Errorf("%s: empty/invalid row %+v", id, r)
				}
			}
			// Quit and pair are always available; reconnect mirrors the catalog's availability.
			if ids[ActQuit].Disabled || ids[ActPair].Disabled {
				t.Errorf("quit and pair must always be enabled: %+v %+v", ids[ActQuit], ids[ActPair])
			}
		})
	}
}

// TestWebViewRoutingClassifiesNativeAndEmbeddedActions checks which controls run without a browser and which need
// the embedded page. The native recovery/control set must be WebView-independent.
func TestWebViewRoutingClassifiesNativeAndEmbeddedActions(t *testing.T) {
	native := []string{ActReconnect, ActRestart, ActInstall, ActLogs, ActAutostart, ActQuit}
	for _, id := range native {
		if requiresWebView(id) {
			t.Errorf("%s must run from the native menu without WebView2", id)
		}
		if g, ok := menuGroupOf[id]; !ok || g < menuGroupConnect || g > menuGroupSystem {
			t.Errorf("%s has no valid menu group", id)
		}
	}
	for _, id := range []string{ActPanel, ActPair, ActRename} {
		if !requiresWebView(id) {
			t.Errorf("%s opens an embedded page and must be marked WebView-required", id)
		}
	}
}

// TestWebViewFallbackTextIsTranslated ensures the non-silent prompts are real localized copy in every language. The
// missing-runtime and present-runtime/init-failure cases must stay distinct so the latter never tells the user to
// install a runtime they already have.
func TestWebViewFallbackTextIsTranslated(t *testing.T) {
	for _, l := range i18n.Langs {
		for name, text := range map[string]string{
			"missing": webViewFallbackText(l),
			"failed":  webViewOpenFailedText(l),
		} {
			if text == "" || strings.HasPrefix(text, "link-tray.") {
				t.Errorf("%s/%s: untranslated fallback %q", l, name, text)
			}
		}
		if webViewFallbackText(l) == webViewOpenFailedText(l) {
			t.Errorf("%s: missing-runtime and init-failure copy must differ", l)
		}
	}
}

// TestCatalogDefinitionsAreComplete makes sure every action the catalog can emit has a menu group and a stable id,
// and that the panel's special-cased ids in panel.js all belong to the catalog.
func TestCatalogDefinitionsAreComplete(t *testing.T) {
	declared := map[string]bool{}
	for _, id := range allActionIDs {
		declared[id] = true
		if _, ok := menuGroupOf[id]; !ok {
			t.Errorf("action %s has no menu group", id)
		}
	}
	// Every id the catalog emits across all states is declared.
	for _, sample := range Samples(now) {
		for _, a := range catalogActions(i18n.En, sample.Snapshot, LookOf(sample.Snapshot)) {
			if !declared[a.ID] {
				t.Errorf("catalog emits undeclared action %s", a.ID)
			}
			if a.Label == "" || a.Icon == "" {
				t.Errorf("action %s needs label and icon", a.ID)
			}
		}
	}
	// panel.js branches on these ids for presentation; they must stay catalog actions.
	src, err := web.ReadFile("web/panel.js")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`a\.id === "([a-z_]+)"`)
	for _, m := range re.FindAllStringSubmatch(string(src), -1) {
		if !declared[m[1]] {
			t.Errorf("panel.js special-cases %q but the catalog does not declare it", m[1])
		}
	}
}

// TestCatalogMatchesExistingPanelShapes guards the wire shape the panel relies on: autostart is a switch and quit keeps
// its hint. These are the fields panel.js branches on.
func TestCatalogMatchesExistingPanelShapes(t *testing.T) {
	s := running(link.Status{State: "connected"})
	s.Autostart = true
	v := Build(i18n.En, s)
	auto := action(v, ActAutostart)
	if auto.Checked == nil || !*auto.Checked {
		t.Fatalf("autostart must project an on switch: %+v", auto)
	}
	quit := action(v, ActQuit)
	if quit.Hint == "" {
		t.Fatal("quit must keep its hint")
	}
}

func actionIDs(actions []Action) []string {
	out := make([]string, 0, len(actions))
	for _, a := range actions {
		out = append(out, a.ID)
	}
	return out
}

func filterRows(rows []menuRow, drop string) []menuRow {
	out := rows[:0]
	for _, r := range rows {
		if r.Kind == menuAction && r.ID == drop {
			continue
		}
		out = append(out, r)
	}
	return out
}

func cloneActions(in []Action) []Action {
	out := make([]Action, len(in))
	copy(out, in)
	return out
}

func cloneRows(in []menuRow) []menuRow {
	out := make([]menuRow, len(in))
	copy(out, in)
	return out
}

func containsAny(problems []string, want string) bool {
	for _, p := range problems {
		if strings.Contains(p, want) {
			return true
		}
	}
	return false
}
