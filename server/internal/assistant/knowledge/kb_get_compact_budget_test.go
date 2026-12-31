package knowledge

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

// TestFoldCompactReviewBannerPrefix covers both the same-line banner WriteProjectReview emits and a
// newline-separated banner, so a leading non-JSON hint can never disable sources folding (#49946).
func TestFoldCompactReviewBannerPrefix(t *testing.T) {
	sources := make([]kbwire.ProjectSource, 25)
	for i := range sources {
		sources[i] = kbwire.ProjectSource{ID: fmt.Sprintf("source-%02d", i)}
	}
	var body strings.Builder
	WriteProjectReview(&body, i18n.En, "", &kbwire.ProjectFreshness{NeedsReview: true}, sources)
	sameLine := body.String()
	if !strings.HasPrefix(sameLine, "Needs review {") {
		t.Fatalf("expected same-line banner, got %q", sameLine[:min(40, len(sameLine))])
	}
	variants := map[string]string{
		"same line": sameLine,
		"newline":   "Needs review\n" + body.String()[len("Needs review "):],
	}
	for name, review := range variants {
		t.Run(name, func(t *testing.T) {
			out, note := foldCompactReview(review)
			if !strings.Contains(out, "Needs review") {
				t.Fatalf("banner lost: %q", out)
			}
			if !strings.Contains(out, `"needs_review":true`) {
				t.Fatalf("freshness lost: %q", out)
			}
			if !strings.Contains(note, "sources folded: 10 of 25 shown") {
				t.Fatalf("fold note = %q", note)
			}
			if got := strings.Count(out, `"id":"source-`); got != kbGetCompactListCap {
				t.Fatalf("source entries = %d, want %d", got, kbGetCompactListCap)
			}
		})
	}
}

// TestFoldCompactReviewCleanProvenanceOmitsJSON ensures a non-actionable review block is replaced by a pointer
// in compact view while section="meta" still carries the full JSON.
func TestFoldCompactReviewCleanProvenanceOmitsJSON(t *testing.T) {
	sources := make([]kbwire.ProjectSource, 301)
	for i := range sources {
		sources[i] = kbwire.ProjectSource{ID: fmt.Sprintf("source-%03d", i)}
	}
	var review strings.Builder
	WriteProjectReview(&review, i18n.En, "", &kbwire.ProjectFreshness{NeedsReview: false}, sources)

	out, note := foldCompactReview(review.String())
	if note != "" {
		t.Fatalf("clean review should not fold inline, got note %q", note)
	}
	if !strings.Contains(out, "provenance omitted in compact view: 301 sources, review not needed") ||
		!strings.Contains(out, `pass section="meta" for full provenance`) {
		t.Fatalf("unexpected compact provenance text: %q", out)
	}
	if strings.Contains(out, `"sources"`) || strings.Contains(out, `"id":"source-`) {
		t.Fatalf("compact view leaked full provenance JSON: %q", out)
	}

	empty, _ := foldCompactReview(`{"freshness":{"needs_review":false}}`)
	if !strings.Contains(empty, "review not needed") || strings.Contains(empty, "0 sources") {
		t.Fatalf("empty-source pointer unexpected: %q", empty)
	}
}

// TestCompactSummaryOmittedWithWorkspaceContextAndPolicyOff exercises the real CJK + workspace_context +
// summary_policy=off combination and proves the compact response stays inside the 9 KB budget without
// mid-body omission markers (#49946).
func TestCompactSummaryOmittedWithWorkspaceContextAndPolicyOff(t *testing.T) {
	e := newChatDayTestEngine(t)
	if err := e.Store.PutProject(&kb.Project{
		Slug:          "park",
		Name:          "Park",
		Kind:          "long",
		Status:        "active",
		SummaryPolicy: "off",
		Created:       time.Now().UTC(),
		Updated:       time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	// >5 KB of CJK archived summary (stays under the 14 KB summary.md write cap enforced on main). Apply writes it
	// through the owner/manual path, which is allowed under summary_policy=off (the automatic PutSummary path is
	// suppressed by the off policy).
	summary := strings.Repeat("归档摘要独有标记阿尔法。", 350)
	if len(summary) < 5000 {
		t.Fatalf("test summary only %d bytes", len(summary))
	}
	if _, err := e.Apply(kb.KindProject, "park", kb.Update{Summary: summary}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 20; i++ {
		if err := e.Store.AppendLog("park", time.Now().UTC().Add(time.Duration(i)*time.Minute), "chat",
			fmt.Sprintf("park-log-%02d", i)); err != nil {
			t.Fatal(err)
		}
	}

	src := workspaceSource{rows: []kbwire.WorkspacePublication{publication(t, "east")}}
	read := func(provider WorkspaceProvider) string {
		t.Helper()
		out, err := RenderKBGetTool(t.Context(), provider, e, kb.KindProject, "park", "compact", "", "", "",
			nil, 0, 0, 0, false, nil, time.UTC, i18n.En, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	t.Run("active workspace context omits archived summary within budget", func(t *testing.T) {
		out := read(src)
		if !strings.HasPrefix(out, "workspace_context:\n") {
			t.Fatalf("missing workspace prefix: %.300s", out)
		}
		if !strings.Contains(out, "Brief east") {
			t.Fatalf("missing workspace brief: %.300s", out)
		}
		if !strings.Contains(out, `summary.md: [omitted in compact view: summary_policy=off with active workspace_context; pass section="summary" for archived summary]`) {
			t.Fatalf("missing summary omission pointer:\n%s", out)
		}
		if strings.Contains(out, "归档摘要独有标记") {
			t.Fatalf("archived summary leaked into compact view:\n%s", out)
		}
		if !strings.Contains(out, "park-log-20") {
			t.Fatalf("latest log tail missing:\n%s", out)
		}
		if !utf8.ValidString(out) {
			t.Fatal("output is not valid UTF-8")
		}
		if len(out) > DefaultKBGetMaxBytes {
			t.Fatalf("compact output %d bytes exceeds %d:\n%s", len(out), DefaultKBGetMaxBytes, out)
		}
		if strings.Contains(out, "[kb_get omitted") {
			t.Fatalf("compact output triggered mid-body omission (%d bytes):\n%s", len(out), out)
		}
	})

	t.Run("no workspace context still renders summary", func(t *testing.T) {
		out := read(nil)
		if !strings.Contains(out, "归档摘要独有标记") {
			t.Fatalf("summary should render without workspace context:\n%s", out)
		}
		if strings.Contains(out, "summary_policy=off with active workspace_context") {
			t.Fatalf("omission pointer must not appear without workspace context:\n%s", out)
		}
		if len(out) > DefaultKBGetMaxBytes || strings.Contains(out, "[kb_get omitted") {
			t.Fatalf("output %d bytes budget/omission violation:\n%s", len(out), out)
		}
	})

	t.Run("summary_policy auto with context still renders summary", func(t *testing.T) {
		if _, err := e.ApplyUser(kb.KindProject, "park", kb.UserUpdate{SummaryPolicy: new("auto")}); err != nil {
			t.Fatal(err)
		}
		out := read(src)
		if !strings.Contains(out, "归档摘要独有标记") {
			t.Fatalf("summary should render under auto policy:\n%s", out)
		}
		if strings.Contains(out, "summary_policy=off with active workspace_context") {
			t.Fatalf("omission pointer must not appear under auto policy:\n%s", out)
		}
		if strings.Contains(out, "[kb_get omitted") {
			t.Fatalf("auto-policy output triggered omission (%d bytes):\n%s", len(out), out)
		}
	})
}

// TestCompactMarkdownByteCap verifies the UTF-8 byte cap alongside the rune cap for summary/minutes/recap.
func TestCompactMarkdownByteCap(t *testing.T) {
	for name, text := range map[string]string{
		"summary": strings.Repeat("中", 4000),
		"minutes": strings.Repeat("会", 4000),
		"recap":   strings.Repeat("总", 4000),
	} {
		t.Run(name, func(t *testing.T) {
			clipped, changed := clipCompactMarkdown(text)
			if !changed {
				t.Fatal("long CJK text was not clipped")
			}
			if !utf8.ValidString(clipped) {
				t.Fatal("clipped text is not valid UTF-8")
			}
			if len(clipped) > kbGetCompactSummaryMaxBytes {
				t.Fatalf("clipped %d bytes exceeds cap %d", len(clipped), kbGetCompactSummaryMaxBytes)
			}
			if !strings.HasSuffix(clipped, "…") {
				t.Fatalf("expected ellipsis marker, got tail %q", clipped[max(0, len(clipped)-10):])
			}
		})
	}
	short, changed := clipCompactMarkdown("short text")
	if changed || short != "short text" {
		t.Fatalf("short text changed: %q changed=%v", short, changed)
	}
}

// TestCompactViewCJKSummaryRespectsByteCap renders a 4000-rune Chinese summary and asserts the compact
// section body stays within the byte cap and the whole response stays valid and under budget.
func TestCompactViewCJKSummaryRespectsByteCap(t *testing.T) {
	e := newChatDayTestEngine(t)
	if err := e.Store.PutProject(&kb.Project{
		Slug: "cjk", Name: "CJK", Kind: "long", Status: "active",
		Created: time.Now().UTC(), Updated: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutSummary(kb.KindProject, "cjk", strings.Repeat("中", 4000)); err != nil {
		t.Fatal(err)
	}
	d, err := e.Get(kb.KindProject, "cjk", 0)
	if err != nil {
		t.Fatal(err)
	}
	out := RenderKBGet(e, kb.KindProject, d, "compact", 0, 0, time.UTC, i18n.En, "", nil, nil, nil)
	if !utf8.ValidString(out) {
		t.Fatal("output is not valid UTF-8")
	}
	if !strings.Contains(out, "[summary truncated in compact view; pass section=\"summary\" for full text]") {
		t.Fatalf("missing truncation notice:\n%s", out)
	}
	heading := "summary.md:\n"
	start := strings.Index(out, heading)
	if start < 0 {
		t.Fatalf("missing summary block:\n%s", out)
	}
	body := out[start+len(heading):]
	end := strings.Index(body, "\n[summary truncated")
	if end < 0 {
		t.Fatalf("missing truncation marker boundary:\n%s", out)
	}
	if len(body[:end]) > kbGetCompactSummaryMaxBytes {
		t.Fatalf("summary body %d bytes exceeds %d", len(body[:end]), kbGetCompactSummaryMaxBytes)
	}
	if len(out) > DefaultKBGetMaxBytes {
		t.Fatalf("compact output %d bytes exceeds %d", len(out), DefaultKBGetMaxBytes)
	}
}
