package machineops

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

func writeWorkDirSetting(t *testing.T, state string, content []byte, mode os.FileMode) string {
	t.Helper()
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(state, identity.WorkDirSettingFile)
	if err := os.WriteFile(cfg, content, mode); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(cfg, mode); err != nil {
			t.Fatal(err)
		}
	}
	return cfg
}

func mkdirMarked(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, identity.WorkDirMarkerFile), []byte("persona-work-root\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func stubHomeRel(p, h string) (string, bool) {
	return strings.CutPrefix(p, foldPath(h)+"/")
}

func hasWorkSecret(rels []string) bool {
	return slices.ContainsFunc(rels, WorkSecret)
}

func checkStorageRefuses(t *testing.T, home, state, workDir string, failClosed bool, paths []string) {
	t.Helper()
	var holder UsageServiceHolder
	svc := holder.GetWithWorkDirGuard(stubUsageHost{
		home:       home,
		dataDir:    state,
		trashFiles: filepath.Join(home, ".trash", "files"),
		trashInfo:  filepath.Join(home, ".trash", "info"),
	}, workDir, failClosed)
	check, err := svc.Check(context.Background(), proto.StorageCheckParams{
		Paths: paths, Purpose: proto.StoragePurposeTrash,
	})
	if err != nil {
		t.Fatalf("storage.check: %v", err)
	}
	if len(check.Items) != len(paths) {
		t.Fatalf("storage.check returned %d items, want %d", len(check.Items), len(paths))
	}
	for _, it := range check.Items {
		if it.OK || it.Refusal != proto.RefusalPersonaData {
			t.Errorf("storage.check(%q) = OK=%v Refusal=%q, want refused with %q",
				it.Path, it.OK, it.Refusal, proto.RefusalPersonaData)
		}
	}
	trash, err := svc.Trash(context.Background(), proto.StorageTrashParams{
		Paths: paths, Confirm: true,
	})
	if err != nil {
		t.Fatalf("storage.trash: %v", err)
	}
	if len(trash.Items) != len(paths) {
		t.Fatalf("storage.trash returned %d items, want %d", len(trash.Items), len(paths))
	}
	for _, it := range trash.Items {
		if it.Status != proto.StorageTrashRefused || it.Refusal != proto.RefusalPersonaData {
			t.Errorf("storage.trash(%q) = status=%q refusal=%q, want refused/%q",
				it.Path, it.Status, it.Refusal, proto.RefusalPersonaData)
		}
	}
}

func TestWorkDirSettingOffLimitsSavedDegradesAndEnvFailsStartup(t *testing.T) {
	unsetWorkDirEnv(t)
	base := realTempDir(t)
	home := filepath.Join(base, "home")
	state := filepath.Join(home, ".persona")
	secret := filepath.Join(home, ".ssh")
	mkdirMarked(t, secret)
	denied := func(p string) error {
		if foldPath(p) == foldPath(secret) {
			return errors.New("off-limits")
		}
		return nil
	}

	// A saved setting naming an off-limits directory passes identity and marker
	// checks but must degrade so node.New still starts and recovery stays reachable.
	raw, err := json.Marshal(workDirSettingPayload{Path: secret})
	if err != nil {
		t.Fatal(err)
	}
	writeWorkDirSetting(t, state, raw, 0o600)
	var wr WorkRoots
	if dir, err := wr.DirForStartup(home, state, denied); err != nil || dir != "" {
		t.Fatalf("saved off-limits DirForStartup = (%q, %v), want (\"\", nil)", dir, err)
	}
	st := wr.GetWorkDir(home, state)
	if st.Source != proto.WorkDirSourceSetting || st.Effective != "" || st.Pending != "" || st.ErrorCode != proto.WorkDirErrInvalidPath {
		t.Fatalf("saved off-limits GetWorkDir = %+v, want source=setting effective=\"\" error_code=%q", st, proto.WorkDirErrInvalidPath)
	}
	if !wr.IsInConfiguredWorkDir(foldPath(secret), home, state) {
		t.Fatal("off-limits raw root must stay guarded after degradation")
	}
	if rels, failed := wr.InWorkDirs(foldPath(filepath.Join(secret, "task-workspaces", "t", "receipt.json")), home, state); !failed || !hasWorkSecret(rels) {
		t.Fatalf("InWorkDirs under off-limits root = (%v, %v), want failed secret rel", rels, failed)
	}
	if wr.IsConfiguredWorkScratch(foldPath(filepath.Join(secret, "scratch", "t")), home, state) {
		t.Fatal("degraded off-limits root must not grant scratch writability")
	}
	if dir, err := wr.Dir(home, state); err == nil || dir != "" {
		t.Fatalf("Dir after off-limits degradation = (%q, %v), want (\"\", error)", dir, err)
	}
	if wd, failClosed := wr.StorageWorkDir(home, state); wd != secret || failClosed {
		t.Fatalf("StorageWorkDir = (%q, %v), want retained raw root %q", wd, failClosed, secret)
	}

	// Remote reset removes the saved file and recovers on the next restart.
	stReset, err := wr.SetWorkDir(home, state, "", nil)
	if err != nil {
		t.Fatalf("SetWorkDir(\"\") during off-limits degradation: %v", err)
	}
	if stReset.Pending != state {
		t.Fatalf("reset pending = %q, want %q", stReset.Pending, state)
	}
	var restarted WorkRoots
	if st2 := restarted.GetWorkDir(home, state); st2.Source != proto.WorkDirSourceDefault || st2.Effective != state || st2.ErrorCode != "" {
		t.Fatalf("after reset restart = %+v, want default effective=%q", st2, state)
	}

	// The same off-limits path from PERSONA_WORK_DIR remains fatal for startup.
	t.Setenv(identity.WorkDirEnv, secret)
	var envWR WorkRoots
	if dir, err := envWR.DirForStartup(home, state, denied); err == nil {
		t.Fatalf("env off-limits DirForStartup = (%q, %v), want non-nil error", dir, err)
	} else if !errors.Is(err, identity.ErrWorkDirInvalid) {
		t.Fatalf("env off-limits error = %v, want ErrWorkDirInvalid", err)
	}
	if _, err := envWR.Dir(home, state); err == nil {
		t.Fatal("Dir under off-limits PERSONA_WORK_DIR must fail closed")
	}
}

func TestWorkDirSettingMalformedRetainsRawRootForGuards(t *testing.T) {
	unsetWorkDirEnv(t)
	base := realTempDir(t)
	type testCase struct {
		name     string
		content  func(work string) []byte
		mode     os.FileMode
		unixOnly bool
	}
	cases := []testCase{
		{
			name: "trailing json",
			content: func(work string) []byte {
				valid, _ := json.Marshal(workDirSettingPayload{Path: work})
				return append(append([]byte{}, valid...), []byte(`{"extra":1}`)...)
			},
			mode: 0o600,
		},
		{
			name: "unknown field",
			content: func(work string) []byte {
				raw, _ := json.Marshal(map[string]any{"path": work, "extra": 1})
				return raw
			},
			mode: 0o600,
		},
		{
			name: "group writable",
			content: func(work string) []byte {
				raw, _ := json.Marshal(workDirSettingPayload{Path: work})
				return raw
			},
			mode:     0o660,
			unixOnly: true,
		},
	}
	for _, tc := range cases {
		if tc.unixOnly && runtime.GOOS == "windows" {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			home := filepath.Join(base, "home-"+strings.ReplaceAll(tc.name, " ", "-"))
			if err := os.MkdirAll(home, 0o700); err != nil {
				t.Fatal(err)
			}
			state := filepath.Join(home, ".persona")
			work := filepath.Join(home, "persona-work")
			mkdirMarked(t, work)
			if err := os.MkdirAll(filepath.Join(work, "scratch", "t1"), 0o700); err != nil {
				t.Fatal(err)
			}
			writeWorkDirSetting(t, state, tc.content(work), tc.mode)

			var wr WorkRoots
			if dir, err := wr.DirForStartup(home, state, nil); err != nil || dir != "" {
				t.Fatalf("DirForStartup = (%q, %v), want (\"\", nil) degraded", dir, err)
			}
			if st := wr.GetWorkDir(home, state); st.Source != proto.WorkDirSourceSetting || st.Effective != "" || st.ErrorCode != proto.WorkDirErrInvalidConfig {
				t.Fatalf("GetWorkDir = %+v, want degraded invalid_config", st)
			}
			if wr.IsConfiguredWorkScratch(foldPath(filepath.Join(work, "scratch", "t1")), home, state) {
				t.Fatal("degraded raw root must never grant scratch writability")
			}
			if !wr.IsInConfiguredWorkDir(foldPath(work), home, state) {
				t.Fatal("recovered raw root must be guarded")
			}
			if rels, failed := wr.InWorkDirs(foldPath(filepath.Join(work, "task-workspaces", "t", "receipt.json")), home, state); !failed || !hasWorkSecret(rels) {
				t.Fatalf("InWorkDirs(task-workspaces) = (%v, %v), want failed secret rel", rels, failed)
			}
			if rels, failed := wr.InWorkDirs(foldPath(filepath.Join(work, "repos", "r.git", "config")), home, state); !failed || !hasWorkSecret(rels) {
				t.Fatalf("InWorkDirs(repos) = (%v, %v), want failed secret rel", rels, failed)
			}
			if rels, failed := wr.InWorkDirs(foldPath(filepath.Join(work, "scratch", "t1")), home, state); !failed || len(rels) == 0 {
				t.Fatalf("InWorkDirs(scratch under untrusted root) = (%v, %v), want fail-closed", rels, failed)
			}
			for _, p := range []string{work, filepath.Join(work, "scratch"), filepath.Dir(work)} {
				if !wr.HasProtectedWorkDescendant(foldPath(p), "", false, home, state, stubHomeRel) {
					t.Errorf("HasProtectedWorkDescendant(%q) = false, want true", p)
				}
			}
			sw := wr.StateAndWorkDirs(home, state)
			if !slices.ContainsFunc(sw, func(d string) bool { return foldPath(d) == foldPath(work) }) {
				t.Fatalf("StateAndWorkDirs = %v, want raw root %q", sw, work)
			}
			wd, failClosed := wr.StorageWorkDir(home, state)
			if wd != work || failClosed {
				t.Fatalf("StorageWorkDir = (%q, %v), want (%q, false)", wd, failClosed, work)
			}
			checkStorageRefuses(t, home, state, wd, failClosed, []string{
				work,
				filepath.Join(work, "scratch"),
				filepath.Join(work, "scratch", "t1"),
			})
		})
	}
}

func TestWorkDirSettingUnreadableFailsClosedForManagedTrees(t *testing.T) {
	unsetWorkDirEnv(t)
	base := realTempDir(t)
	type testCase struct {
		name  string
		setup func(t *testing.T, cfg string)
	}
	cases := []testCase{
		{
			name: "directory instead of file",
			setup: func(t *testing.T, cfg string) {
				if err := os.Mkdir(cfg, 0o700); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "corrupt json",
			setup: func(t *testing.T, cfg string) {
				if err := os.WriteFile(cfg, []byte("{corrupt"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	if runtime.GOOS != "windows" {
		cases = append(cases, testCase{
			name: "unreadable permissions",
			setup: func(t *testing.T, cfg string) {
				if err := os.WriteFile(cfg, []byte(`{"path":"/tmp/persona-work"}`), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(cfg, 0o000); err != nil {
					t.Fatal(err)
				}
			},
		})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := filepath.Join(base, "home-"+strings.ReplaceAll(tc.name, " ", "-"))
			if err := os.MkdirAll(home, 0o700); err != nil {
				t.Fatal(err)
			}
			state := filepath.Join(home, ".persona")
			if err := os.MkdirAll(state, 0o700); err != nil {
				t.Fatal(err)
			}
			cfg := filepath.Join(state, identity.WorkDirSettingFile)
			tc.setup(t, cfg)
			if tc.name == "unreadable permissions" {
				if _, err := os.ReadFile(cfg); err == nil {
					t.Skip("settings file remains readable (running as root)")
				}
			}

			var wr WorkRoots
			if dir, err := wr.DirForStartup(home, state, nil); err != nil || dir != "" {
				t.Fatalf("DirForStartup = (%q, %v), want (\"\", nil) degraded", dir, err)
			}
			if st := wr.GetWorkDir(home, state); st.Source != proto.WorkDirSourceSetting || st.Effective != "" || st.ErrorCode != proto.WorkDirErrInvalidConfig {
				t.Fatalf("GetWorkDir = %+v, want degraded invalid_config", st)
			}
			wd, failClosed := wr.StorageWorkDir(home, state)
			if wd != "" || !failClosed {
				t.Fatalf("StorageWorkDir = (%q, %v), want (\"\", true)", wd, failClosed)
			}
			for _, tree := range []string{"task-workspaces", "repos"} {
				managed := filepath.Join(home, "unknown-root", tree, "item")
				rels, failed := wr.InWorkDirs(foldPath(managed), home, state)
				if !failed || !hasWorkSecret(rels) {
					t.Errorf("InWorkDirs(%q) = (%v, %v), want failed secret rel", managed, rels, failed)
				}
				if !wr.IsInConfiguredWorkDir(foldPath(managed), home, state) {
					t.Errorf("IsInConfiguredWorkDir(%q) = false, want conservative true", managed)
				}
				if !wr.HasProtectedWorkDescendant(foldPath(managed), "", false, home, state, stubHomeRel) {
					t.Errorf("HasProtectedWorkDescendant(%q) = false, want conservative true", managed)
				}
			}
			ordinary := filepath.Join(home, "notes", "todo.txt")
			if rels, failed := wr.InWorkDirs(foldPath(ordinary), home, state); failed || rels != nil {
				t.Errorf("InWorkDirs(%q) = (%v, %v), want no match", ordinary, rels, failed)
			}
			if wr.IsInConfiguredWorkDir(foldPath(ordinary), home, state) {
				t.Errorf("IsInConfiguredWorkDir(%q) = true, want false", ordinary)
			}
			if err := os.WriteFile(filepath.Join(home, "notes.txt"), []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			checkStorageRefuses(t, home, state, wd, failClosed, []string{filepath.Join(home, "notes.txt")})
		})
	}
}

func TestWorkDirStorageProtectsDegradedSavedRoot(t *testing.T) {
	unsetWorkDirEnv(t)
	base := realTempDir(t)
	home := filepath.Join(base, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(home, ".persona")
	work := filepath.Join(home, "persona-work")
	mkdirMarked(t, work)
	scratch := filepath.Join(work, "scratch", "t1")
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scratch, "notes.md"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(workDirSettingPayload{Path: work})
	if err != nil {
		t.Fatal(err)
	}
	writeWorkDirSetting(t, state, raw, 0o600)
	// Removing the marker makes the saved root fail startup validation, while
	// the directory itself still exists and must not be trashed.
	if err := os.Remove(filepath.Join(work, identity.WorkDirMarkerFile)); err != nil {
		t.Fatal(err)
	}
	var wr WorkRoots
	if dir, err := wr.DirForStartup(home, state, nil); err != nil || dir != "" {
		t.Fatalf("DirForStartup = (%q, %v), want degraded", dir, err)
	}
	if st := wr.GetWorkDir(home, state); st.ErrorCode != proto.WorkDirErrNotEmpty {
		t.Fatalf("GetWorkDir error_code = %q, want %q", st.ErrorCode, proto.WorkDirErrNotEmpty)
	}
	wd, failClosed := wr.StorageWorkDir(home, state)
	if wd != work || failClosed {
		t.Fatalf("StorageWorkDir = (%q, %v), want (%q, false)", wd, failClosed, work)
	}
	checkStorageRefuses(t, home, state, wd, failClosed, []string{
		work,
		scratch,
		filepath.Join(work, "scratch", "t1", "notes.md"),
	})
}
