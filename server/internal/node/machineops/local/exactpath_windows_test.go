//go:build windows

package local

import "testing"

// What is renamed, moved, trashed or copied is found with ExpandExactPath, where only "~/" is the home: "~\a.txt" is a
// file in a folder called "~". Reads and writes use ResolveExactPath, which takes both as the home. With one in place of
// the other, a file of the same name elsewhere would go to the trash.
func TestExactPathExpansionDiffersForBackslashTilde(t *testing.T) {
	home := `C:\Users\me`
	cwd := `C:\proj`
	in := `~\a.txt`

	if got, want := ExpandExactPath(in, home, cwd), `C:\proj\~\a.txt`; got != want {
		t.Errorf("ExpandExactPath = %q, want %q", got, want)
	}
	if got, want := ResolveExactPath(in, home, cwd), `C:\Users\me\a.txt`; got != want {
		t.Errorf("ResolveExactPath = %q, want %q", got, want)
	}

	// The forward-slash form is home-expanded by both.
	if got, want := ExpandExactPath(`~/a.txt`, home, cwd), `C:\Users\me\a.txt`; got != want {
		t.Errorf("ExpandExactPath(~/a.txt) = %q, want %q", got, want)
	}
	if got, want := ResolveExactPath(`~/a.txt`, home, cwd), `C:\Users\me\a.txt`; got != want {
		t.Errorf("ResolveExactPath(~/a.txt) = %q, want %q", got, want)
	}
}
