package kb

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func writeAgentBackgroundFixture(t *testing.T, archive, kind, slug, meta, body string) {
	t.Helper()
	dir := filepath.Join(archive, kind, slug)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if meta != "" {
		if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(meta), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "summary.md"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestSearchAgentBackgroundRequiresSafeEntity(t *testing.T) {
	archive := t.TempDir()
	for _, kind := range []string{KindProject, KindTopic} {
		for slug, meta := range map[string]string{
			"safe":     `{"slug":"safe"}`,
			"private":  `{"slug":"private","sensitive_categories":["health"]}`,
			"unknown":  `{"slug":"unknown","sensitive_categories":["future"]}`,
			"missing":  "",
			"broken":   "synthesis private source",
			"empty":    "{}",
			"mismatch": `{"slug":"other"}`,
		} {
			writeAgentBackgroundFixture(t, archive, kind, slug, meta, "Synthesis")
		}
		got, truncated, err := SearchAgentBackground(t.Context(), archive, kind, "synthesis")
		if err != nil {
			t.Fatal(err)
		}
		if truncated || len(got) != 1 || got[0].Path != kind+"/safe/summary.md" || got[0].Text != "Synthesis" || got[0].UpdatedAt.IsZero() {
			t.Fatalf("%s: got %+v, truncated=%v", kind, got, truncated)
		}
		t.Logf("%s: %d/7 returned, truncated=%v", kind, len(got), truncated)
	}
}

func TestSearchAgentBackgroundUTF8Snippet(t *testing.T) {
	archive := t.TempDir()
	body := strings.Repeat("K", 1000) + "Needle" + strings.Repeat("🌍", 500)
	writeAgentBackgroundFixture(t, archive, KindTopic, "sample", `{"slug":"sample"}`, body)
	for _, query := range []string{"needle", "sample"} {
		got, truncated, err := SearchAgentBackground(t.Context(), archive, KindTopic, query)
		if err != nil {
			t.Fatal(err)
		}
		if !truncated || len(got) != 1 {
			t.Fatalf("%s: matches=%d, truncated=%v", query, len(got), truncated)
		}
		text := got[0].Text
		if len(text) > 1024 || !utf8.ValidString(text) || !strings.Contains(body, text) ||
			(query == "needle" && !strings.Contains(text, "Needle")) ||
			(query == "sample" && text != strings.Repeat("K", 341)) {
			t.Fatalf("%s: bad excerpt (%d bytes)", query, len(text))
		}
		t.Logf("%s: %d bytes, valid UTF-8, truncated=%v", query, len(text), truncated)
	}
}

func TestSearchAgentBackgroundSharedByteBudget(t *testing.T) {
	archive := t.TempDir()
	for i := 0; i < 10; i++ {
		kind := KindProject
		if i >= 5 {
			kind = KindTopic
		}
		slug := fmt.Sprintf("entry%d", i)
		body := strings.Repeat("a", 1020) + "HIT!"
		if i == 0 {
			body = "HIT!"
		}
		writeAgentBackgroundFixture(t, archive, kind, slug, fmt.Sprintf(`{"slug":%q}`, slug), body)
	}
	got, truncated, err := SearchAgentBackground(t.Context(), archive, "", "hit")
	if err != nil {
		t.Fatal(err)
	}
	if !truncated || len(got) != 9 {
		t.Fatalf("matches=%d, truncated=%v", len(got), truncated)
	}
	total := 0
	for i, match := range got {
		want := 1024
		if i == 0 {
			want = 4
		} else if i == 8 {
			want = 1020
		}
		if len(match.Text) != want || !strings.HasSuffix(match.Text, "HIT!") {
			t.Fatalf("%s: expected %d bytes ending in hit, got %d", match.Path, want, len(match.Text))
		}
		total += len(match.Text)
	}
	if total != 8192 {
		t.Fatalf("total=%d", total)
	}
	t.Logf("%d matches, total=%d bytes, last=%d, truncated=%v", len(got), total, len(got[8].Text), truncated)
}
