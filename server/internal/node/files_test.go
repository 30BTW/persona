package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
)

func TestReadFile(t *testing.T) {
	dir := t.TempDir()
	n := &Node{home: dir}
	_ = os.WriteFile(filepath.Join(dir, "a.md"), []byte("# 标题\nhello"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "b.bin"), []byte{0xff, 0xfe, 0x00, 0x01}, 0o600)
	_ = os.Mkdir(filepath.Join(dir, "sub"), 0o700)

	fc, err := n.filesService().ReadFile("~/a.md", "", 0, false, n.fileReadDeps)
	if err != nil || fc.Text != "# 标题\nhello" || fc.Name != "a.md" {
		t.Fatalf("md = %+v, %v", fc, err)
	}
	fc, err = n.filesService().ReadFile("a.md", dir, 0, false, n.fileReadDeps)
	if err != nil || fc.Text == "" {
		t.Fatalf("relative = %+v, %v", fc, err)
	}
	fc, err = n.filesService().ReadFile(filepath.Join(dir, "b.bin"), "", 0, false, n.fileReadDeps)
	if err != nil || fc.Data == "" || fc.Text != "" {
		t.Fatalf("binary = %+v, %v", fc, err)
	}
	fc, err = n.filesService().ReadFile(dir, "", 0, false, n.fileReadDeps)
	if err != nil || !fc.IsDir || len(fc.Entries) != 3 {
		t.Fatalf("dir = %+v, %v", fc, err)
	}
	if _, err := n.filesService().ReadFile("/Users/x/Library/Mobile Documents/com~apple~CloudDocs/a", "", 0, false, n.fileReadDeps); err == nil || !strings.Contains(err.Error(), "iCloud") {
		t.Fatalf("iCloud path should be refused: %v", err)
	}
}

func TestReadFileSVG(t *testing.T) {
	dir := t.TempDir()
	n := &Node{home: dir}
	svg := `<svg xmlns="http://www.w3.org/2000/svg"><circle r="1"/></svg>`
	if err := os.WriteFile(filepath.Join(dir, "diagram.svg"), []byte(svg), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, stream := range []bool{false, true} {
		fc, err := n.filesService().ReadFile("~/diagram.svg", "", 0, stream, n.fileReadDeps)
		if err != nil {
			t.Fatalf("stream=%v: %v", stream, err)
		}
		if fc.Text != svg || fc.Stream || fc.Mime != "image/svg+xml" {
			t.Fatalf("stream=%v: got text=%q stream=%v mime=%q", stream, fc.Text, fc.Stream, fc.Mime)
		}
	}
}

// The phone links a path mentioned in a conversation only when it is there on the session's machine (fs.stat).
func TestStatPaths(t *testing.T) {
	dir := t.TempDir()
	n := &Node{home: dir}
	_ = os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n"), 0o600)
	_ = os.Mkdir(filepath.Join(dir, "sub"), 0o700)
	got := n.filesService().StatPaths([]string{"~/a.go", "a.go", "sub", "~/sub/", "nope.go", "/Users/x/Library/Mobile Documents/com~apple~CloudDocs/a", ""}, dir, false)
	want := []string{"file", "file", "dir", "dir", "missing", "missing", "missing"}
	if len(got) != len(want) {
		t.Fatalf("got %d stats for %d paths", len(got), len(want))
	}
	for i, s := range got {
		if s.Kind != want[i] {
			t.Errorf("%q: %s, want %s", s.Path, s.Kind, want[i])
		}
		if s.MissingConfirmed != (s.Path == "nope.go") {
			t.Errorf("%q: confirmed missing = %t", s.Path, s.MissingConfirmed)
		}
	}
	if got[0].Path != "~/a.go" || got[0].Size != int64(len("package a\n")) {
		t.Fatalf("the path is echoed as asked, with the size: %+v", got[0])
	}
	// A relative path with no directory to resolve it against is not a guess.
	if s := n.filesService().StatPaths([]string{"a.go"}, "", false); s[0].Kind != "missing" {
		t.Fatalf("relative without cwd: %+v", s[0])
	}
	// At most filelocal.MaxStatPaths answered.
	many := make([]string, filelocal.MaxStatPaths+5)
	for i := range many {
		many[i] = "~/a.go"
	}
	if s := n.filesService().StatPaths(many, "", false); len(s) != filelocal.MaxStatPaths {
		t.Fatalf("%d answered, want %d", len(s), filelocal.MaxStatPaths)
	}
}
