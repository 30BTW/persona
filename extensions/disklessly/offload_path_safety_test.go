package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

func posixShellRunner(home, stateDir string) Runner {
	return func(_ context.Context, _ *Machine, script string, _ time.Duration) (string, error) {
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "DISKLESSLY_STATE_DIR=" + stateDir}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
}

func TestOffloadCheckRejectsSymlinkedParentEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell required")
	}
	home := t.TempDir()
	stateDir := filepath.Join(home, "state")
	for _, d := range []string{filepath.Join(home, ".ssh"), filepath.Join(home, "Documents"), stateDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519"), []byte("private key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "Documents", "note.txt"), []byte("notes"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	sshAlias := filepath.Join(home, "ssh-alias")
	outsideAlias := filepath.Join(home, "outside-alias")
	if !createSymlink(t, filepath.Join(home, ".ssh"), sshAlias) || !createSymlink(t, outside, outsideAlias) {
		t.Skip("symlinks are unavailable on this platform")
	}
	paths := []string{
		filepath.Join(sshAlias, "id_ed25519"),
		filepath.Join(outsideAlias, "secret.txt"),
		filepath.Join(home, "Documents", "note.txt"),
		filepath.Join(home, "Documents"),
	}
	checks, err := checkOffloadPaths(context.Background(), posixShellRunner(home, stateDir), &Machine{ID: "box"}, "linux-amd64", offloadKinds, paths, "en")
	if err != nil {
		t.Fatal(err)
	}
	var codes []string
	for _, c := range checks {
		codes = append(codes, c.Code)
	}
	want := []string{"credentials", "outside_home", "", "standard_folder"}
	if !slices.Equal(codes, want) {
		t.Fatalf("codes = %q, want %q", codes, want)
	}
}

func TestOffloadCheckFollowsSymlinkedHomeRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell required")
	}
	realHome := t.TempDir()
	stateDir := filepath.Join(realHome, "state")
	for _, d := range []string{filepath.Join(realHome, "Documents"), stateDir, filepath.Join(realHome, ".ssh")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(realHome, "Documents", "note.txt"), []byte("notes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "internal.bin"), []byte("state"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realHome, ".ssh", "id_ed25519"), []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkHome := filepath.Join(t.TempDir(), "home")
	if !createSymlink(t, realHome, linkHome) {
		t.Skip("symlinks are unavailable on this platform")
	}
	linkState := filepath.Join(linkHome, "state")
	paths := []string{
		filepath.Join(linkHome, "Documents", "note.txt"),
		filepath.Join(linkHome, "Documents"),
		filepath.Join(linkState, "internal.bin"),
		filepath.Join(realHome, "Documents", "note.txt"),
		filepath.Join(realHome, "Documents"),
		filepath.Join(stateDir, "internal.bin"),
		filepath.Join(realHome, ".ssh", "id_ed25519"),
	}
	checks, err := checkOffloadPaths(context.Background(), posixShellRunner(linkHome, linkState), &Machine{ID: "box"}, "linux-amd64", offloadKinds, paths, "en")
	if err != nil {
		t.Fatal(err)
	}
	var codes []string
	for _, c := range checks {
		codes = append(codes, c.Code)
	}
	want := []string{"", "standard_folder", "own_data", "", "standard_folder", "own_data", "credentials"}
	if !slices.Equal(codes, want) {
		t.Fatalf("codes = %q, want %q (a symlinked home root is a legitimate path)", codes, want)
	}
}

func TestOffloadCheckRejectsPhysicalOwnPathThroughSymlinkedStateDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell required")
	}
	home := t.TempDir()
	realState := filepath.Join(home, "real-state")
	if err := os.MkdirAll(realState, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realState, "internal.bin"), []byte("state"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkState := filepath.Join(home, "state-link")
	if !createSymlink(t, realState, linkState) {
		t.Skip("symlinks are unavailable on this platform")
	}
	paths := []string{filepath.Join(realState, "internal.bin"), filepath.Join(linkState, "internal.bin")}
	checks, err := checkOffloadPaths(context.Background(), posixShellRunner(home, linkState), &Machine{ID: "box"}, "linux-amd64", offloadKinds, paths, "en")
	if err != nil {
		t.Fatal(err)
	}
	var codes []string
	for _, c := range checks {
		codes = append(codes, c.Code)
	}
	if want := []string{"own_data", "own_data"}; !slices.Equal(codes, want) {
		t.Fatalf("codes = %q, want %q", codes, want)
	}
}

func TestOffloadCheckRejectsSymlinkedAppUnderApplications(t *testing.T) {
	home := "/Users/me"
	paths := []string{"/Applications/Link/Foo.app", "/Applications/Good.app"}
	run := func(_ context.Context, _ *Machine, _ string, _ time.Duration) (string, error) {
		return "@@HOME\t" + home + "\n@@HOMEREAL\t" + home + "\n@@APPREAL\t/Applications\n" +
			"@@OWN\t" + home + "/Library/Application Support/Disklessly\t" + home + "/Library/Application Support/Disklessly\n" +
			"@@CHK\t0\tok\tdir\t-\t-\t" + home + "/.ssh/Foo.app\n" +
			"@@CHK\t1\tok\tdir\t-\t-\t/Applications/Good.app\n", nil
	}
	checks, err := checkOffloadPaths(context.Background(), run, &Machine{ID: "mac"}, "darwin-arm64", offloadKinds, paths, "en")
	if err != nil {
		t.Fatal(err)
	}
	var codes []string
	for _, c := range checks {
		codes = append(codes, c.Code)
	}
	if want := []string{"credentials", ""}; !slices.Equal(codes, want) {
		t.Fatalf("codes = %q, want %q", codes, want)
	}
}

func TestOffloadInventoryBoundsLongItemIDsAndRestores(t *testing.T) {
	longA := "/Users/dev/" + strings.Repeat("a", 300) + ".disklessly"
	longB := "/Users/dev/" + strings.Repeat("a", 299) + "b.disklessly"
	originA := strings.TrimSuffix(longA, ".disklessly")
	sections := map[string][]string{
		"INV_FILES": {
			fmt.Sprintf(`[{"id":"","placeholderPath":%q,"name":"A","kind":"file","size":1},{"id":"","placeholderPath":%q,"name":"B","kind":"file","size":1}]`, longA, longB),
		},
		"INV_PH": {
			longA + "\t" + fmt.Sprintf(`{"name":"A","originalPath":%q,"size":1}`, originA),
			longB + "\t" + `{"name":"B","originalPath":"/Users/dev/B","size":1}`,
		},
	}
	items, _ := parseInventory(sections, toolProbe{home: fakeHome}, nil, t0)
	if len(items) != 2 {
		t.Fatalf("items = %+v", items)
	}
	ids := map[string]bool{}
	for _, it := range items {
		if n := utf8.RuneCountInString(it.ID); n > maxOffloadItemIDRunes {
			t.Fatalf("item id %d runes exceeds bound", n)
		}
		ids[it.ID] = true
		if it.restore.arg != longA && it.restore.arg != longB {
			t.Fatalf("restore reference was truncated: %q", it.restore.arg)
		}
	}
	if len(ids) != 2 {
		t.Fatalf("long item ids collided: %v", ids)
	}
	fitted := fitOffloadSchema(offloadInventoryResult{
		State: invReady, At: 1, TotalBytes: 2, Items: items,
	}).(map[string]any)
	if err := wire.Validate("OffloadInventory", fitted); err != nil {
		t.Fatalf("bounded inventory violates schema: %v", err)
	}
	raw, _ := json.Marshal(fitted)
	var back struct {
		Items []offloadItem `json:"items"`
	}
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	for i, it := range items {
		if back.Items[i].ID != it.ID {
			t.Fatalf("response id %q != internal key %q", back.Items[i].ID, it.ID)
		}
	}
}
