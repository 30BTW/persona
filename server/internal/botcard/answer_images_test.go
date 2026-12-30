package botcard

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestRenderAnswerWithImagesEmbedsNativeImgBlocksInOrder(t *testing.T) {
	resolved := map[string]string{
		"https://pics.example/arch.png":           "img_v3_arch001",
		"/tmp/assistant/Screen Shot (1).png":      "img_v3_local002",
		"https://en.wikipedia.org/wiki/A_(1).png": "img_v3_wiki003",
	}
	var seen []string
	resolver := AnswerImageResolverFunc(func(_ context.Context, _, addr string) (string, bool) {
		seen = append(seen, addr)
		k, ok := resolved[addr]
		return k, ok
	})

	md := strings.Join([]string{
		"# Release Summary",
		"",
		"Intro paragraph.",
		"",
		"![Architecture](https://pics.example/arch.png)",
		"",
		"Middle note.",
		"",
		"![Screenshot](</tmp/assistant/Screen Shot (1).png>) ![Wiki](https://en.wikipedia.org/wiki/A_(1).png \"title\")",
		"",
		"Done.",
	}, "\n")

	a := RenderAnswerWithImages(t.Context(), md, 6000, 5, nil, resolver)
	if len(a.Parts) != 1 {
		t.Fatalf("parts = %d, want 1", len(a.Parts))
	}
	card := a.Parts[0].Fill(a.Parts[0].Card("summary"))
	if !card.HasImages() {
		t.Fatal("card.HasImages() = false, want true")
	}
	if err := ValidateCardNesting(card.JSON()); err != nil {
		t.Fatalf("ValidateCardNesting: %v", err)
	}

	var parsed decoded
	if err := json.Unmarshal([]byte(card.JSON()), &parsed); err != nil {
		t.Fatal(err)
	}
	els := parsed.elements()
	tags := tagsOf(els)
	wantTags := []string{"markdown", "img", "markdown", "img", "img", "markdown"}
	if strings.Join(tags, ",") != strings.Join(wantTags, ",") {
		t.Fatalf("tags = %v, want %v\njson=%s", tags, wantTags, card.JSON())
	}
	imgs := byTag(els, "img")
	wantKeys := []string{"img_v3_arch001", "img_v3_local002", "img_v3_wiki003"}
	for i, wantKey := range wantKeys {
		if imgs[i]["img_key"] != wantKey {
			t.Errorf("img[%d].img_key = %v, want %s", i, imgs[i]["img_key"], wantKey)
		}
		if imgs[i]["preview"] != true || imgs[i]["scale_type"] != "fit_horizontal" {
			t.Errorf("img[%d] layout = %v", i, imgs[i])
		}
	}
	// Resolved image URLs should not clutter the bottom link button row.
	if cols := byTag(els, "column_set"); len(cols) != 0 {
		t.Errorf("resolved image URLs created unexpected link buttons: %v", cols)
	}
	// Fallback text preserves HTTP image as link and hides local filesystem path behind alt text.
	if !strings.Contains(a.Parts[0].Text, "[Architecture](https://pics.example/arch.png)") {
		t.Errorf("fallback missing HTTP link: %q", a.Parts[0].Text)
	}
	if strings.Contains(a.Parts[0].Text, "/tmp/assistant") || !strings.Contains(a.Parts[0].Text, "Screenshot") {
		t.Errorf("fallback leaked local path or dropped alt: %q", a.Parts[0].Text)
	}
	// StripImages cleanly degrades native img elements while preserving prose.
	stripped, changed := StripImages(card.JSON())
	if !changed || strings.Contains(stripped, `"tag":"img"`) || !strings.Contains(stripped, "Intro paragraph.") {
		t.Fatalf("StripImages failed: changed=%v json=%s", changed, stripped)
	}
}

func TestRenderAnswerWithImagesSkipsCodeInlineBadgesAndFeishuKeys(t *testing.T) {
	var called []string
	resolver := AnswerImageResolverFunc(func(_ context.Context, _, addr string) (string, bool) {
		called = append(called, addr)
		return "img_v3_should_not_run", true
	})
	md := strings.Join([]string{
		"Inline ![in](https://pics.example/inline.png) stays text.",
		"",
		"[![badge](https://pics.example/badge.png)](https://example.com)",
		"",
		"![already](img_v3_native_key_123)",
		"",
		"```md",
		"![fenced](https://pics.example/fenced.png)",
		"```",
		"",
		"    ![indented](https://pics.example/indented.png)",
	}, "\n")

	a := RenderAnswerWithImages(t.Context(), md, 6000, 5, nil, resolver)
	if len(called) != 0 {
		t.Fatalf("resolver was unexpectedly called for non-block images: %v", called)
	}
	card := a.Parts[0].Fill(a.Parts[0].Card("summary"))
	if card.HasImages() {
		t.Fatalf("expected no native img blocks, got %s", card.JSON())
	}
	if !strings.Contains(card.JSON(), "img_v3_native_key_123") {
		t.Fatalf("existing Feishu img_v3 key was not preserved: %s", card.JSON())
	}
}

func TestRenderAnswerWithImagesEnforcesCapsAndDegradesFailuresSafely(t *testing.T) {
	calls := 0
	resolver := AnswerImageResolverFunc(func(_ context.Context, _, addr string) (string, bool) {
		calls++
		switch addr {
		case "https://pics.example/fail.png", "/secret/file.png":
			return "", false
		case "https://pics.example/badkey.png":
			return "not-a-valid-key", true
		default:
			return "img_v3_ok_" + string(rune('0'+calls)), true
		}
	})
	md := strings.Join([]string{
		"![Fail](https://pics.example/fail.png)",
		"![LocalDenied](/secret/file.png)",
		"![BadKey](https://pics.example/badkey.png)",
		"![One](https://pics.example/1.png)",
		"![Two](https://pics.example/2.png)",
		"![Three](https://pics.example/3.png)",
		"![Four](https://pics.example/4.png)",
		"![Five](https://pics.example/5.png)",
		"![Six](https://pics.example/6.png)",
	}, "\n")

	a := RenderAnswerWithImages(t.Context(), md, 6000, 5, nil, resolver)
	card := a.Parts[0].Fill(a.Parts[0].Card("summary"))
	var parsed decoded
	if err := json.Unmarshal([]byte(card.JSON()), &parsed); err != nil {
		t.Fatal(err)
	}
	imgs := byTag(parsed.elements(), "img")
	if len(imgs) != answerMaxImages {
		t.Fatalf("rendered %d img elements, want %d", len(imgs), answerMaxImages)
	}
	js := card.JSON()
	// Failed/overflow HTTP images become clickable links (never raw ![...](https://...) that causes 230099).
	for _, want := range []string{
		"[Fail](https://pics.example/fail.png)",
		"[BadKey](https://pics.example/badkey.png)",
		"[Five](https://pics.example/5.png)",
		"LocalDenied",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("card JSON missing degraded fallback %q:\n%s", want, js)
		}
	}
	if strings.Contains(js, "/secret/file.png") {
		t.Errorf("card JSON leaked denied local path:\n%s", js)
	}
}

func TestRenderAnswerWithImagesCapsTotalAttempts(t *testing.T) {
	calls := 0
	resolver := AnswerImageResolverFunc(func(_ context.Context, _, _ string) (string, bool) {
		calls++
		return "", false
	})
	var lines []string
	for i := 0; i < 20; i++ {
		lines = append(lines, "![Broken](https://pics.example/broken.png)")
	}
	a := RenderAnswerWithImages(t.Context(), strings.Join(lines, "\n"), 6000, 5, nil, resolver)
	if calls != answerMaxImageAttempts {
		t.Fatalf("resolver called %d times, want cap %d", calls, answerMaxImageAttempts)
	}
	card := a.Parts[0].Fill(a.Parts[0].Card("summary"))
	if card.HasImages() {
		t.Fatal("expected no img elements when all uploads failed")
	}
}
