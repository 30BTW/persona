package prompts

import (
	"strings"
	"testing"
)

func TestRenderBotMessageImageInstructions(t *testing.T) {
	cases := []struct {
		name       string
		lang       string
		wantWeb    string
		wantLocal  string
		wantAbsent string
	}{
		{
			name:       "zh-Hans",
			lang:       "",
			wantWeb:    "![说明](https://…)",
			wantLocal:  "![说明](/绝对路径.png)",
			wantAbsent: "![description]",
		},
		{
			name:       "en",
			lang:       "English",
			wantWeb:    "![description](https://…)",
			wantLocal:  "![description](/absolute/path.png)",
			wantAbsent: "![说明]",
		},
		{
			name:       "ja",
			lang:       "日本語",
			wantWeb:    "![説明](https://…)",
			wantLocal:  "![説明](/絶対パス.png)",
			wantAbsent: "![description]",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			none := RenderBotMessage(BotMessage{Persona: true, Language: tc.lang, Text: "hi"})
			if strings.Contains(none, tc.wantWeb) || strings.Contains(none, tc.wantLocal) {
				t.Fatalf("ImagesOut=false leaked image hint: %q", none)
			}

			webOnly := RenderBotMessage(BotMessage{Persona: true, ImagesOut: true, Language: tc.lang, Text: "hi"})
			if !strings.Contains(webOnly, tc.wantWeb) {
				t.Fatalf("ImagesOut=true missing web hint %q: %q", tc.wantWeb, webOnly)
			}
			if strings.Contains(webOnly, tc.wantLocal) {
				t.Fatalf("LocalImages=false leaked local hint %q: %q", tc.wantLocal, webOnly)
			}
			if strings.Contains(webOnly, tc.wantAbsent) {
				t.Fatalf("unexpected other-language hint %q: %q", tc.wantAbsent, webOnly)
			}

			both := RenderBotMessage(BotMessage{Persona: true, ImagesOut: true, LocalImages: true, Language: tc.lang, Text: "hi"})
			if !strings.Contains(both, tc.wantWeb) || !strings.Contains(both, tc.wantLocal) {
				t.Fatalf("LocalImages=true missing hints (%q, %q): %q", tc.wantWeb, tc.wantLocal, both)
			}
		})
	}
}
