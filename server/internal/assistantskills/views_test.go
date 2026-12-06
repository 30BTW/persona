package assistantskills

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

const (
	viewsEntry         = "SKILL.md"
	viewsReferencesDir = "references"
	viewsInteractive   = viewsReferencesDir + "/ui-v14-interactive.md"
	viewsCharts        = viewsReferencesDir + "/charts-and-diagrams.md"
	viewsForms         = viewsReferencesDir + "/forms-and-live.md"
	viewsHTML          = viewsReferencesDir + "/html-sandbox.md"
)

func viewsSkillMarkdown(t *testing.T) map[string][]byte {
	t.Helper()
	guide, err := fs.Sub(builtin, viewsGuideName)
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string][]byte)
	if err := fs.WalkDir(guide, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || path.Ext(name) != ".md" {
			return err
		}
		files[name], err = fs.ReadFile(guide, name)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

func TestPersonaViewSkillExamplesMatchWireSchema(t *testing.T) {
	files := viewsSkillMarkdown(t)
	examples := make(map[string][]*wire.View)
	literalColor := regexp.MustCompile(`(?i)#[0-9a-f]{3,8}\b|\brgba?\s*\(`)
	count := 0
	for _, name := range slices.Sorted(maps.Keys(files)) {
		for i, block := range wire.AssistantViewBlocks(string(files[name])) {
			t.Run(fmt.Sprintf("%s/example_%d", name, i+1), func(t *testing.T) {
				view, err := block.Parse()
				if err != nil {
					t.Fatalf("invalid persona-view example: %v", err)
				}
				for _, component := range viewExampleComponents(view) {
					if component.Type != wire.ComponentHtml {
						continue
					}
					if !strings.Contains(component.Html, "var(--p-") || literalColor.MatchString(component.Html) {
						t.Error("HTML example must use semantic CSS colors")
					}
				}
				examples[name] = append(examples[name], view)
				count++
			})
		}
	}
	if count < 5 {
		t.Errorf("found %d valid examples, want at least 5", count)
	}

	for _, example := range []struct {
		reference  string
		components []string
		qualifies  func(*wire.View) bool
	}{
		{reference: viewsInteractive, components: []string{wire.ComponentControlBar, wire.ComponentFormula, wire.ComponentStatGrid}, qualifies: interactiveExampleActions},
		{reference: viewsInteractive, components: []string{wire.ComponentCellStrip, wire.ComponentMatrixGrid}},
		{reference: viewsCharts, components: []string{wire.ComponentStatGrid, wire.ComponentChart, wire.ComponentDiagram}},
		{reference: viewsForms, components: []string{wire.ComponentRow, wire.ComponentField}, qualifies: func(view *wire.View) bool {
			actions := wire.Actions(view)
			for _, page := range view.Pages {
				actions = append(actions, wire.Actions(&page)...)
			}
			return len(view.Pages) > 0 &&
				slices.ContainsFunc(actions, func(action *wire.Action) bool { return action.Push != nil }) &&
				slices.ContainsFunc(actions, func(action *wire.Action) bool { return action.Submit && action.Reply != "" }) &&
				!slices.ContainsFunc(actions, func(action *wire.Action) bool { return action.Confirm != "" })
		}},
		{reference: viewsHTML, components: []string{wire.ComponentHtml}},
	} {
		if !slices.ContainsFunc(examples[example.reference], func(view *wire.View) bool {
			if example.qualifies != nil && !example.qualifies(view) {
				return false
			}
			components := viewExampleComponents(view)
			for _, kind := range example.components {
				if !slices.ContainsFunc(components, func(component wire.Component) bool { return component.Type == kind }) {
					return false
				}
			}
			return true
		}) {
			t.Errorf("%s is missing a complete example for %v", example.reference, example.components)
		}
	}
}

func interactiveExampleActions(view *wire.View) bool {
	actions := wire.Actions(view)
	return view.Model != nil &&
		slices.ContainsFunc(actions, func(action *wire.Action) bool { return action.Set != nil }) &&
		slices.ContainsFunc(actions, func(action *wire.Action) bool {
			return action.Reply == "Explain this processing-time estimate." && len(action.ValueBindings) != 0
		}) && !slices.ContainsFunc(actions, func(action *wire.Action) bool { return action.Confirm != "" || action.Submit })
}

func viewExampleComponents(view *wire.View) []wire.Component {
	var components []wire.Component
	for _, section := range view.Sections {
		components = append(components, section.Items...)
	}
	for _, page := range view.Pages {
		for _, section := range page.Sections {
			components = append(components, section.Items...)
		}
	}
	return components
}

func TestPersonaViewSkillRouting(t *testing.T) {
	files := viewsSkillMarkdown(t)
	entry := string(files[viewsEntry])
	if n := len(strings.Split(strings.TrimSuffix(entry, "\n"), "\n")); n > 90 {
		t.Errorf("persona-views entry has %d lines, want at most 90", n)
	}
	for _, want := range []string{"UI v14", "Tier 0", "fallback", "View.model", "todo_visual",
		"| Request a required choice or input, approval, or consequential confirmation | `ask_user` with optional read-only `context_view`",
		"| Offer an optional non-blocking follow-up, show detail, or update live progress | Tier 0 declarative `persona-view`",
		"Borderless Seamless Flat", "tabular-nums"} {
		if !strings.Contains(entry, want) {
			t.Errorf("persona-views entry is missing %q", want)
		}
	}

	linked := make(map[string]bool)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		doc := goldmark.DefaultParser().Parse(text.NewReader(files[name]))
		if err := ast.Walk(doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
			link, ok := node.(*ast.Link)
			if !ok || !entering {
				return ast.WalkContinue, nil
			}
			target, err := url.Parse(string(link.Destination))
			if err != nil {
				return ast.WalkStop, err
			}
			if target.IsAbs() || target.Host != "" || target.Path == "" {
				return ast.WalkContinue, nil
			}
			resolved := path.Join(path.Dir(name), target.Path)
			if name == viewsEntry {
				if path.Dir(target.Path) != viewsReferencesDir || files[resolved] == nil {
					t.Errorf("%s link %q must point directly to an embedded Markdown reference", name, link.Destination)
				}
				linked[resolved] = true
			} else if strings.HasPrefix(resolved, viewsReferencesDir+"/") && resolved != name {
				t.Errorf("reference %s links to another reference %s", name, resolved)
			}
			return ast.WalkContinue, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{viewsInteractive, viewsCharts, viewsForms, viewsHTML} {
		if !linked[name] {
			t.Errorf("%s is missing a direct link to %s", viewsEntry, name)
		}
	}
	for name := range files {
		if name != viewsEntry && (!linked[name] || path.Dir(name) != viewsReferencesDir) {
			t.Errorf("%s must be a flat reference linked from %s", name, viewsEntry)
		}
	}
}

func TestPersonaViewSkillReferenceContracts(t *testing.T) {
	files := viewsSkillMarkdown(t)
	forms := string(files[viewsForms])
	for _, want := range []string{"Use `ask_user` when progress needs a choice or input", "read-only `context_view`",
		"## Optional forms and navigation", "End the turn after sending the card", "## Live cards"} {
		if !strings.Contains(forms, want) {
			t.Errorf("optional forms and live cards reference is missing %q", want)
		}
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "schema", "extension", "view.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Definitions map[string]struct {
			Enum []string `json:"enum"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	operators := schema.Definitions["ExprOp"].Enum
	if len(operators) == 0 {
		t.Fatal("view schema is missing its ExprOp allowlist")
	}
	_, table, _ := strings.Cut(string(files[viewsInteractive]), "| Operator |")
	table, _, _ = strings.Cut(table, "\n\n")
	operatorRows := regexp.MustCompile("(?m)^\\| *`([a-z]+)` *\\|")
	var documented []string
	for _, row := range operatorRows.FindAllStringSubmatch(table, -1) {
		documented = append(documented, row[1])
	}
	slices.Sort(documented)
	slices.Sort(operators)
	if !slices.Equal(documented, operators) {
		t.Errorf("documented expression operators are %v, schema requires %v", documented, operators)
	}

	cssVars := regexp.MustCompile(`--p-[a-z][a-z0-9-]*`).FindAllString(string(files[viewsHTML]), -1)
	for _, name := range []string{
		"--p-page", "--p-canvas", "--p-surface", "--p-inset", "--p-hover",
		"--p-ink", "--p-ink-2", "--p-ink-3", "--p-border", "--p-border-strong",
		"--p-accent", "--p-accent-ink", "--p-accent-tint",
		"--p-green", "--p-green-tint", "--p-orange", "--p-orange-tint",
		"--p-red", "--p-red-tint", "--p-ai", "--p-ai-tint",
		"--p-font-sans", "--p-font-mono", "--p-radius-card", "--p-radius-control",
	} {
		if !slices.Contains(cssVars, name) {
			t.Errorf("HTML reference is missing the semantic CSS variable %s", name)
		}
	}
}

func TestPersonaViewSkillSyncUpgradesManagedCopies(t *testing.T) {
	cwd, user := t.TempDir(), t.TempDir()
	t.Setenv("PERSONA_SKILLS_DIR", user)
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())

	embeddedTree := builtin
	files := viewsSkillMarkdown(t)
	currentVersion, versionWithSettings := builtinVersion(), embeddedBuiltinVersion(true)

	// Model a prior build using the same Sync entry point and ownership markers.
	oldTree := t.TempDir()
	if err := os.CopyFS(oldTree, embeddedTree); err != nil {
		t.Fatal(err)
	}
	builtin = os.DirFS(oldTree)
	t.Cleanup(func() { builtin = embeddedTree })
	oldGuide := filepath.Join(oldTree, viewsGuideName)
	if err := os.WriteFile(filepath.Join(oldGuide, filepath.FromSlash(viewsInteractive)), []byte("Earlier reference\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if builtinVersion() == currentVersion || embeddedBuiltinVersion(true) == versionWithSettings {
		t.Fatal("editing an embedded nested reference did not change the built-in version stamp")
	}
	if err := os.RemoveAll(filepath.Join(oldGuide, viewsReferencesDir)); err != nil {
		t.Fatal(err)
	}
	legacyEntry := []byte("# Earlier managed views guide\n")
	if err := os.WriteFile(filepath.Join(oldGuide, viewsEntry), legacyEntry, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldGuide, "obsolete.md"), []byte("Old file\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	runtimes := []string{".claude", ".agents"}
	for _, runtime := range runtimes {
		dir := filepath.Join(cwd, runtime, "skills")
		if err := Sync(dir, user, Selection{}, quiet); err != nil {
			t.Fatal(err)
		}
		installed := filepath.Join(dir, viewsGuideName)
		if got, err := os.ReadFile(filepath.Join(installed, viewsEntry)); err != nil || !bytes.Equal(got, legacyEntry) {
			t.Fatalf("%s prior managed fixture was not installed: %v", runtime, err)
		}
		if _, err := os.Stat(filepath.Join(installed, viewsReferencesDir)); !os.IsNotExist(err) {
			t.Fatalf("%s prior managed fixture has a reference directory: %v", runtime, err)
		}
		if !ownsViewsGuide(dir) {
			t.Errorf("%s prior guide must be recognized as managed", runtime)
		}
	}

	builtin = embeddedTree
	for _, runtime := range runtimes {
		t.Run(runtime, func(t *testing.T) {
			dir := filepath.Join(cwd, runtime, "skills")
			if err := Sync(dir, user, Selection{}, quiet); err != nil {
				t.Fatal(err)
			}
			installed := filepath.Join(dir, viewsGuideName)
			for _, name := range slices.Sorted(maps.Keys(files)) {
				got, err := os.ReadFile(filepath.Join(installed, filepath.FromSlash(name)))
				if err != nil || !bytes.Equal(got, files[name]) {
					t.Errorf("managed install differs from embedded %s: %v", name, err)
				}
			}
			if _, err := os.Stat(filepath.Join(installed, "obsolete.md")); !os.IsNotExist(err) {
				t.Errorf("superseded managed file survived the upgrade: %v", err)
			}
		})
	}
	if !ViewsGuideReady(cwd) {
		t.Fatal("upgraded guides must be recognized as managed in both skill roots")
	}
}

func TestPersonaViewSkillFrontmatterProactiveTriggers(t *testing.T) {
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	var desc string
	for _, skill := range List(t.TempDir(), Selection{}) {
		if skill.Name == viewsGuideName && skill.Source == "builtin" {
			desc = skill.Description
			break
		}
	}
	if desc == "" {
		t.Fatal("built-in persona-views skill has no catalog description")
	}
	for _, want := range []string{
		"Use before constructing persona-view", "proactively", "mechanisms", "algorithms", "architectures", "memory",
		"spatial", "formulas", "interactive parameter calculators", "trade-offs", "quantitative comparisons",
		"dashboards", "progress", "multi-dimensional metrics", "statistical summaries",
		"distributions", "breakdowns", "structured data analysis", "text_only", "optional non-blocking follow-ups",
		"Required or consequential decisions go through ask_user with optional read-only context_view",
	} {
		if !strings.Contains(desc, want) {
			t.Errorf("persona-views frontmatter description missing %q: %q", want, desc)
		}
	}
}
