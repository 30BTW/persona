package herdr

import (
	"strings"
	"testing"
)

// The folder a runtime engine makes for a name is Paseo's slug of it (its slugify, @getpaseo/protocol branch-slug.js:
// these are its answers).
func TestRuntimeFolderName(t *testing.T) {
	for in, want := range map[string]string{
		"feat-x": "feat-x", "Feature X": "feature-x", "--a__b--": "a-b", "新功能": "", "fix/登录": "fix", "İstanbul": "i-stanbul",
		strings.Repeat("a", 30) + "-" + strings.Repeat("b", 29): strings.Repeat("a", 30),
		strings.Repeat("a", 10) + "-" + strings.Repeat("b", 60): strings.Repeat("a", 10) + "-" + strings.Repeat("b", 39),
		strings.Repeat("a", 49) + "-bbb":                        strings.Repeat("a", 49),
		strings.Repeat("a", 60):                                 strings.Repeat("a", 50),
		"persona-" + strings.Repeat("a", 40) + "-10":            "persona-" + strings.Repeat("a", 40),
	} {
		if got := RuntimeFolderName(in); got != want {
			t.Errorf("RuntimeFolderName(%q) = %q, want %q", in, got, want)
		}
	}
}
