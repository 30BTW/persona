package prompts

import (
	"os"
	"strings"
	"testing"
)

func TestWebBundleReviewLanguages(t *testing.T) {
	var renders strings.Builder
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		renders.WriteString("[" + lang + "]\n")
		renders.WriteString(RenderWebBundleReview(WebBundleReview{Language: lang}))
		renders.WriteString("\n")
	}
	const path = "testdata/web_bundle_review.golden"
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, []byte(renders.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil || renders.String() != string(want) {
		t.Fatalf("Web bundle review prompt changed; regenerate with UPDATE_GOLDEN=1 and review the diff (%v)", err)
	}
}
