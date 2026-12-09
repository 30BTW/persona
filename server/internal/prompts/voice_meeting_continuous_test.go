package prompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVoiceMeetingContinuousGoldens(t *testing.T) {
	for _, tc := range []struct {
		name string
		lang string
	}{
		{"en", "en"},
		{"zh-Hans", ""},
		{"ja", "ja"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := RenderVoiceMeeting(VoiceMeeting{
				Lang:       tc.lang,
				Owner:      "Alex",
				Tool:       true,
				Continuous: true,
				Title:      "Weekly Sync",
			})
			path := filepath.Join("testdata", "voice_meeting_continuous."+tc.name+".golden")
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read golden %s: %v (run UPDATE_GOLDEN=1)", path, err)
			}
			if got != string(want) {
				t.Fatalf("golden mismatch %s:\ngot:\n%s\nwant:\n%s", path, got, string(want))
			}
		})
	}

	// Verify push-to-talk (Continuous: false) still omits remain_silent and keeps Talk guidance.
	ptt := RenderVoiceMeeting(VoiceMeeting{Lang: "en", Owner: "Alex", Tool: true, Continuous: false})
	if strings.Contains(ptt, "remain_silent") || !strings.Contains(ptt, "holding Talk") {
		t.Fatalf("push-to-talk prompt changed unexpectedly:\n%s", ptt)
	}
}
