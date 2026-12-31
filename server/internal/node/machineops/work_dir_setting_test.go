package machineops

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func unsetWorkDirEnv(t *testing.T) {
	t.Helper()
	if orig, ok := os.LookupEnv(identity.WorkDirEnv); ok {
		_ = os.Unsetenv(identity.WorkDirEnv)
		t.Cleanup(func() { _ = os.Setenv(identity.WorkDirEnv, orig) })
	}
	if orig, ok := os.LookupEnv("JARVIS_WORK_DIR"); ok {
		_ = os.Unsetenv("JARVIS_WORK_DIR")
		t.Cleanup(func() { _ = os.Setenv("JARVIS_WORK_DIR", orig) })
	}
}

func workDirCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

func TestWorkDirSettingDefaultSetPendingRestartAndReset(t *testing.T) {
	unsetWorkDirEnv(t)
	home := realTempDir(t)
	state := filepath.Join(home, ".persona")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(realTempDir(t), "persona-work")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}

	// Fresh node: default source, no pending change.
	var wr WorkRoots
	st := wr.GetWorkDir(home, state)
	if st.Effective != state || st.Pending != "" || st.Source != proto.WorkDirSourceDefault || st.ErrorCode != "" {
		t.Fatalf("default state = %+v, want effective=%q source=default", st, state)
	}

	// Save a valid empty target: marker and work-dir.json written, NO live switch.
	st, err := wr.SetWorkDir(home, state, target, nil)
	if err != nil {
		t.Fatalf("SetWorkDir(target): %v", err)
	}
	if st.Effective != state || st.Pending != target || st.Source != proto.WorkDirSourceDefault || st.ErrorCode != "" {
		t.Fatalf("after set state = %+v, want effective=%q pending=%q source=default", st, state, target)
	}
	if dir, err := wr.Dir(home, state); err != nil || dir != "" {
		t.Fatalf("live Dir changed before restart: (%q, %v)", dir, err)
	}

	markerInfo, err := os.Stat(filepath.Join(target, identity.WorkDirMarkerFile))
	if err != nil {
		t.Fatalf("marker file missing: %v", err)
	}
	cfgPath := filepath.Join(state, identity.WorkDirSettingFile)
	cfgInfo, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatalf("setting file missing: %v", err)
	}
	if runtime.GOOS != "windows" {
		if markerInfo.Mode().Perm() != 0o600 {
			t.Errorf("marker mode = %o, want 0600", markerInfo.Mode().Perm())
		}
		if cfgInfo.Mode().Perm() != 0o600 {
			t.Errorf("setting file mode = %o, want 0600", cfgInfo.Mode().Perm())
		}
	}
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var payload workDirSettingPayload
	if err := json.Unmarshal(rawCfg, &payload); err != nil || payload.Path != target {
		t.Fatalf("setting file payload = %q (%v), want path=%q", rawCfg, err, target)
	}

	// Simulated restart: new WorkRoots loads work-dir.json.
	var wr2 WorkRoots
	st2 := wr2.GetWorkDir(home, state)
	if st2.Effective != target || st2.Pending != "" || st2.Source != proto.WorkDirSourceSetting || st2.ErrorCode != "" {
		t.Fatalf("restarted state = %+v, want effective=%q source=setting pending=\"\"", st2, target)
	}
	if dir, err := wr2.Dir(home, state); err != nil || dir != target {
		t.Fatalf("restarted Dir = (%q, %v), want (%q, nil)", dir, err, target)
	}

	// Reset to default removes work-dir.json and reports pending=state until restart.
	stReset, err := wr2.SetWorkDir(home, state, "", nil)
	if err != nil {
		t.Fatalf("SetWorkDir(\"\"): %v", err)
	}
	if stReset.Effective != target || stReset.Pending != state || stReset.Source != proto.WorkDirSourceSetting {
		t.Fatalf("after reset state = %+v, want effective=%q pending=%q source=setting", stReset, target, state)
	}
	if _, err := os.Stat(cfgPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("work-dir.json still exists after reset: %v", err)
	}

	// Second restart returns to default.
	var wr3 WorkRoots
	st3 := wr3.GetWorkDir(home, state)
	if st3.Effective != state || st3.Pending != "" || st3.Source != proto.WorkDirSourceDefault {
		t.Fatalf("after reset restart = %+v, want default", st3)
	}
}

func TestWorkDirSettingEnvPrecedenceAndReadOnly(t *testing.T) {
	home := realTempDir(t)
	state := filepath.Join(home, ".persona")
	envDir := filepath.Join(realTempDir(t), "env-work")
	settingDir := filepath.Join(realTempDir(t), "setting-work")
	for _, d := range []string{state, envDir, settingDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cfgBytes, _ := json.Marshal(workDirSettingPayload{Path: settingDir})
	if err := os.WriteFile(filepath.Join(state, identity.WorkDirSettingFile), cfgBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(identity.WorkDirEnv, envDir)

	var wr WorkRoots
	st := wr.GetWorkDir(home, state)
	if st.Effective != envDir || st.Pending != "" || st.Source != proto.WorkDirSourceEnvironment || st.ErrorCode != "" {
		t.Fatalf("env precedence state = %+v, want effective=%q source=environment", st, envDir)
	}
	if _, err := wr.SetWorkDir(home, state, settingDir, nil); workDirCode(err) != string(proto.WorkDirErrEnvOverride) {
		t.Fatalf("SetWorkDir under env override: err=%v code=%q, want %q", err, workDirCode(err), proto.WorkDirErrEnvOverride)
	}
	if _, err := wr.SetWorkDir(home, state, "", nil); workDirCode(err) != string(proto.WorkDirErrEnvOverride) {
		t.Fatalf("reset under env override: err=%v code=%q, want %q", err, workDirCode(err), proto.WorkDirErrEnvOverride)
	}
}

func TestWorkDirSettingValidationErrors(t *testing.T) {
	unsetWorkDirEnv(t)
	home := realTempDir(t)
	state := filepath.Join(home, ".persona")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	base := realTempDir(t)
	missing := filepath.Join(base, "does-not-exist")
	notDir := filepath.Join(base, "plain-file")
	if err := os.WriteFile(notDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	nonEmpty := filepath.Join(base, "non-empty")
	if err := os.MkdirAll(nonEmpty, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nonEmpty, "keep.txt"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	marked := filepath.Join(base, "marked")
	if err := os.MkdirAll(marked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(marked, "existing.txt"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(marked, identity.WorkDirMarkerFile), []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	offLimit := filepath.Join(base, "off-limit")
	if err := os.MkdirAll(offLimit, 0o700); err != nil {
		t.Fatal(err)
	}

	var wr WorkRoots
	cases := []struct {
		name string
		path string
		off  func(string) error
		want proto.WorkDirErrorCode
	}{
		{"whitespace", "   ", nil, proto.WorkDirErrInvalidPath},
		{"relative", "relative/work", nil, proto.WorkDirErrInvalidPath},
		{"home", home, nil, proto.WorkDirErrInvalidPath},
		{"state overlap", filepath.Join(state, "sub"), nil, proto.WorkDirErrInvalidPath},
		{"unc backslash", `\\fileserver\share\work`, nil, proto.WorkDirErrUNCNotAllowed},
		{"unc slash", `//fileserver/share/work`, nil, proto.WorkDirErrUNCNotAllowed},
		{"missing", missing, nil, proto.WorkDirErrNotFound},
		{"not a dir", notDir, nil, proto.WorkDirErrNotDirectory},
		{"non-empty unmarked", nonEmpty, nil, proto.WorkDirErrNotEmpty},
		{"off-limits", offLimit, func(string) error { return errors.New("denied") }, proto.WorkDirErrInvalidPath},
	}
	if runtime.GOOS == "windows" {
		cases = append(cases,
			struct {
				name string
				path string
				off  func(string) error
				want proto.WorkDirErrorCode
			}{"windows 8.3 short name", `D:\PROGRA~1\persona`, nil, proto.WorkDirErrInvalidPath},
			struct {
				name string
				path string
				off  func(string) error
				want proto.WorkDirErrorCode
			}{"windows ads", `D:\work\stream:hidden`, nil, proto.WorkDirErrInvalidPath},
			struct {
				name string
				path string
				off  func(string) error
				want proto.WorkDirErrorCode
			}{"windows reserved device", `D:\CON`, nil, proto.WorkDirErrInvalidPath},
		)
	}
	for _, tc := range cases {
		if _, err := wr.SetWorkDir(home, state, tc.path, tc.off); workDirCode(err) != string(tc.want) {
			t.Errorf("%s (%q): got code=%q (err=%v), want %q", tc.name, tc.path, workDirCode(err), err, tc.want)
		}
	}

	// Non-empty directory WITH .persona-work-root marker is accepted.
	if st, err := wr.SetWorkDir(home, state, marked, nil); err != nil || st.Pending != marked {
		t.Fatalf("marked non-empty dir rejected: st=%+v err=%v", st, err)
	}

	// Symlink / NTFS junction target rejected.
	realTarget := filepath.Join(base, "real-target")
	if err := os.MkdirAll(realTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		junc := filepath.Join(base, "junc-target")
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", junc, realTarget).CombinedOutput(); err != nil {
			t.Fatalf("mklink /J failed: %v: %s", err, out)
		}
		t.Cleanup(func() { _ = os.Remove(junc) })
		if _, err := wr.SetWorkDir(home, state, junc, nil); workDirCode(err) != string(proto.WorkDirErrInvalidPath) {
			t.Errorf("junction target code = %q, want %q", workDirCode(err), proto.WorkDirErrInvalidPath)
		}
	} else {
		link := filepath.Join(base, "link-target")
		if err := os.Symlink(realTarget, link); err == nil {
			if _, err := wr.SetWorkDir(home, state, link, nil); workDirCode(err) != string(proto.WorkDirErrInvalidPath) {
				t.Errorf("symlink target code = %q, want %q", workDirCode(err), proto.WorkDirErrInvalidPath)
			}
		}
	}
}

func TestWorkDirSettingCorruptAndInvalidStartupDegradesRecoverably(t *testing.T) {
	unsetWorkDirEnv(t)
	base := realTempDir(t)
	missing := filepath.Join(base, "missing-dir")
	unmarked := filepath.Join(base, "unmarked-empty")
	if err := os.MkdirAll(unmarked, 0o700); err != nil {
		t.Fatal(err)
	}
	missingJSON, _ := json.Marshal(workDirSettingPayload{Path: missing})
	unmarkedJSON, _ := json.Marshal(workDirSettingPayload{Path: unmarked})
	goodDir := filepath.Join(base, "good-dir")
	if err := os.MkdirAll(goodDir, 0o700); err != nil {
		t.Fatal(err)
	}
	goodJSON, _ := json.Marshal(workDirSettingPayload{Path: goodDir})

	cases := []struct {
		name     string
		content  []byte
		mode     os.FileMode
		wantCode proto.WorkDirErrorCode
		unixOnly bool
	}{
		{"corrupt json", []byte("{corrupt"), 0o600, proto.WorkDirErrInvalidConfig, false},
		{"unknown field", []byte(`{"path":"` + filepath.ToSlash(goodDir) + `","extra":1}`), 0o600, proto.WorkDirErrInvalidConfig, false},
		{"trailing json", append(append([]byte{}, goodJSON...), []byte(`{"extra":1}`)...), 0o600, proto.WorkDirErrInvalidConfig, false},
		{"group writable", goodJSON, 0o660, proto.WorkDirErrInvalidConfig, true},
		{"missing target", missingJSON, 0o600, proto.WorkDirErrNotFound, false},
		{"unmarked target", unmarkedJSON, 0o600, proto.WorkDirErrNotEmpty, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.unixOnly && runtime.GOOS == "windows" {
				t.Skip("POSIX mode bits do not apply on Windows")
			}
			home := realTempDir(t)
			state := filepath.Join(home, ".persona")
			if err := os.MkdirAll(state, 0o700); err != nil {
				t.Fatal(err)
			}
			cfgPath := filepath.Join(state, identity.WorkDirSettingFile)
			if err := os.WriteFile(cfgPath, tc.content, tc.mode); err != nil {
				t.Fatal(err)
			}
			if tc.unixOnly {
				if err := os.Chmod(cfgPath, tc.mode); err != nil {
					t.Fatal(err)
				}
			}

			var wr WorkRoots
			// Setting failures must NOT block node startup (degraded mode).
			if dir, err := wr.DirForStartup(home, state, nil); err != nil || dir != "" {
				t.Fatalf("DirForStartup = (%q, %v), want (\"\", nil)", dir, err)
			}
			// Dir() itself still fails closed so workspace creation is refused.
			if dir, err := wr.Dir(home, state); err == nil || dir != "" {
				t.Fatalf("Dir = (%q, %v), want (\"\", non-nil err)", dir, err)
			}
			st := wr.GetWorkDir(home, state)
			if st.Source != proto.WorkDirSourceSetting || st.Effective != "" || st.Pending != "" || st.ErrorCode != tc.wantCode {
				t.Fatalf("GetWorkDir = %+v, want source=setting effective=\"\" pending=\"\" error_code=%q", st, tc.wantCode)
			}
			// Reset stays available in degraded mode and recovers on next restart.
			stReset, err := wr.SetWorkDir(home, state, "", nil)
			if err != nil {
				t.Fatalf("SetWorkDir(\"\") in degraded mode failed: %v", err)
			}
			if stReset.Pending != state {
				t.Fatalf("after reset pending = %q, want %q", stReset.Pending, state)
			}
			var restarted WorkRoots
			stAfter := restarted.GetWorkDir(home, state)
			if stAfter.Source != proto.WorkDirSourceDefault || stAfter.Effective != state || stAfter.ErrorCode != "" {
				t.Fatalf("after restart = %+v, want default effective=%q", stAfter, state)
			}
		})
	}
}

func TestValidateWorkDirJunctionHomeAliasRejectedOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("NTFS junction test is Windows-only")
	}
	base := realTempDir(t)
	realHome := filepath.Join(base, "real-home")
	if err := os.MkdirAll(filepath.Join(realHome, ".persona"), 0o700); err != nil {
		t.Fatal(err)
	}
	juncHome := filepath.Join(base, "junc-home")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", juncHome, realHome).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J failed: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = os.Remove(juncHome) })
	juncState := filepath.Join(juncHome, ".persona")
	// Passing the physical path of the junctioned home or a dir under its junctioned .persona must fail.
	for _, alias := range []string{realHome, filepath.Join(realHome, ".persona"), filepath.Join(realHome, ".persona", "work")} {
		if _, err := identity.ValidateWorkDirPathWithResolver(alias, juncHome, juncState, localpath.EvalExistingPrefix); !errors.Is(err, identity.ErrWorkDirInvalid) {
			t.Errorf("junction home alias %q was accepted: err=%v", alias, err)
		}
	}
}

func TestUsageServiceCountsConfiguredWorkDirAsPersonaDir(t *testing.T) {
	home := realTempDir(t)
	state := filepath.Join(home, ".persona")
	work := filepath.Join(realTempDir(t), "persona-work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "artifact.bin"), []byte("1234567890"), 0o600); err != nil {
		t.Fatal(err)
	}
	var holder UsageServiceHolder
	svc := holder.GetWithWorkDir(stubUsageHost{
		home:    home,
		dataDir: state,
	}, work)
	res, err := svc.Check(context.Background(), proto.StorageCheckParams{
		Paths:   []string{work, filepath.Join(work, "artifact.bin")},
		Purpose: proto.StoragePurposeTrash,
	})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	for _, it := range res.Items {
		if it.OK || it.Refusal != proto.RefusalPersonaData {
			t.Errorf("work dir item %q: got OK=%v Refusal=%q, want refused with %q", it.Path, it.OK, it.Refusal, proto.RefusalPersonaData)
		}
	}
}
