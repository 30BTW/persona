package node

import (
	"encoding/json"
	"fmt"
	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"testing/synctest"
	"time"
)

func writeWhole(t *testing.T, dir, path string, data []byte) {
	t.Helper()
	tmp := filepath.Join(dir, ".put-"+filepath.Base(path))
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

func hasGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
}

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestFsWatchSignatureFollowsTheTreeOrderPastTheCap(t *testing.T) {
	n, home := testNode(t)
	dir := filepath.Join(home, "big")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range filelocal.MaxDirEntries {
		writeEmpty(t, dir, fmt.Sprintf("B%05d", i))
	}
	writeEmpty(t, dir, "a-first")
	if err := os.Mkdir(filepath.Join(dir, "zz-sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	wPath, wCwd := dir, ""
	sig := n.filesService().DirSignature(wPath, wCwd)
	changed := func(what string) {
		t.Helper()
		now := n.filesService().DirSignature(wPath, wCwd)
		if now == sig {
			t.Fatalf("%s: signature unchanged", what)
		}
		sig = now
	}

	// Shown second (after zz-sub) but past the 2000th name in byte order.
	writeWhole(t, home, filepath.Join(dir, "a-first"), []byte("edited"))
	changed("edit of a-first")
	if err := os.Rename(filepath.Join(dir, "a-first"), filepath.Join(dir, "a-second")); err != nil {
		t.Fatal(err)
	}
	changed("rename of a-first")
	// A file added inside the subfolder changes its time, which the tree shows.
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "zz-sub"), later, later); err != nil {
		t.Fatal(err)
	}
	changed("new time of zz-sub")

	// B01998 and B01999 are past the cap in the tree's order: the listing does not show them.
	writeWhole(t, home, filepath.Join(dir, fmt.Sprintf("B%05d", filelocal.MaxDirEntries-1)), []byte("hidden"))
	if now := n.filesService().DirSignature(wPath, wCwd); now != sig {
		t.Fatal("an edit of an entry the tree does not show changed the signature")
	}
}

func TestFsWatchRefusesGuardedFolders(t *testing.T) {
	n := &Node{home: t.TempDir()}
	if got := n.filesService().DirSignature("/Users/x/Library/Mobile Documents/com~apple~CloudDocs/a", ""); got != "err" {
		t.Fatalf("signature = %q", got)
	}
}

func TestListDirMarksIgnored(t *testing.T) {
	hasGit(t)
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("build/\n*.log\n"), 0o600))
	must(os.Mkdir(filepath.Join(dir, "build"), 0o700))
	must(os.Mkdir(filepath.Join(dir, "src"), 0o700))
	must(os.WriteFile(filepath.Join(dir, "a.log"), nil, 0o600))
	must(os.WriteFile(filepath.Join(dir, "b.go"), nil, 0o600))

	n := &Node{home: dir}

	res, err := n.filesService().ListDir(dir, "")
	must(err)
	ignored := map[string]bool{}
	for _, e := range res["entries"].([]filelocal.DirEntry) {
		ignored[e.Name] = e.Ignored
	}
	want := map[string]bool{"build": true, "a.log": true, "src": false, "b.go": false, ".gitignore": false}
	for name, w := range want {
		if got, ok := ignored[name]; !ok || got != w {
			t.Errorf("%s: ignored=%v (listed %v), want %v", name, got, ok, w)
		}
	}

	// Outside a repository nothing is marked.
	plain := t.TempDir()
	must(os.WriteFile(filepath.Join(plain, "a.log"), nil, 0o600))
	res, err = (&Node{home: plain}).filesService().ListDir(plain, "")
	must(err)
	for _, e := range res["entries"].([]filelocal.DirEntry) {
		if e.Ignored {
			t.Errorf("%s marked ignored outside a repository", e.Name)
		}
	}
}

func TestListDirMarksIgnoredBesideMagicNames(t *testing.T) {
	hasGit(t)
	reviewGitEnv(t)
	list := func(odd []string) map[string]bool {
		t.Helper()
		dir := t.TempDir()
		gitIn(t, dir, "init", "-q")
		files := map[string]string{".gitignore": "*.log\n", "a.log": "", "keep.txt": ""}
		for _, name := range odd {
			files[name] = ""
		}
		for name, body := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		res, err := (&Node{home: dir}).filesService().ListDir(dir, "")
		if err != nil {
			t.Fatal(err)
		}
		ignored := map[string]bool{}
		for _, e := range res["entries"].([]filelocal.DirEntry) {
			if e.Name != ".git" {
				ignored[e.Name] = e.Ignored
			}
		}
		if len(ignored) != len(files) {
			t.Fatalf("listed %v, want the %d files written", ignored, len(files))
		}
		return ignored
	}
	want := map[string]bool{".gitignore": false, "a.log": true, "keep.txt": false}
	check := func(got map[string]bool, odd []string) {
		t.Helper()
		for name, w := range want {
			if got[name] != w {
				t.Errorf("with %q: %s ignored=%v, want %v", odd, name, got[name], w)
			}
		}
		for _, name := range odd {
			if got[name] {
				t.Errorf("with %q: %s marked ignored", odd, name)
			}
		}
	}
	check(list(nil), nil)
	if runtime.GOOS == "windows" { // ':' cannot be part of a file name there
		return
	}
	odd := []string{":!odd.txt", ":(glob)y", ":^x"}
	check(list(odd), odd)
}

func TestFsWatchRPCEntry(t *testing.T) {
	n := &Node{home: t.TempDir()}
	res, err := n.handle(t.Context(), "fs.watch", []byte(`{"dirs":[],"git":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if m, ok := res.(map[string]any); !ok || m["ok"] != true {
		t.Fatalf("result = %#v", res)
	}
}

// fs.watch as the hub calls it: the folders are watched, a refused call leaves them watched, and an empty set lets them go.
func TestFsWatchRPC(t *testing.T) {
	n, dir := testNode(t)
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		events := make(chan any, 8)
		n.filesService().WatchStart(ctx, func(ev any) { events <- ev })
		defer n.filesService().WatchClose()
		set := func(params string) error {
			_, err := n.handleMethod(ctx, methodFsWatch, json.RawMessage(params))
			return err
		}
		// adds makes a file in the folder and returns the notice sent for it within a minute; "": none.
		adds := func(name string) string {
			writeWhole(t, t.TempDir(), filepath.Join(dir, name), []byte(name))
			select {
			case ev := <-events:
				b, err := json.Marshal(ev)
				if err != nil {
					t.Fatal(err)
				}
				return string(b)
			case <-time.After(time.Minute):
				return ""
			}
		}
		folder, _ := json.Marshal(map[string]string{"path": dir, "cwd": dir})
		shown, _ := json.Marshal(dir)
		want := `{"dirs":[` + string(shown) + `]}`

		if err := set(`{"dirs":[` + string(folder) + `],"git":[]}`); err != nil {
			t.Fatal(err)
		}
		if got := adds("a"); got != want {
			t.Fatalf("notice = %s, want %s", got, want)
		}
		for _, bad := range []string{"", "not json"} {
			if err := set(bad); err == nil {
				t.Fatalf("parameters %q were accepted", bad)
			}
		}
		if got := adds("b"); got != want {
			t.Fatalf("notice after refused calls = %s, want %s", got, want)
		}
		if err := set(`{"dirs":[],"git":[]}`); err != nil {
			t.Fatal(err)
		}
		if got := adds("c"); got != "" {
			t.Fatalf("notice for a folder let go: %s", got)
		}
	})
}

// Another edit of a file that is already modified leaves git's status text alone; the signature moves with its size and
// time. machineops/local's TestFsWatchGitStatusChanges has the notices that follow from it.
func TestGitSignatureMovesWithAModifiedFile(t *testing.T) {
	hasGit(t)
	dir := t.TempDir()
	n := &Node{home: dir}
	a := filepath.Join(dir, "a.txt")
	writeWhole(t, dir, a, []byte("one\n"))
	gitIn(t, dir, "init", "-q")
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-q", "-m", "init")
	last := n.gitSignature(t.Context(), dir)
	for _, text := range []string{"two\n", "three lines\n"} {
		writeWhole(t, t.TempDir(), a, []byte(text))
		now := n.gitSignature(t.Context(), dir)
		if now == last {
			t.Fatalf("signature unchanged after writing %q", text)
		}
		last = now
	}
}
