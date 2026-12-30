package kb

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestMergedProjectWritesRedirectToLiveTargetAndKeepStubsClean(t *testing.T) {
	e := testEngine(t, nil)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	for _, p := range []*Project{
		{Slug: "hop-a", Name: "Hop Alpha", Status: "merged", MergedInto: "hop-b", Created: now, Updated: now},
		{Slug: "hop-b", Name: "Hop Beta", Status: "merged", MergedInto: "live-c", Created: now, Updated: now},
		{Slug: "live-c", Name: "Live Gamma", Status: "active", Created: now, Updated: now},
		{Slug: "ref-drop", Name: "Ref Drop", Status: "merged", MergedInto: "ref-live", Created: now, Updated: now},
		{Slug: "ref-live", Name: "Ref Live", Status: "active", Mode: referenceOnly, Created: now, Updated: now},
	} {
		if err := e.Store.putEntity(KindProject, p.Slug, p, &p.Tagging, false); err != nil {
			t.Fatal(err)
		}
	}

	assertStubClean := func(slug string) {
		t.Helper()
		p, ok := e.Store.Project(slug)
		if !ok {
			t.Fatalf("merged stub %q missing", slug)
		}
		if p.Live() {
			t.Fatalf("merged stub %q became live: %+v", slug, p)
		}
		if p.Dirty || p.RefreshAsked {
			t.Fatalf("merged stub %q marked dirty=%v refresh_asked=%v", slug, p.Dirty, p.RefreshAsked)
		}
		if lines := e.Store.Log(slug, 20); len(lines) != 0 {
			t.Fatalf("merged stub %q received timeline lines: %v", slug, lines)
		}
	}

	// Single-hop and multi-hop Apply redirect logs and dirty marks to live-c.
	for _, tc := range []struct {
		slug string
		msg  string
	}{
		{"hop-b", "single-hop apply update"},
		{"hop-a", "multi-hop apply update"},
	} {
		got, err := e.Apply(KindProject, tc.slug, Update{Log: tc.msg})
		if err != nil {
			t.Fatalf("Apply(%q): %v", tc.slug, err)
		}
		if got != "live-c" {
			t.Fatalf("Apply(%q) = %q, want live-c", tc.slug, got)
		}
	}

	// Keyed ApplyUser without Create:false also redirects multi-hop merged slugs to live-c.
	got, err := e.ApplyUser(KindProject, "hop-a", UserUpdate{
		OpID:   "op-merged-redirect",
		Update: Update{Log: "keyed multi-hop update"},
	})
	if err != nil || got != "live-c" {
		t.Fatalf("keyed ApplyUser(hop-a) = (%q, %v), want (live-c, nil)", got, err)
	}

	// Extension writes targeting a merged slug redirect to live-c.
	res, err := e.ApplyExtension(KindProject, "hop-a", Update{Log: "extension multi-hop update"}, ExtensionWrite{Extension: "curator"})
	if err != nil || res.ID != "live-c" {
		t.Fatalf("ApplyExtension(hop-a) = (%+v, %v), want ID live-c", res, err)
	}

	// Direct Store.AppendLog redirects single-hop and multi-hop merged slugs to live-c.
	if err := e.Store.AppendLog("hop-b", now, "Persona", "store single-hop log"); err != nil {
		t.Fatalf("Store.AppendLog(hop-b): %v", err)
	}
	if err := e.Store.AppendLog("hop-a", now, "Persona", "store multi-hop log"); err != nil {
		t.Fatalf("Store.AppendLog(hop-a): %v", err)
	}

	// Direct Store.AppendLog still enforces reference-only on the resolved live target.
	if err := e.Store.AppendLog("ref-drop", now, "Persona", "must be blocked"); !errors.Is(err, ErrReferenceOnly) {
		t.Fatalf("Store.AppendLog(ref-drop) = %v, want ErrReferenceOnly", err)
	}
	assertStubClean("ref-drop")

	// Live target received all 6 redirected entries and was marked dirty; merged stubs stayed untouched.
	live, ok := e.Store.Project("live-c")
	if !ok || !live.Live() || !live.Dirty {
		t.Fatalf("live-c state = %+v (ok=%v), want live & dirty", live, ok)
	}
	joined := strings.Join(e.Store.Log("live-c", 20), "\n")
	for _, want := range []string{
		"single-hop apply update",
		"multi-hop apply update",
		"keyed multi-hop update",
		"extension multi-hop update",
		"store single-hop log",
		"store multi-hop log",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("live-c log missing %q:\n%s", want, joined)
		}
	}
	assertStubClean("hop-a")
	assertStubClean("hop-b")
}

func TestMergedProjectBrokenAndCyclicChainsRejectWritesWithoutResurrection(t *testing.T) {
	e := testEngine(t, nil)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	stubs := []*Project{
		{Slug: "dangling", Name: "Dangling", Status: "merged", MergedInto: "missing-target", Created: now, Updated: now},
		{Slug: "empty-target", Name: "Empty Target", Status: "merged", MergedInto: "", Created: now, Updated: now},
		{Slug: "cyc-a", Name: "Cyc A", Status: "merged", MergedInto: "cyc-b", Created: now, Updated: now},
		{Slug: "cyc-b", Name: "Cyc B", Status: "merged", MergedInto: "cyc-a", Created: now, Updated: now},
		{Slug: "self-loop", Name: "Self Loop", Status: "merged", MergedInto: "self-loop", Created: now, Updated: now},
	}
	for _, p := range stubs {
		if err := e.Store.putEntity(KindProject, p.Slug, p, &p.Tagging, false); err != nil {
			t.Fatal(err)
		}
	}

	chat := &Chat{ID: "chat-1", Kind: "group", Name: "Team"}
	for _, stub := range stubs {
		if _, err := e.Apply(KindProject, stub.Slug, Update{Log: "should fail"}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Apply(%q) = %v, want ErrNotFound", stub.Slug, err)
		}
		if _, err := e.Apply(KindProject, stub.Name, Update{Log: "should fail by name"}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Apply(%q by name) = %v, want ErrNotFound", stub.Name, err)
		}
		if _, err := e.ApplyUser(KindProject, stub.Slug, UserUpdate{
			OpID:   "op-broken-" + stub.Slug,
			Update: Update{Log: "should fail keyed"},
		}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("keyed ApplyUser(%q) = %v, want ErrNotFound", stub.Slug, err)
		}
		if _, err := e.ApplyExtension(KindProject, stub.Slug, Update{Log: "should fail ext"}, ExtensionWrite{Extension: "curator"}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("ApplyExtension(%q) = %v, want ErrNotFound", stub.Slug, err)
		}
		if err := e.Store.AppendLog(stub.Slug, now, "Persona", "should fail direct log"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Store.AppendLog(%q) = %v, want ErrNotFound", stub.Slug, err)
		}
		if err := e.Store.WriteLog(stub.Slug, []string{"- 2026-12-20 12:00 · Persona · bad"}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Store.WriteLog(%q) = %v, want ErrNotFound", stub.Slug, err)
		}
		if err := e.Store.putSummary(KindProject, stub.Slug, "bad summary", true); !errors.Is(err, ErrNotFound) {
			t.Fatalf("putSummary(%q, manual=true) = %v, want ErrNotFound", stub.Slug, err)
		}
		if slug := e.evolveProject(stub.Name, "short", nil, "", chat, true, "should skip", now, now); slug != "" {
			t.Fatalf("evolveProject(%q) = %q, want empty", stub.Name, slug)
		}
		if slug := e.evolveProject(stub.Slug, "short", nil, "", chat, true, "should skip", now, now); slug != "" {
			t.Fatalf("evolveProject(%q slug) = %q, want empty", stub.Slug, slug)
		}

		got, ok := e.Store.Project(stub.Slug)
		if !ok || got.Status != "merged" || got.MergedInto != stub.MergedInto || got.Dirty || got.RefreshAsked {
			t.Fatalf("stub %q mutated: %+v (ok=%v)", stub.Slug, got, ok)
		}
		if lines := e.Store.Log(stub.Slug, 20); len(lines) != 0 {
			t.Fatalf("stub %q received log lines: %v", stub.Slug, lines)
		}
		if sum := e.Store.Summary(KindProject, stub.Slug); sum != "" {
			t.Fatalf("stub %q received summary: %q", stub.Slug, sum)
		}
	}
}

func TestMergedStubStaysCleanAcrossStaleWritesForgetAndLinks(t *testing.T) {
	e := testEngine(t, nil)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	if err := e.Store.PutChat(&Chat{ID: "c1", Source: "demo", Kind: "group", Name: "Work"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutProject(&Project{Slug: "keep", Name: "Keep", Status: "active", Created: now}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutProject(&Project{Slug: "drop", Name: "Drop", Status: "active", Chats: []string{"c1"}, Created: now}); err != nil {
		t.Fatal(err)
	}
	// Take a stale live snapshot before merging to simulate a concurrent automatic writer.
	staleDrop, ok := e.Store.Project("drop")
	if !ok {
		t.Fatal("missing drop")
	}
	if err := e.MergeProjects("keep", "drop", "dedupe"); err != nil {
		t.Fatal(err)
	}

	// 1. Stale automatic PutProject must not resurrect or dirty the merged stub.
	staleDrop.markDirty()
	staleDrop.Goal = "stale goal"
	if err := e.Store.PutProject(staleDrop); err != nil {
		t.Fatal(err)
	}
	drop, ok := e.Store.Project("drop")
	if !ok || drop.Live() || drop.MergedInto != "keep" || drop.Dirty || drop.RefreshAsked {
		t.Fatalf("stale PutProject corrupted merged stub: %+v (ok=%v)", drop, ok)
	}

	// 2. markDirty and askRewrite on a merged copy are no-ops, and putEntity strips dirty/refresh_asked on merged stubs.
	drop.markDirty()
	drop.askRewrite()
	if drop.Dirty || drop.RefreshAsked {
		t.Fatalf("markDirty/askRewrite dirtied merged Project: %+v", drop)
	}
	drop.Dirty, drop.RefreshAsked = true, true
	if err := e.Store.putEntity(KindProject, drop.Slug, drop, &drop.Tagging, true); err != nil {
		t.Fatal(err)
	}
	drop, _ = e.Store.Project("drop")
	if drop.Dirty || drop.RefreshAsked {
		t.Fatalf("putEntity persisted dirty/refresh_asked on merged stub: %+v", drop)
	}

	// 3. Linking a chat to a merged slug resolves to keep and does not touch drop.
	if err := e.Store.PutChat(&Chat{ID: "c2", Source: "other", Kind: "group", Name: "Other"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Apply(KindChat, "c2", Update{Projects: []string{"drop"}}); err != nil {
		t.Fatal(err)
	}
	c2, _ := e.Store.Chat("c2")
	if len(c2.Projects) != 1 || c2.Projects[0] != "keep" {
		t.Fatalf("chat c2 linked to %v, want [keep]", c2.Projects)
	}

	// 4. chatStateChanged on a chat holding a stale merged slug marks keep dirty, not drop.
	if err := e.Store.putEntity(KindProject, "keep", &Project{Slug: "keep", Name: "Keep", Status: "active", Dirty: false}, &Tagging{}, true); err != nil {
		t.Fatal(err)
	}
	e.chatStateChanged(&Chat{ID: "c-stale", Projects: []string{"drop"}})
	keep, _ := e.Store.Project("keep")
	drop, _ = e.Store.Project("drop")
	if !keep.Dirty {
		t.Fatal("chatStateChanged did not mark live target keep dirty")
	}
	if drop.Dirty {
		t.Fatalf("chatStateChanged marked merged stub drop dirty: %+v", drop)
	}

	// 5. ForgetSource cleaning references on a merged stub must not mark it dirty or refresh_asked.
	if _, err := e.ForgetSource("demo"); err != nil {
		t.Fatal(err)
	}
	drop, _ = e.Store.Project("drop")
	if drop.Live() || drop.Dirty || drop.RefreshAsked {
		t.Fatalf("ForgetSource dirtied merged stub: %+v", drop)
	}

	// 6. Refresh / distill / dedupe never run on a merged stub.
	if called, err := e.refreshProjectCall(context.Background(), drop); called || err != nil {
		t.Fatalf("refreshProjectCall(merged) = (%v, %v), want (false, nil)", called, err)
	}
	if sent, err := e.distill(context.Background(), distillSource{kind: KindProject, id: drop.Slug}, now, 0); sent != 0 || err != nil {
		t.Fatalf("distill(merged) = (%d, %v), want (0, nil)", sent, err)
	}
	if due := e.dueForDistill(now); len(due) != 0 {
		for _, src := range due {
			if src.kind == KindProject && src.id == drop.Slug {
				t.Fatalf("dueForDistill included merged stub: %+v", due)
			}
		}
	}
}
