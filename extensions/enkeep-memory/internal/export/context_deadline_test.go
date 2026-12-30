package export

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestCompileGroundsContextReferencesAndSkipsExpiredCommitments(t *testing.T) {
	source := ent("source", entry.Interaction, entry.Action, "In this case, inspect the ceramic gauge.")
	source.Situation = "Before firing the kiln"
	missing := ent("missing", entry.Interaction, entry.Action, "In such cases, open the spare kiln.")
	cached := ent("cached", entry.Interaction, entry.Action, "Use a shield for the kiln.")
	cached.Situation = "During the sample firing"
	cached.Export = &entry.ExportText{Text: "In this case, wear a shield.", Basis: Basis(cached, ModePlain)}
	override := ent("override", entry.Interaction, entry.Action, "Keep the bench clear.")
	override.Export = &entry.ExportText{User: "In this situation, clear the spare bench."}
	late := ent("late", entry.World, entry.Action, "Send the overdue ceramic sample.")
	late.Commitment = &entry.Commitment{What: late.Text, Due: "2026-02-01"}
	grace := ent("grace", entry.World, entry.Action, "Send the new ceramic sample.")
	grace.Commitment = &entry.Commitment{What: grace.Text, Due: "2026-02-02"}
	st := &store.State{Entries: map[string]*entry.Entry{}}
	for _, e := range []*entry.Entry{source, missing, cached, override, late, grace} {
		st.Entries[e.ID] = e
	}
	dir := t.TempDir()
	_, err := Compile(context.Background(), st, Options{
		Dir: dir, Lang: "en", Now: func() time.Time { return time.Date(2026, 2, 5, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	var joined strings.Builder
	for _, file := range allExits(t, dir) {
		joined.WriteString(file)
	}
	got := joined.String()
	for _, want := range []string{
		"Before firing the kiln — inspect the ceramic gauge.",
		"During the sample firing — wear a shield.",
		"Send the new ceramic sample.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("compiled exits lack %q: %s", want, got)
		}
	}
	for _, forbidden := range []string{"spare kiln", "spare bench", "overdue ceramic sample", "In this case,"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("compiled exits contain %q: %s", forbidden, got)
		}
	}
}

func TestRewriteUsesSituationBeforeOutputValidation(t *testing.T) {
	e := ent("sample", entry.Tools, entry.Action, "Inspect the gauge.")
	e.Situation = "Before restarting the kiln"
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
	c := &compiler{o: Options{Lang: "en"}, st: st, rep: &Report{}}
	out := map[string]string{}
	c.applyExportBatch(out, 0, []want{{e: e, mode: ModePlain, exit: "B"}},
		[]string{"In this situation, inspect the gauge."}, []bool{false})
	const want = "Before restarting the kiln — inspect the gauge."
	if out[e.ID] != want || e.Export == nil || e.Export.Text != want {
		t.Fatalf("rewrite did not retain its condition: %q / %+v", out[e.ID], e.Export)
	}
}

func TestCompileRepairsLegacyDanglingInstructionOnSameDay(t *testing.T) {
	const grounded = "Before firing the ceramic test kiln, inspect the gauge."
	old := ent("old", entry.Interaction, entry.Action, grounded)
	st := &store.State{Entries: map[string]*entry.Entry{old.ID: old}}
	o := Options{Dir: t.TempDir(), Lang: "en", Now: func() time.Time { return now }}
	if _, err := Compile(context.Background(), st, o); err != nil {
		t.Fatal(err)
	}
	initial := read(t, o.Dir, InstructionsPath)
	if !strings.Contains(initial, grounded) {
		t.Fatalf("missing fixture instruction: %q", initial)
	}
	dangling := "In this case, inspect the gauge."
	legacy := strings.Replace(initial, grounded, dangling+strings.Repeat(" ", len(grounded)-len(dangling)), 1)
	if err := os.WriteFile(filepath.Join(o.Dir, InstructionsPath), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	st.Entries["new"] = ent("new", entry.Interaction, entry.Action, "Sweep the bench after it cools.")
	rep, err := Compile(context.Background(), st, o)
	if err != nil {
		t.Fatal(err)
	}
	got := read(t, o.Dir, InstructionsPath)
	if rep.Deferred || strings.Contains(got, dangling) || !strings.Contains(got, grounded) {
		t.Fatalf("legacy instruction was retained: deferred=%v text=%s", rep.Deferred, got)
	}
}
