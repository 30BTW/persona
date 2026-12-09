package prompts

import (
	"os"
	"testing"
)

func TestPromiseCheckReminderGolden(t *testing.T) {
	for _, language := range []string{"en", "zh-Hans", "ja"} {
		t.Run(language, func(t *testing.T) {
			got := RenderPromiseCheckReminder(language)
			path := "testdata/promise_check." + language + ".golden"
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(path, []byte(got), 0600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Fatalf("reminder changed: %q", got)
			}
		})
	}
}
