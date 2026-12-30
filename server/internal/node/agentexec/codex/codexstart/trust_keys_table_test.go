package codexstart

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// codexTrustDialogs are Codex's folder trust dialogs by version: 0.167's as `herdr pane read --source visible` read it
// off a new tab (Codex 0.167.0 in a fresh git repository, 2026-11-09), 0.163's, and 0.153's as the earlier match knew it.
func codexTrustDialogs(t *testing.T) map[string]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "trust-0.167.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"0.167": string(b),
		"0.163": "  Trust this folder? Codex can read, edit, and run files here.\n\n› 1. Trust and continue\n  2. Quit\n\n  enter continue · esc quit\n",
		"0.153": "> You are in /tmp/proj\n\n  Do you trust the contents of this directory? Working with untrusted contents comes with higher risk of prompt injection.\n\n" +
			"› 1. Yes, continue\n  2. No, quit\n\n  Press enter to continue\n",
	}
}

// TrustKeys walks the cursor to the option that trusts the folder, and answers no other dialog.
func TestCodexTrustKeys(t *testing.T) {
	dialogs := codexTrustDialogs(t)
	onSecond := strings.Replace(strings.Replace(dialogs["0.167"], "› 1. Trust", "  1. Trust", 1), "  2. Back", "› 2. Back", 1)
	trustSecond := "  Trust this folder?\n\n› 1. Back to Agent Command Center\n  2. Trust and continue\n\n  enter continue · esc back\n"
	for name, tc := range map[string]struct {
		screen string
		want   []string
	}{
		"0.167":                      {dialogs["0.167"], []string{"enter"}},
		"0.163":                      {dialogs["0.163"], []string{"enter"}},
		"0.153":                      {dialogs["0.153"], []string{"enter"}},
		"cursor on the other option": {onSecond, []string{"up", "enter"}},
		"trust listed second":        {trustSecond, []string{"down", "enter"}},
		"no cursor drawn yet":        {strings.Replace(dialogs["0.167"], "› 1.", "  1.", 1), nil},
		"no trust option":            {"  Trust this folder?\n\n› 1. Back to Agent Command Center\n  2. Quit\n", nil},
		"update prompt":              {"  ✨ Update available! 0.166.0 -> 0.167.0\n\n› 1. Update now\n  2. Skip\n  3. Skip until next version\n\n  Press enter to continue\n", nil},
		"approval of a command naming trust": {"  Would you like to run the following command?\n\n  $ cat trust.txt\n\n› 1. Yes, proceed (y)\n" +
			"  2. No, and tell Codex what to do differently (esc)\n\n  Press enter to confirm or esc to cancel\n", nil},
		"composer": {"› Ask Codex to do anything\n\n  gpt-6 default · ~/proj\n", nil},
	} {
		if got := TrustKeys(tc.screen); !slices.Equal(got, tc.want) {
			t.Errorf("%s: keys %q, want %q", name, got, tc.want)
		}
	}
}
