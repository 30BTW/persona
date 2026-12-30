package kb

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestReconcileProjectSummariesFromDisk(t *testing.T) {
	e := republishEngine(t, true)
	now := time.Now()
	scan := func(want ...string) {
		t.Helper()
		e.clock = func() time.Time { return now }
		e.ReconcileProjectSummaries(context.Background())
		events, err := e.Store.SourceEventReceipts(0, 20)
		if err != nil || len(events) != len(want) {
			t.Fatalf("got %d receipts, want %d, err=%v", len(events), len(want), err)
		}
		for i, body := range want {
			ref := events[i].SourceRefs[0]
			if ref.SourceID != "project:atlas" || ref.Digest != sourceDigest([]byte(body)) {
				t.Fatalf("unexpected summary receipt %d: %+v", i, ref)
			}
		}
	}
	putRepublishProject(t, e, "atlas", "seed", nil)
	for slug, mutate := range map[string]func(*Project){
		"merged":         func(p *Project) { p.Status = "merged"; p.MergedInto = "other" },
		"ignored":        func(p *Project) { p.Status = "ignored" },
		"reference-only": func(p *Project) { p.Mode = referenceOnly },
		"local-only":     func(p *Project) { p.LocalOnly = true },
		"classified":     func(p *Project) { p.SensitiveCategories = []string{"finance"} },
	} {
		putRepublishProject(t, e, slug, "Excluded.\n", mutate)
	}
	const original = "Original.\n"
	if _, err := e.ApplyUserWithRetain(KindProject, "atlas", UserUpdate{Update: Update{Summary: original}}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	scan(original)
	path := e.Store.path(KindProject, "atlas", "summary.md")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, now, now); err != nil {
			t.Fatal(err)
		}
	}
	write("Partial")
	scan(original)
	now = now.Add(time.Second)
	const edited = "Revised.\n"
	write(edited)
	now = now.Add(time.Minute)
	scan(original, edited)
	scan(original, edited)
	write(edited)
	now = now.Add(time.Minute)
	scan(original, edited)
	st, err := NewStore(e.Store.Dir)
	if err != nil {
		t.Fatal(err)
	}
	st.RecordSourceEvents = func() bool { return true }
	e = &Engine{Store: st}
	scan(original, edited)
	const offline = "Offline edit.\n"
	write(offline)
	now = now.Add(time.Minute)
	scan(original, edited, offline)
}
