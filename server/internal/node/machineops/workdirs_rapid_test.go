package machineops

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type rapidWorkDirsEnv struct {
	home, state               string
	validWork, missingWork    string
	unmarkedWork, insideState string
	offLimits                 string
	deny                      func(string) error
}

func newRapidWorkDirsEnv(t *testing.T) rapidWorkDirsEnv {
	t.Helper()
	base := realTempDir(t)
	home := filepath.Join(base, "home")
	state := filepath.Join(home, ".persona")
	valid := filepath.Join(base, "work-valid")
	missing := filepath.Join(base, "work-missing")
	unmarked := filepath.Join(base, "work-unmarked")
	inside := filepath.Join(state, "nested")
	off := filepath.Join(home, ".ssh")
	for _, dir := range []string{state, valid, unmarked, inside, off} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, marked := range []string{valid, off} {
		if err := os.WriteFile(filepath.Join(marked, identity.WorkDirMarkerFile), []byte("persona-work-root\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return rapidWorkDirsEnv{
		home: home, state: state,
		validWork: valid, missingWork: missing,
		unmarkedWork: unmarked, insideState: inside, offLimits: off,
		deny: func(p string) error {
			if foldPath(p) == foldPath(off) {
				return errors.New("off-limits")
			}
			return nil
		},
	}
}

func assertRapidValidWorkRootGuards(t *rapid.T, wr *WorkRoots, home, state, work string) {
	t.Helper()
	if !wr.IsInConfiguredWorkDir(foldPath(filepath.Join(work, "other")), home, state) {
		t.Fatalf("valid root %q not matched by IsInConfiguredWorkDir", work)
	}
	if !wr.IsConfiguredWorkScratch(foldPath(filepath.Join(work, "scratch", "t1")), home, state) {
		t.Fatalf("valid root %q scratch not writable", work)
	}
	if rels, failed := wr.InWorkDirs(foldPath(filepath.Join(work, "task-workspaces", "t", "receipt.json")), home, state); failed || !hasWorkSecret(rels) {
		t.Fatalf("InWorkDirs(task-workspaces) = (%v, %v), want secret without failure", rels, failed)
	}
	if rels, failed := wr.InWorkDirs(foldPath(filepath.Join(work, "scratch", "t1")), home, state); failed || hasWorkSecret(rels) {
		t.Fatalf("InWorkDirs(scratch) = (%v, %v), want non-secret without failure", rels, failed)
	}
	if !wr.HasProtectedWorkDescendant(foldPath(work), "", false, home, state, stubHomeRel) {
		t.Fatalf("valid root %q not protected from subtree moves", work)
	}
	sw := wr.StateAndWorkDirs(home, state)
	if !slices.ContainsFunc(sw, func(d string) bool { return foldPath(d) == foldPath(work) }) {
		t.Fatalf("StateAndWorkDirs = %v, missing valid root %q", sw, work)
	}
	wd, failClosed := wr.StorageWorkDir(home, state)
	if foldPath(wd) != foldPath(work) || failClosed {
		t.Fatalf("StorageWorkDir = (%q, %v), want (%q, false)", wd, failClosed, work)
	}
}

func assertRapidDegradedRawRootGuards(t *rapid.T, wr *WorkRoots, home, state, raw string) {
	t.Helper()
	if !wr.IsInConfiguredWorkDir(foldPath(raw), home, state) {
		t.Fatalf("degraded raw root %q not guarded", raw)
	}
	if wr.IsConfiguredWorkScratch(foldPath(filepath.Join(raw, "scratch", "t1")), home, state) {
		t.Fatalf("degraded raw root %q granted scratch writability", raw)
	}
	for _, tree := range []string{"task-workspaces", "repos"} {
		rels, failed := wr.InWorkDirs(foldPath(filepath.Join(raw, tree, "item")), home, state)
		if !failed || !hasWorkSecret(rels) {
			t.Fatalf("InWorkDirs(%s under %q) = (%v, %v), want failed secret rel", tree, raw, rels, failed)
		}
	}
	if rels, failed := wr.InWorkDirs(foldPath(filepath.Join(raw, "scratch", "t1")), home, state); !failed || len(rels) == 0 {
		t.Fatalf("InWorkDirs(scratch under untrusted root %q) = (%v, %v), want fail-closed", raw, rels, failed)
	}
	if !wr.HasProtectedWorkDescendant(foldPath(raw), "", false, home, state, stubHomeRel) {
		t.Fatalf("degraded raw root %q not protected from subtree moves", raw)
	}
	sw := wr.StateAndWorkDirs(home, state)
	if !slices.ContainsFunc(sw, func(d string) bool { return foldPath(d) == foldPath(raw) }) {
		t.Fatalf("StateAndWorkDirs = %v, missing degraded raw root %q", sw, raw)
	}
	wd, failClosed := wr.StorageWorkDir(home, state)
	if foldPath(wd) != foldPath(raw) || failClosed {
		t.Fatalf("StorageWorkDir = (%q, %v), want (%q, false)", wd, failClosed, raw)
	}
}

func assertRapidDegradedUnknownGuards(t *rapid.T, wr *WorkRoots, home, state string) {
	t.Helper()
	wd, failClosed := wr.StorageWorkDir(home, state)
	if wd != "" || !failClosed {
		t.Fatalf("StorageWorkDir = (%q, %v), want (\"\", true)", wd, failClosed)
	}
	for _, tree := range []string{"task-workspaces", "repos"} {
		managed := filepath.Join(home, "unknown-root", tree, "item")
		rels, failed := wr.InWorkDirs(foldPath(managed), home, state)
		if !failed || !hasWorkSecret(rels) {
			t.Fatalf("InWorkDirs(%q) = (%v, %v), want conservative failed secret rel", managed, rels, failed)
		}
		if !wr.IsInConfiguredWorkDir(foldPath(managed), home, state) {
			t.Fatalf("IsInConfiguredWorkDir(%q) = false, want conservative true", managed)
		}
		if !wr.HasProtectedWorkDescendant(foldPath(managed), "", false, home, state, stubHomeRel) {
			t.Fatalf("HasProtectedWorkDescendant(%q) = false, want conservative true", managed)
		}
	}
	ordinary := filepath.Join(home, "notes", "todo.txt")
	if rels, failed := wr.InWorkDirs(foldPath(ordinary), home, state); failed || rels != nil {
		t.Fatalf("InWorkDirs(%q) = (%v, %v), want no match", ordinary, rels, failed)
	}
	if wr.IsInConfiguredWorkDir(foldPath(ordinary), home, state) {
		t.Fatalf("IsInConfiguredWorkDir(%q) = true, want false", ordinary)
	}
}

// TestRapidWorkRootsResolutionInvariants drives the setting/env/degraded state
// machine across generated scenario choices and asserts the fail-closed guard,
// storage-protection, and recovery-reporting invariants for every state.
func TestRapidWorkRootsResolutionInvariants(t *testing.T) {
	unsetWorkDirEnv(t)
	t.Cleanup(func() {
		_ = os.Unsetenv(identity.WorkDirEnv)
		_ = os.Unsetenv("JARVIS_WORK_DIR")
	})
	env := newRapidWorkDirsEnv(t)
	cfg := workDirSettingPath(env.state)
	marshalPath := func(p string) []byte {
		raw, err := json.Marshal(workDirSettingPayload{Path: p})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	rapid.Check(t, func(t *rapid.T) {
		_ = os.Unsetenv(identity.WorkDirEnv)
		_ = os.Unsetenv("JARVIS_WORK_DIR")
		_ = os.Remove(cfg)
		mode := rapid.SampledFrom([]string{
			"default",
			"env-valid", "env-missing", "env-relative", "env-offlimits",
			"setting-valid", "setting-missing", "setting-unmarked",
			"setting-offlimits", "setting-inside-state",
			"setting-trailing", "setting-unknown", "setting-corrupt",
		}).Draw(t, "mode")
		switch mode {
		case "default":
		case "env-valid":
			_ = os.Setenv(identity.WorkDirEnv, env.validWork)
		case "env-missing":
			_ = os.Setenv(identity.WorkDirEnv, env.missingWork)
		case "env-relative":
			_ = os.Setenv(identity.WorkDirEnv, "relative/work")
		case "env-offlimits":
			_ = os.Setenv(identity.WorkDirEnv, env.offLimits)
		case "setting-valid":
			_ = os.WriteFile(cfg, marshalPath(env.validWork), 0o600)
		case "setting-missing":
			_ = os.WriteFile(cfg, marshalPath(env.missingWork), 0o600)
		case "setting-unmarked":
			_ = os.WriteFile(cfg, marshalPath(env.unmarkedWork), 0o600)
		case "setting-offlimits":
			_ = os.WriteFile(cfg, marshalPath(env.offLimits), 0o600)
		case "setting-inside-state":
			_ = os.WriteFile(cfg, marshalPath(env.insideState), 0o600)
		case "setting-trailing":
			_ = os.WriteFile(cfg, append(marshalPath(env.validWork), []byte(`{"x":1}`)...), 0o600)
		case "setting-unknown":
			raw, _ := json.Marshal(map[string]any{"path": env.validWork, "extra": 1})
			_ = os.WriteFile(cfg, raw, 0o600)
		case "setting-corrupt":
			_ = os.WriteFile(cfg, []byte("{corrupt"), 0o600)
		}

		var wr WorkRoots
		startupDir, startupErr := wr.DirForStartup(env.home, env.state, env.deny)
		dir, dirErr := wr.Dir(env.home, env.state)
		st := wr.GetWorkDir(env.home, env.state)

		if dir != "" && dirErr != nil {
			t.Fatalf("%s: Dir returned non-empty %q with error %v", mode, dir, dirErr)
		}
		if len(wr.StateAndWorkDirs(env.home, env.state)) < 2 {
			t.Fatalf("%s: StateAndWorkDirs missing state/data dirs", mode)
		}

		switch mode {
		case "default":
			if startupErr != nil || startupDir != "" || dirErr != nil || dir != "" ||
				st.Source != proto.WorkDirSourceDefault || st.Effective != env.state || st.Pending != "" || st.ErrorCode != "" {
				t.Fatalf("default: dir=(%q,%v) startup=(%q,%v) st=%+v", dir, dirErr, startupDir, startupErr, st)
			}
			wd, failClosed := wr.StorageWorkDir(env.home, env.state)
			if wd != "" || failClosed {
				t.Fatalf("default StorageWorkDir = (%q, %v), want (\"\", false)", wd, failClosed)
			}
			if wr.IsConfiguredWorkScratch(foldPath(filepath.Join(env.validWork, "scratch")), env.home, env.state) {
				t.Fatal("default must not grant scratch writability")
			}
		case "env-valid":
			if startupErr != nil || startupDir != env.validWork || dirErr != nil || dir != env.validWork ||
				st.Source != proto.WorkDirSourceEnvironment || st.Effective != env.validWork || st.Pending != "" || st.ErrorCode != "" {
				t.Fatalf("env-valid: dir=(%q,%v) startup=(%q,%v) st=%+v", dir, dirErr, startupDir, startupErr, st)
			}
			assertRapidValidWorkRootGuards(t, &wr, env.home, env.state, env.validWork)
		case "env-missing":
			if startupErr != nil || startupDir != env.missingWork || dirErr != nil || dir != env.missingWork ||
				st.Source != proto.WorkDirSourceEnvironment || st.Effective != env.missingWork || st.ErrorCode != "" {
				t.Fatalf("env-missing: dir=(%q,%v) startup=(%q,%v) st=%+v", dir, dirErr, startupDir, startupErr, st)
			}
			assertRapidValidWorkRootGuards(t, &wr, env.home, env.state, env.missingWork)
		case "env-relative", "env-offlimits":
			if startupErr == nil || startupDir != "" || dirErr == nil || dir != "" || st.Source != proto.WorkDirSourceEnvironment {
				t.Fatalf("%s: dir=(%q,%v) startup=(%q,%v) st=%+v, want fatal env error", mode, dir, dirErr, startupDir, startupErr, st)
			}
			if wr.IsConfiguredWorkScratch(foldPath(filepath.Join(env.validWork, "scratch")), env.home, env.state) {
				t.Fatalf("%s must not grant scratch writability", mode)
			}
		case "setting-valid":
			if startupErr != nil || startupDir != env.validWork || dirErr != nil || dir != env.validWork ||
				st.Source != proto.WorkDirSourceSetting || st.Effective != env.validWork || st.Pending != "" || st.ErrorCode != "" {
				t.Fatalf("setting-valid: dir=(%q,%v) startup=(%q,%v) st=%+v", dir, dirErr, startupDir, startupErr, st)
			}
			assertRapidValidWorkRootGuards(t, &wr, env.home, env.state, env.validWork)
		case "setting-missing", "setting-unmarked", "setting-offlimits", "setting-inside-state":
			wantCode := map[string]proto.WorkDirErrorCode{
				"setting-missing":      proto.WorkDirErrNotFound,
				"setting-unmarked":     proto.WorkDirErrNotEmpty,
				"setting-offlimits":    proto.WorkDirErrInvalidPath,
				"setting-inside-state": proto.WorkDirErrInvalidPath,
			}[mode]
			rawRoot := map[string]string{
				"setting-missing":      env.missingWork,
				"setting-unmarked":     env.unmarkedWork,
				"setting-offlimits":    env.offLimits,
				"setting-inside-state": env.insideState,
			}[mode]
			if startupErr != nil || startupDir != "" || dirErr == nil || dir != "" ||
				st.Source != proto.WorkDirSourceSetting || st.Effective != "" || st.ErrorCode != wantCode {
				t.Fatalf("%s: dir=(%q,%v) startup=(%q,%v) st=%+v, want degraded %q", mode, dir, dirErr, startupDir, startupErr, st, wantCode)
			}
			assertRapidDegradedRawRootGuards(t, &wr, env.home, env.state, rawRoot)
		case "setting-trailing", "setting-unknown":
			if startupErr != nil || startupDir != "" || dirErr == nil || dir != "" ||
				st.Source != proto.WorkDirSourceSetting || st.Effective != "" || st.ErrorCode != proto.WorkDirErrInvalidConfig {
				t.Fatalf("%s: dir=(%q,%v) startup=(%q,%v) st=%+v, want degraded invalid_config", mode, dir, dirErr, startupDir, startupErr, st)
			}
			assertRapidDegradedRawRootGuards(t, &wr, env.home, env.state, env.validWork)
		case "setting-corrupt":
			if startupErr != nil || startupDir != "" || dirErr == nil || dir != "" ||
				st.Source != proto.WorkDirSourceSetting || st.Effective != "" || st.ErrorCode != proto.WorkDirErrInvalidConfig {
				t.Fatalf("%s: dir=(%q,%v) startup=(%q,%v) st=%+v, want degraded invalid_config", mode, dir, dirErr, startupDir, startupErr, st)
			}
			assertRapidDegradedUnknownGuards(t, &wr, env.home, env.state)
		}
	})
}

// TestRapidSetWorkDirTransitionInvariants checks that SetWorkDir either writes a
// valid atomic setting whose restart resolution matches, or returns the typed
// error and leaves the setting file absent, and that reset always clears it.
func TestRapidSetWorkDirTransitionInvariants(t *testing.T) {
	unsetWorkDirEnv(t)
	base := realTempDir(t)
	home := filepath.Join(base, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	valid := filepath.Join(base, "work-valid")
	empty := filepath.Join(base, "work-empty")
	missing := filepath.Join(base, "work-missing")
	offLimits := filepath.Join(home, ".ssh")
	for _, dir := range []string{valid, empty, offLimits} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(valid, identity.WorkDirMarkerFile), []byte("persona-work-root\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	deny := func(p string) error {
		if foldPath(p) == foldPath(offLimits) {
			return errors.New("off-limits")
		}
		return nil
	}
	rapid.Check(t, func(t *rapid.T) {
		_ = os.Unsetenv(identity.WorkDirEnv)
		_ = os.Unsetenv("JARVIS_WORK_DIR")
		state, err := os.MkdirTemp(base, "state-")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(state)
		insideState := filepath.Join(state, "nested")
		if err := os.MkdirAll(insideState, 0o700); err != nil {
			t.Fatal(err)
		}
		choice := rapid.SampledFrom([]string{
			"reset", "valid", "empty", "missing", "relative", "inside-state", "offlimits", "unc",
		}).Draw(t, "choice")
		var rawPath, wantCode, wantTarget string
		switch choice {
		case "reset":
			rawPath = ""
		case "valid":
			rawPath, wantTarget = valid, valid
		case "empty":
			rawPath, wantTarget = empty, empty
		case "missing":
			rawPath, wantCode = missing, string(proto.WorkDirErrNotFound)
		case "relative":
			rawPath, wantCode = "relative/work", string(proto.WorkDirErrInvalidPath)
		case "inside-state":
			rawPath, wantCode = insideState, string(proto.WorkDirErrInvalidPath)
		case "offlimits":
			rawPath, wantCode = offLimits, string(proto.WorkDirErrInvalidPath)
		case "unc":
			rawPath, wantCode = `//fileserver/share/work`, string(proto.WorkDirErrUNCNotAllowed)
		}
		cfg := workDirSettingPath(state)

		var wr WorkRoots
		before, _ := wr.Dir(home, state)
		st, setErr := wr.SetWorkDir(home, state, rawPath, deny)
		after, _ := wr.Dir(home, state)
		if before != after {
			t.Fatalf("%s: SetWorkDir mutated cached Dir from %q to %q", choice, before, after)
		}

		if wantCode != "" {
			if workDirCode(setErr) != wantCode {
				t.Fatalf("%s: SetWorkDir error code = %q (%v), want %q", choice, workDirCode(setErr), setErr, wantCode)
			}
			if _, err := os.Stat(cfg); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s: rejected SetWorkDir left setting file: %v", choice, err)
			}
			var restarted WorkRoots
			if rst := restarted.GetWorkDir(home, state); rst.Source != proto.WorkDirSourceDefault || rst.Effective != state {
				t.Fatalf("%s: rejected SetWorkDir changed restart resolution: %+v", choice, rst)
			}
			return
		}

		if setErr != nil {
			t.Fatalf("%s: SetWorkDir: %v", choice, setErr)
		}
		if choice == "reset" {
			if _, err := os.Stat(cfg); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("reset left setting file: %v", err)
			}
			var restarted WorkRoots
			if rst := restarted.GetWorkDir(home, state); rst.Source != proto.WorkDirSourceDefault || rst.Effective != state || rst.ErrorCode != "" {
				t.Fatalf("reset restart = %+v, want default effective=%q", rst, state)
			}
			return
		}
		if foldPath(st.Pending) != foldPath(wantTarget) {
			t.Fatalf("%s: Pending = %q, want %q", choice, st.Pending, wantTarget)
		}
		info, err := os.Stat(cfg)
		if err != nil {
			t.Fatalf("%s: setting file missing: %v", choice, err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Fatalf("%s: setting mode = %o, want 0600", choice, info.Mode().Perm())
		}
		raw, err := os.ReadFile(cfg)
		if err != nil {
			t.Fatal(err)
		}
		var payload workDirSettingPayload
		if err := json.Unmarshal(raw, &payload); err != nil || foldPath(payload.Path) != foldPath(wantTarget) {
			t.Fatalf("%s: setting payload = %q (%v), want path %q", choice, raw, err, wantTarget)
		}
		if _, err := os.Stat(filepath.Join(wantTarget, identity.WorkDirMarkerFile)); err != nil {
			t.Fatalf("%s: marker missing: %v", choice, err)
		}
		var restarted WorkRoots
		if rst := restarted.GetWorkDir(home, state); rst.Source != proto.WorkDirSourceSetting || foldPath(rst.Effective) != foldPath(wantTarget) || rst.Pending != "" || rst.ErrorCode != "" {
			t.Fatalf("%s: restart = %+v, want setting effective=%q", choice, rst, wantTarget)
		}
		if _, err := wr.SetWorkDir(home, state, "", nil); err != nil {
			t.Fatalf("%s: reset failed: %v", choice, err)
		}
		if _, err := os.Stat(cfg); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: reset left setting file: %v", choice, err)
		}
	})
}

// TestRapidSetWorkDirEnvOverrideInvariant checks that PERSONA_WORK_DIR keeps
// SetWorkDir read-only for any generated target path.
func TestRapidSetWorkDirEnvOverrideInvariant(t *testing.T) {
	unsetWorkDirEnv(t)
	base := realTempDir(t)
	home := filepath.Join(base, "home")
	state := filepath.Join(home, ".persona")
	envDir := filepath.Join(base, "env-work")
	target := filepath.Join(base, "target")
	for _, dir := range []string{home, state, envDir, target} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(target, identity.WorkDirMarkerFile), []byte("persona-work-root\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(identity.WorkDirEnv, envDir)
	rapid.Check(t, func(t *rapid.T) {
		raw := rapid.SampledFrom([]string{"", target, filepath.Join(base, "missing"), "relative/work"}).Draw(t, "raw")
		var wr WorkRoots
		if _, err := wr.SetWorkDir(home, state, raw, nil); workDirCode(err) != string(proto.WorkDirErrEnvOverride) {
			t.Fatalf("SetWorkDir(%q) under env = code %q (%v), want %q", raw, workDirCode(err), err, proto.WorkDirErrEnvOverride)
		}
		if _, err := os.Stat(workDirSettingPath(state)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("env override wrote setting file: %v", err)
		}
		st := wr.GetWorkDir(home, state)
		if st.Source != proto.WorkDirSourceEnvironment || st.Effective != envDir || st.Pending != "" || st.ErrorCode != "" {
			t.Fatalf("env override state = %+v, want effective=%q", st, envDir)
		}
	})
}
