package sandboxmedia

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var pngHeader = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

func writeFile(t *testing.T, path string, body []byte, mode os.FileMode) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func writePNG(t *testing.T, dir, name string) string {
	t.Helper()
	body := append(append([]byte{}, pngHeader...), []byte(strings.Repeat("x", 100))...)
	return writeFile(t, filepath.Join(dir, name), body, 0o600)
}

func prepareImage(t *testing.T, dataDir, src string) *Relay {
	t.Helper()
	args := json.RawMessage(`{"chat":"c1","image":"` + src + `"}`)
	r, err := Prepare(context.Background(), dataDir, args, map[string]bool{"image": true})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if r == nil {
		t.Fatal("expected relay")
	}
	return r
}

func TestPrepareCopiesFileRewritesArgsAndRecordsMeta(t *testing.T) {
	host := t.TempDir()
	data := t.TempDir()
	src := writePNG(t, host, "shot.png")
	r := prepareImage(t, data, src)

	var got map[string]any
	if err := json.Unmarshal(r.args, &got); err != nil {
		t.Fatal(err)
	}
	rewritten, _ := got["image"].(string)
	if rewritten == src {
		t.Fatalf("path not rewritten: %s", rewritten)
	}
	if !strings.HasPrefix(rewritten, filepath.Join(data, RelayDir)) {
		t.Fatalf("relay outside data dir: %s", rewritten)
	}
	body, err := os.ReadFile(rewritten)
	if err != nil {
		t.Fatalf("copy unreadable: %v", err)
	}
	if len(body) != 108 {
		t.Fatalf("copy size = %d", len(body))
	}
	meta, ok := got[metaKey].(map[string]any)
	if !ok {
		t.Fatalf("meta missing: %#v", got[metaKey])
	}
	imageMeta, _ := meta["image"].(map[string]any)
	if imageMeta["source"] != src || imageMeta["sha256"] == "" {
		t.Fatalf("meta = %#v", imageMeta)
	}
	if err := Verify(r.args); err != nil {
		t.Fatalf("Verify: %v", err)
	}
}

func TestPrepareNonMediaAndEmptyAreNoop(t *testing.T) {
	data := t.TempDir()
	for _, args := range []string{
		`{"chat":"c1","text":"hi"}`,
		`{"chat":"c1"}`,
		`{"image":""}`,
	} {
		r, err := Prepare(context.Background(), data, json.RawMessage(args), map[string]bool{"image": true})
		if err != nil {
			t.Fatalf("%s: %v", args, err)
		}
		if r != nil {
			t.Fatalf("%s: expected no relay", args)
		}
	}
}

func TestRefusesSymlinkIntoSecretDir(t *testing.T) {
	host := t.TempDir()
	data := t.TempDir()
	key := writeFile(t, filepath.Join(host, ".ssh", "id_rsa"), []byte("secret"), 0o600)
	link := filepath.Join(host, "link.png")
	if err := os.Symlink(key, link); err != nil {
		t.Fatal(err)
	}
	args := json.RawMessage(`{"image":"` + link + `"}`)
	if _, err := Prepare(context.Background(), data, args, map[string]bool{"image": true}); err == nil {
		t.Fatal("symlink to credential must be refused")
	}
	// The secret file itself is refused even when opened directly.
	args = json.RawMessage(`{"image":"` + key + `"}`)
	if _, err := Prepare(context.Background(), data, args, map[string]bool{"image": true}); err == nil {
		t.Fatal("credential file must be refused")
	}
}

func TestRefusesSymlinkedDirectoryIntoSecretDir(t *testing.T) {
	host := t.TempDir()
	data := t.TempDir()
	secretDir := filepath.Join(host, ".ssh")
	writeFile(t, filepath.Join(secretDir, "id_rsa"), []byte("secret"), 0o600)
	// The written path has no credential segment; only an intermediate
	// directory symlink reveals that the real parent is the secret dir.
	alias := filepath.Join(host, "alias")
	if err := os.Symlink(secretDir, alias); err != nil {
		t.Skip("symlinks unsupported")
	}
	args := json.RawMessage(`{"image":"` + filepath.Join(alias, "shot.png") + `"}`)
	if _, err := Prepare(context.Background(), data, args, map[string]bool{"image": true}); err == nil {
		t.Fatal("path traversing a symlinked secret directory must be refused")
	}

	// A symlinked intermediate directory to an ordinary folder is allowed and
	// the card source stays the written host path.
	ordinary := filepath.Join(host, "ordinary")
	src := writePNG(t, ordinary, "shot.png")
	link := filepath.Join(host, "linked")
	if err := os.Symlink(ordinary, link); err != nil {
		t.Skip("symlinks unsupported")
	}
	r, err := Prepare(context.Background(), data,
		json.RawMessage(`{"image":"`+filepath.Join(link, "shot.png")+`"}`),
		map[string]bool{"image": true})
	if err != nil {
		t.Fatalf("ordinary symlinked parent must be allowed: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(r.args, &got); err != nil {
		t.Fatal(err)
	}
	meta := got[metaKey].(map[string]any)["image"].(map[string]any)
	if meta["source"] != filepath.Join(link, "shot.png") {
		t.Fatalf("card source must be the written host path, got %v", meta["source"])
	}
	_ = src
}

func TestRefusesSystemDirAndOtherSecretNames(t *testing.T) {
	data := t.TempDir()
	for _, p := range []string{
		"/etc/passwd",
		"/proc/self/environ",
	} {
		args := json.RawMessage(`{"image":"` + p + `"}`)
		if _, err := Prepare(context.Background(), data, args, map[string]bool{"image": true}); err == nil {
			t.Fatalf("%s must be refused", p)
		}
	}
	host := t.TempDir()
	for _, name := range []string{"hub.json", ".env", "server.pem", "id_ed25519"} {
		p := writeFile(t, filepath.Join(host, name), []byte("x"), 0o600)
		args := json.RawMessage(`{"file":"` + p + `"}`)
		if _, err := Prepare(context.Background(), data, args, map[string]bool{"file": true}); err == nil {
			t.Fatalf("%s must be refused", name)
		}
	}
	// Credential stores can be several ordinary-looking path components below
	// the home directory; the component run must still be recognized.
	for _, rel := range []string{
		filepath.Join(".config", "gh", "hosts.yml"),
		filepath.Join(".config", "gcloud", "application_default_credentials.json"),
		filepath.Join(".local", "share", "keyrings", "login.keyring"),
	} {
		p := writeFile(t, filepath.Join(host, rel), []byte("x"), 0o600)
		args := json.RawMessage(`{"file":"` + p + `"}`)
		if _, err := Prepare(context.Background(), data, args, map[string]bool{"file": true}); err == nil {
			t.Fatalf("%s must be refused", rel)
		}
	}
}

func TestSafeNameKeepsMultibyteRuneBoundary(t *testing.T) {
	name := strings.Repeat("é", 101) + ".png" // 202 bytes in the stem alone
	got := safeName("/tmp/" + name)
	if !utf8.ValidString(got) {
		t.Fatalf("safe name is not valid UTF-8: %q", got)
	}
	if len(got) > 200 {
		t.Fatalf("safe name length %d exceeds 200 bytes", len(got))
	}
	want := strings.Repeat("é", 98) + ".png" // 196 stem bytes + 4-byte extension = 200
	if got != want {
		t.Fatalf("unexpected truncated name: got %d bytes %q, want %q", len(got), got, want)
	}
}

func TestRefusesOversizedAndEmptyAndBadImage(t *testing.T) {
	host := t.TempDir()
	data := t.TempDir()
	big := writeFile(t, filepath.Join(host, "big.bin"), make([]byte, fileMost+1), 0o600)
	args := json.RawMessage(`{"file":"` + big + `"}`)
	if _, err := Prepare(context.Background(), data, args, map[string]bool{"file": true}); err == nil {
		t.Fatal("oversized file must be refused")
	}
	empty := writeFile(t, filepath.Join(host, "empty.png"), nil, 0o600)
	args = json.RawMessage(`{"image":"` + empty + `"}`)
	if _, err := Prepare(context.Background(), data, args, map[string]bool{"image": true}); err == nil {
		t.Fatal("empty file must be refused")
	}
	text := writeFile(t, filepath.Join(host, "note.png"), []byte("not an image"), 0o600)
	args = json.RawMessage(`{"image":"` + text + `"}`)
	if _, err := Prepare(context.Background(), data, args, map[string]bool{"image": true}); err == nil {
		t.Fatal("non-image must be refused for image arg")
	}
}

func TestVerifyRejectsChangedHostFileAndStagedCopy(t *testing.T) {
	host := t.TempDir()
	data := t.TempDir()
	src := writePNG(t, host, "a.png")
	r := prepareImage(t, data, src)

	if err := os.WriteFile(src, append(append([]byte{}, pngHeader...), []byte("CHANGED")...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Verify(r.args); err == nil {
		t.Fatal("changed host file must fail verification")
	}

	// Restore the host file; a tampered staged copy must also fail.
	original := append(append([]byte{}, pngHeader...), []byte(strings.Repeat("x", 100))...)
	if err := os.WriteFile(src, original, 0o600); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	_ = json.Unmarshal(r.args, &got)
	staged := got["image"].(string)
	if err := os.WriteFile(staged, append([]byte("tampered"), original...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Verify(r.args); err == nil {
		t.Fatal("tampered staged copy must fail verification")
	}
}

func TestCleanupRemovesOnlyCallDirectory(t *testing.T) {
	host := t.TempDir()
	data := t.TempDir()
	src := writePNG(t, host, "a.png")
	r := prepareImage(t, data, src)
	other := filepath.Join(data, RelayDir, "other")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(other, "x"), []byte("keep"), 0o600)

	Cleanup(r.args)
	if _, err := os.Stat(r.Dir()); !os.IsNotExist(err) {
		t.Fatalf("call dir remains: %v", err)
	}
	if _, err := os.Stat(filepath.Join(other, "x")); err != nil {
		t.Fatalf("other call directory must be kept: %v", err)
	}
	if _, err := os.Stat(filepath.Join(data, RelayDir)); err != nil {
		t.Fatalf("relay root must remain: %v", err)
	}
}

func TestCommitmentDirValidationRejectsForgeryAndTraversal(t *testing.T) {
	data := t.TempDir()
	valid := fileMeta{
		Source:  "/tmp/shot.png",
		SHA256:  "x",
		Size:    1,
		Kind:    "image",
		DataDir: data,
		Dir:     filepath.Join(data, RelayDir, strings.Repeat("a", 24)),
	}
	if !validCommitmentDir(valid) {
		t.Fatal("valid hub-issued commitment must pass")
	}
	bad := valid
	bad.Dir = filepath.Join(data, RelayDir, "abc") // wrong id length
	if validCommitmentDir(bad) {
		t.Fatal("short id must be rejected")
	}
	bad = valid
	bad.Dir = filepath.Join(data, "elsewhere", strings.Repeat("a", 24)) // outside relay root
	if validCommitmentDir(bad) {
		t.Fatal("dir outside relay root must be rejected")
	}
	bad = valid
	bad.DataDir = ""
	if validCommitmentDir(bad) {
		t.Fatal("missing data dir must be rejected")
	}

	// A forged commitment that points cleanup at an arbitrary directory must
	// not delete it.
	victim := filepath.Join(data, "victim")
	writeFile(t, filepath.Join(victim, "keep"), []byte("keep"), 0o600)
	forged := map[string]any{
		"image": filepath.Join(victim, "keep"),
		metaKey: map[string]any{
			"image": map[string]any{
				"source": "/tmp/shot.png", "sha256": "x", "size": 1, "kind": "image",
				"data_dir": data, "dir": victim,
			},
		},
	}
	raw, _ := json.Marshal(forged)
	Cleanup(raw)
	if _, err := os.Stat(filepath.Join(victim, "keep")); err != nil {
		t.Fatalf("forged commitment deleted an arbitrary dir: %v", err)
	}
}

func TestStripCommitmentRemovesOnlyHubField(t *testing.T) {
	args := json.RawMessage(`{"image":"/tmp/a.png","__persona_media_relay":{"image":{"source":"/tmp/a.png"}},"chat":"c"}`)
	out := StripCommitment(args)
	var fields map[string]any
	if err := json.Unmarshal(out, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields[metaKey]; ok {
		t.Fatal("forged commitment was not stripped")
	}
	if fields["image"] != "/tmp/a.png" || fields["chat"] != "c" {
		t.Fatalf("other fields changed: %s", out)
	}
	// No commitment: unchanged.
	plain := json.RawMessage(`{"image":"/tmp/a.png"}`)
	if string(StripCommitment(plain)) != string(plain) {
		t.Fatal("args without commitment changed")
	}
}

func TestSweepRemovesOldDirs(t *testing.T) {
	data := t.TempDir()
	old := filepath.Join(data, RelayDir, "old")
	new := filepath.Join(data, RelayDir, "new")
	for _, d := range []string{old, new} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	oldTime := time.Now().Add(-2 * relayTTL)
	_ = os.Chtimes(old, oldTime, oldTime)
	Sweep(data)
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("old relay dir not swept")
	}
	if _, err := os.Stat(new); err != nil {
		t.Fatalf("fresh relay dir removed: %v", err)
	}
}

// TestRelayCopyVisibleInRealBwrap proves the file a sandboxed extension sees is
// the hub relay copy at the same path, while the host /tmp path is absent: the
// production sandbox gives /tmp its own tmpfs and does not bind the host home.
func TestRelayCopyVisibleInRealBwrap(t *testing.T) {
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		// Some local setups keep bwrap under the user's ~/.local/bin without
		// exporting it into the test process PATH.
		if home, _ := os.UserHomeDir(); home != "" {
			candidate := filepath.Join(home, ".local", "bin", "bwrap")
			if _, statErr := os.Stat(candidate); statErr == nil {
				bwrap = candidate
			}
		}
	}
	if bwrap == "" {
		t.Skip("bwrap not installed")
	}
	host := t.TempDir()
	data := t.TempDir()
	src := writePNG(t, host, "host-shot.png")
	r := prepareImage(t, data, src)
	var got map[string]any
	_ = json.Unmarshal(r.args, &got)
	relayPath := got["image"].(string)

	// Mirror the production non-strict Linux profile: system dirs read-only,
	// /tmp a fresh tmpfs, data bind-mounted at the same path, root remounted ro.
	cmd := exec.Command(bwrap,
		"--die-with-parent",
		"--unshare-user-try", "--unshare-ipc", "--unshare-pid", "--unshare-net",
		"--unshare-uts", "--unshare-cgroup-try",
		"--ro-bind", "/usr", "/usr",
		"--ro-bind", "/bin", "/bin",
		"--ro-bind", "/lib", "/lib",
		"--ro-bind", "/lib64", "/lib64",
		"--ro-bind", "/etc", "/etc",
		"--ro-bind", "/proc", "/proc",
		"--dev", "/dev",
		"--tmpfs", "/tmp", "--tmpfs", "/run",
		"--bind", data, data,
		"--remount-ro", "/",
		"/usr/bin/cat", relayPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Skipf("bwrap profile unavailable in this environment: %v: %s", err, out)
	}
	if len(out) != 108 {
		t.Fatalf("sandbox read %d bytes, want 108", len(out))
	}

	// The host source under the temp dir is not bind-mounted (only data is).
	cmd = exec.Command(bwrap,
		"--die-with-parent",
		"--unshare-user-try", "--unshare-ipc", "--unshare-pid", "--unshare-net",
		"--unshare-uts", "--unshare-cgroup-try",
		"--ro-bind", "/usr", "/usr",
		"--ro-bind", "/bin", "/bin",
		"--ro-bind", "/lib", "/lib",
		"--ro-bind", "/lib64", "/lib64",
		"--ro-bind", "/etc", "/etc",
		"--ro-bind", "/proc", "/proc",
		"--dev", "/dev",
		"--tmpfs", "/tmp", "--tmpfs", "/run",
		"--bind", data, data,
		"--remount-ro", "/",
		"/usr/bin/cat", src)
	if _, err := cmd.CombinedOutput(); err == nil {
		t.Fatal("host temp path must not be visible inside the sandbox")
	}
}

func TestPrepareKeepsSameBasenameImageAndFileDistinct(t *testing.T) {
	host := t.TempDir()
	data := t.TempDir()
	img := writePNG(t, host, "same.png")
	bin := writeFile(t, filepath.Join(host, "same.png.bin"), []byte("different"), 0o600)
	// Two different paths with the same basename is impossible in one directory;
	// use separate directories.
	imgDir := filepath.Join(host, "img")
	binDir := filepath.Join(host, "bin")
	img = writePNG(t, imgDir, "same.png")
	bin = writeFile(t, filepath.Join(binDir, "same.png"), []byte("different"), 0o600)
	args := json.RawMessage(`{"image":"` + img + `","file":"` + bin + `"}`)
	r, err := Prepare(context.Background(), data, args, map[string]bool{"image": true, "file": true})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	_ = json.Unmarshal(r.args, &got)
	if got["image"] == got["file"] {
		t.Fatalf("same basename copies collided: %s", got["image"])
	}
	for _, p := range []string{got["image"], got["file"]} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("copy missing: %v", err)
		}
	}
}
