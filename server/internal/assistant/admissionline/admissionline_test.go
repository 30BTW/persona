package admissionline

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

func ptr64(v int64) *int64 { return &v }

func TestEnforcesLoadGate(t *testing.T) {
	for _, tc := range []struct {
		osName string
		want   bool
	}{
		{"darwin", false},
		{"Darwin", false},
		{"  DARWIN  ", false},
		{"linux", true},
		{"windows", true},
		{"", true},
		{"freebsd", true},
	} {
		if got := EnforcesLoadGate(tc.osName); got != tc.want {
			t.Errorf("EnforcesLoadGate(%q) = %v, want %v", tc.osName, got, tc.want)
		}
	}
}

func TestResolveMinMemoryBytes(t *testing.T) {
	const gib = int64(1024 * 1024 * 1024)
	for _, tc := range []struct {
		name                          string
		osName                        string
		isHub                         bool
		globalMin, hubMin, machineMin *int64
		want                          int64
	}{
		{"darwin worker default", "darwin", false, nil, nil, nil, 4 * gib},
		{"darwin uppercase default", "Darwin", false, nil, nil, nil, 4 * gib},
		{"darwin hub default", "darwin", true, nil, nil, nil, 4 * gib},
		{"darwin worker global override lower", "darwin", false, ptr64(2 * gib), nil, nil, 2 * gib},
		{"darwin worker global override higher", "darwin", false, ptr64(6 * gib), nil, nil, 6 * gib},
		{"darwin worker machine override beats global", "darwin", false, ptr64(6 * gib), nil, ptr64(3 * gib), 3 * gib},
		{"darwin hub explicit hub override", "darwin", true, nil, ptr64(3 * gib), nil, 3 * gib},
		{"darwin hub machine override beats hub", "darwin", true, nil, ptr64(3 * gib), ptr64(2 * gib), 2 * gib},
		{"darwin non-positive overrides fall back to 4 GiB", "darwin", false, ptr64(0), nil, ptr64(-1), 4 * gib},
		{"linux worker default unchanged", "linux", false, nil, nil, nil, 2 * gib},
		{"linux hub default unchanged", "linux", true, nil, nil, nil, DefaultHubMinMemoryBytes},
		{"windows worker default unchanged", "windows", false, nil, nil, nil, 2 * gib},
		{"unknown os worker default unchanged", "", false, nil, nil, nil, 2 * gib},
		{"unknown os hub default unchanged", "", true, nil, nil, nil, DefaultHubMinMemoryBytes},
		{"linux machine override beats hub", "linux", true, ptr64(1 * gib), ptr64(3 * gib), ptr64(5 * gib), 5 * gib},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveMinMemoryBytes(tc.osName, tc.isHub, tc.globalMin, tc.hubMin, tc.machineMin); got != tc.want {
				t.Fatalf("got %d, want %d", got, tc.want)
			}
		})
	}
}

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
