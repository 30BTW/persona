package workspace

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/localpath"
	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
)

func migrationID(id string) *string { return &id }

func TestAssistantMigrationPolicyBindsTrustedManager(t *testing.T) {
	home := t.TempDir()
	data := filepath.Join(home, ".persona")
	manager := "m-0123456789abcdef"
	other := "m-fedcba9876543210"
	own := filepath.Join(data, "assistant-"+manager)
	resolve := func(path string) (string, error) { return path, nil }

	tests := []struct {
		name      string
		managerID *string
		path      string
		want      bool
	}{
		{"unknown manager", nil, filepath.Join(data, "assistant", "notes.md"), false},
		{"default manager root", migrationID(""), filepath.Join(data, "assistant"), true},
		{"default manager file", migrationID(""), filepath.Join(data, "assistant", "notes.md"), true},
		{"built-in manager alias", migrationID("assistant"), filepath.Join(data, "assistant", "notes.md"), true},
		{"trusted manager root", migrationID(manager), own, true},
		{"trusted manager file", migrationID(manager), filepath.Join(own, "notes", "draft.md"), true},
		{"other manager", migrationID(manager), filepath.Join(data, "assistant-"+other, "notes.md"), false},
		{"default directory for named manager", migrationID(manager), filepath.Join(data, "assistant", "notes.md"), false},
		{"manager for default identity", migrationID(""), own, false},
		{"manager-looking non-manager", migrationID(manager), filepath.Join(data, "assistant-evil", "notes.md"), false},
		{"sibling with expected prefix", migrationID(manager), own + "-evil/notes.md", false},
		{"data root", migrationID(manager), data, false},
		{"inbox", migrationID(manager), filepath.Join(data, "inbox", "notes.md"), false},
		{"outside data", migrationID(manager), filepath.Join(home, "Documents", "notes.md"), false},
		{"lexical escape", migrationID(manager), filepath.Join(own, "..", "assistant-"+other, "notes.md"), false},
		{"malformed identity", migrationID("../assistant"), filepath.Join(data, "assistant", "notes.md"), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			policy := assistantMigrationPolicy{managerID: tc.managerID, dataDirs: []string{data}}
			if got := policy.allows(tc.path); got != tc.want {
				t.Fatalf("Allows(%q) = %v, want %v", tc.path, got, tc.want)
			}
			err := policy.check(tc.path, resolve)
			if tc.want && err != nil {
				t.Fatalf("Check rejected allowed path: %v", err)
			}
			if !tc.want && !errors.Is(err, ErrAssistantMigrationDenied) {
				t.Fatalf("Check error = %v, want ErrAssistantMigrationDenied", err)
			}
		})
	}
}

func TestAssistantMigrationPolicyAllowsMissingFinalComponent(t *testing.T) {
	home := t.TempDir()
	data := filepath.Join(home, ".persona")
	manager := "m-0123456789abcdef"
	root := filepath.Join(data, "assistant-"+manager)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	policy := assistantMigrationPolicy{managerID: migrationID(manager), dataDirs: []string{data}}
	target := filepath.Join(root, "new", "draft.md")
	resolvedRoot, err := localpath.EvalPathLinks(root)
	if err != nil {
		t.Fatal(err)
	}
	resolveMissing := func(path string) (string, error) {
		return filepath.Join(resolvedRoot, "new", filepath.Base(path)), fs.ErrNotExist
	}
	if err := policy.check(target, resolveMissing); err != nil {
		t.Fatalf("missing upload target rejected: %v", err)
	}

	resolutionFailed := errors.New("resolution failed")
	if err := policy.check(target, func(string) (string, error) { return "", resolutionFailed }); !errors.Is(err, resolutionFailed) {
		t.Fatalf("Check error = %v, want the resolver failure", err)
	}
}

func TestAssistantMigrationPolicyRejectsSymlinkAndPhysicalEscape(t *testing.T) {
	home := t.TempDir()
	data := filepath.Join(home, ".persona")
	manager := "m-0123456789abcdef"
	root := filepath.Join(data, "assistant-"+manager)
	outside := filepath.Join(home, "outside")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(outside, "secret.md")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	policy := assistantMigrationPolicy{managerID: migrationID(manager), dataDirs: []string{data}}
	resolve := func(path string) (string, error) { return localpath.EvalPathLinks(path) }

	fileLink := filepath.Join(root, "link.md")
	if err := os.Symlink(secret, fileLink); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := policy.check(fileLink, resolve); !errors.Is(err, ErrAssistantMigrationDenied) {
		t.Fatalf("final symlink error = %v, want denial", err)
	}

	dirLink := filepath.Join(root, "escape")
	if err := os.Symlink(outside, dirLink); err != nil {
		t.Fatal(err)
	}
	if err := policy.check(filepath.Join(dirLink, "secret.md"), resolve); !errors.Is(err, ErrAssistantMigrationDenied) {
		t.Fatalf("directory symlink escape error = %v, want denial", err)
	}
}

func TestRenameUploadNoReplaceDoesNotOverwriteSwappedTarget(t *testing.T) {
	dir := t.TempDir()
	from := filepath.Join(dir, "part")
	to := filepath.Join(dir, "notes.md")
	if err := os.WriteFile(from, []byte("upload"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, []byte("swapped"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RenameUpload(from, to, true); err == nil {
		t.Fatal("no-replace publish succeeded over an existing target")
	}
	assertMigrationFileContent(t, from, "upload")
	assertMigrationFileContent(t, to, "swapped")

	freeFrom := filepath.Join(dir, "free-part")
	if err := os.WriteFile(freeFrom, []byte("free"), 0o600); err != nil {
		t.Fatal(err)
	}
	freeTo, err := filelocal.ReserveNumberedChecked(dir, "free.md", false, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Lstat(freeTo); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("no-create selection reserved %s: %v", freeTo, statErr)
	}
	err = RenameUpload(freeFrom, freeTo, true)
	if errors.Is(err, ErrNoReplaceRename) && runtime.GOOS != "windows" {
		assertMigrationFileContent(t, freeFrom, "free")
		if _, statErr := os.Lstat(freeTo); !errors.Is(statErr, fs.ErrNotExist) {
			t.Fatalf("target exists after unsupported no-replace rename: %v", statErr)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	assertMigrationFileContent(t, freeTo, "free")
	if _, statErr := os.Lstat(freeFrom); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("source remains after rename: %v", statErr)
	}
}

func TestRenameUploadOrdinaryModeStillReplaces(t *testing.T) {
	dir := t.TempDir()
	from := filepath.Join(dir, "part")
	to := filepath.Join(dir, "notes.md")
	if err := os.WriteFile(from, []byte("upload"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RenameUpload(from, to, false); err != nil {
		t.Fatal(err)
	}
	assertMigrationFileContent(t, to, "upload")
}

func assertMigrationFileContent(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("%s contains %q, want %q", path, got, want)
	}
}
