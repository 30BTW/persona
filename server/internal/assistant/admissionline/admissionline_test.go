package admissionline

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

// The macOS swap refusal renders cleanly in all three shipped locales with every placeholder expanded.
func TestAdmissionSwapMemoryLocalized(t *testing.T) {
	args := i18n.Args{
		"used":      "5.8 GiB",
		"percent":   36,
		"memory":    "16.0 GiB",
		"limit":     "5.1 GiB",
		"available": "3.0 GiB",
	}
	for _, lang := range []i18n.Lang{"en", "zh-Hans", "ja"} {
		got := i18n.T(lang, "assistant-tasks.admission_swap_memory", args)
		if got == "" || strings.ContainsAny(got, "{}") {
			t.Fatalf("locale %s rendered unexpanded or empty string: %q", lang, got)
		}
		for _, tok := range []string{"5.8 GiB", "36%", "16.0 GiB", "5.1 GiB", "3.0 GiB"} {
			if !strings.Contains(got, tok) {
				t.Fatalf("locale %s missing %q in %q", lang, tok, got)
			}
		}
	}
}
