package memguard

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type fakeFileInfo struct{ name string }

func (f fakeFileInfo) Name() string       { return f.name }
func (f fakeFileInfo) Size() int64        { return 0 }
func (f fakeFileInfo) Mode() fs.FileMode  { return 0o644 }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return false }
func (f fakeFileInfo) Sys() any           { return nil }

func TestControlPlaneUnitLinesCompatibility(t *testing.T) {
	modern := ControlPlaneUnitLines(HubMemoryLow, 252)
	wantModern := []string{"OOMPolicy=continue", "MemoryLow=1536M", "CPUWeight=1000", "IOWeight=1000", "OOMScoreAdjust=100"}
	if !slices.Equal(modern, wantModern) {
		t.Fatalf("systemd 252 lines = %v, want %v", modern, wantModern)
	}
	unknown := ControlPlaneUnitLines(NodeMemoryLow, 0)
	if !slices.Contains(unknown, "OOMPolicy=continue") || !slices.Contains(unknown, "MemoryLow=512M") {
		t.Fatalf("systemd 0 lines = %v", unknown)
	}
	legacy := ControlPlaneUnitLines(HubMemoryLow, 241)
	if slices.Contains(legacy, "OOMPolicy=continue") {
		t.Fatalf("systemd 241 must omit OOMPolicy=continue: %v", legacy)
	}
	if !slices.Equal(legacy, []string{"MemoryLow=1536M", "CPUWeight=1000", "IOWeight=1000", "OOMScoreAdjust=100"}) {
		t.Fatalf("systemd 241 lines = %v", legacy)
	}
}

func TestParseSystemdVersion(t *testing.T) {
	for raw, want := range map[string]int{
		"systemd 252 (252.30-1~deb12u2)\n+PAM": 252,
		"systemd 241 (241)\n":                  241,
		"systemd 255 (255.4-1ubuntu8)":         255,
		"not systemd":                          0,
		"":                                     0,
	} {
		if got := ParseSystemdVersion(raw); got != want {
			t.Errorf("ParseSystemdVersion(%q) = %d, want %d", raw, got, want)
		}
	}
}

func TestComputeAgentSliceLimits(t *testing.T) {
	t.Run("32GiB with swap", func(t *testing.T) {
		lim := ComputeAgentSliceLimits(32*gib, 8*gib, nil)
		if lim.MemoryHigh() != "26G" || lim.MemoryMax() != "28G" || !lim.HasSwap() || lim.Overridden() {
			t.Fatalf("got high=%s max=%s swap=%v over=%v", lim.MemoryHigh(), lim.MemoryMax(), lim.HasSwap(), lim.Overridden())
		}
	})
	t.Run("32GiB without swap disables MemoryHigh to avoid deadlock", func(t *testing.T) {
		lim := ComputeAgentSliceLimits(32*gib, 0, nil)
		if lim.MemoryHigh() != "infinity" || lim.MemoryMax() != "28G" || lim.HasSwap() {
			t.Fatalf("got high=%s max=%s swap=%v", lim.MemoryHigh(), lim.MemoryMax(), lim.HasSwap())
		}
	})
	t.Run("8GiB with swap uses percentage floor", func(t *testing.T) {
		// max(8-6, 8/2) = 4G; max(8-4, 8*0.75) = 6G
		lim := ComputeAgentSliceLimits(8*gib, 2*gib, nil)
		if lim.MemoryHigh() != "4G" || lim.MemoryMax() != "6G" {
			t.Fatalf("got high=%s max=%s, want 4G / 6G", lim.MemoryHigh(), lim.MemoryMax())
		}
	})
	t.Run("256GiB without swap (devbox scale)", func(t *testing.T) {
		lim := ComputeAgentSliceLimits(256*gib, 0, nil)
		if lim.MemoryHigh() != "infinity" || lim.MemoryMax() != "252G" {
			t.Fatalf("got high=%s max=%s, want infinity / 252G", lim.MemoryHigh(), lim.MemoryMax())
		}
	})
	t.Run("env overrides", func(t *testing.T) {
		env := map[string]string{
			AgentMemoryMaxEnv:  "12G",
			AgentMemoryHighEnv: "10G",
		}
		lim := ComputeAgentSliceLimits(32*gib, 0, func(k string) string { return env[k] })
		if lim.MemoryHigh() != "10G" || lim.MemoryMax() != "12G" || !lim.Overridden() {
			t.Fatalf("got high=%s max=%s over=%v", lim.MemoryHigh(), lim.MemoryMax(), lim.Overridden())
		}
		env[AgentMemoryMaxEnv] = "off"
		lim = ComputeAgentSliceLimits(32*gib, 8*gib, func(k string) string { return env[k] })
		if lim.MemoryMax() != "infinity" {
			t.Fatalf("off override = %q, want infinity", lim.MemoryMax())
		}
	})
	t.Run("rejects unsafe override characters", func(t *testing.T) {
		lim := ComputeAgentSliceLimits(32*gib, 0, func(k string) string {
			if k == AgentMemoryMaxEnv {
				return "12G; rm -rf /"
			}
			return ""
		})
		if lim.MemoryMax() != "28G" || lim.Overridden() {
			t.Fatalf("unsafe override accepted: max=%s over=%v", lim.MemoryMax(), lim.Overridden())
		}
	})
}

func TestComputeAgentSliceLimitsRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		memGiB := rapid.Int64Range(1, 2048).Draw(t, "memGiB")
		swapGiB := rapid.Int64Range(0, 256).Draw(t, "swapGiB")
		lim := ComputeAgentSliceLimits(memGiB*gib, swapGiB*gib, nil)
		if lim.MemoryMax() == "" || lim.MemoryMax() == "infinity" {
			t.Fatalf("expected finite MemoryMax for %d GiB, got %q", memGiB, lim.MemoryMax())
		}
		if swapGiB == 0 && lim.MemoryHigh() != "infinity" {
			t.Fatalf("expected infinity MemoryHigh without swap, got %q", lim.MemoryHigh())
		}
		if swapGiB > 0 && (lim.MemoryHigh() == "" || lim.MemoryHigh() == "infinity") {
			t.Fatalf("expected finite MemoryHigh with swap, got %q", lim.MemoryHigh())
		}
	})
}

func TestAgentOOMScoreAdj(t *testing.T) {
	if got := AgentOOMScoreAdj(nil); got != DefaultAgentOOMScoreAdj {
		t.Fatalf("nil getenv = %d, want %d", got, DefaultAgentOOMScoreAdj)
	}
	for raw, want := range map[string]int{
		"":     DefaultAgentOOMScoreAdj,
		"off":  0,
		"0":    0,
		"-100": 0,
		"700":  700,
		"1500": MaxAgentOOMScoreAdj,
		"bad":  DefaultAgentOOMScoreAdj,
	} {
		got := AgentOOMScoreAdj(func(k string) string {
			if k == AgentOOMScoreAdjEnv {
				return raw
			}
			return ""
		})
		if got != want {
			t.Errorf("AgentOOMScoreAdj(%q) = %d, want %d", raw, got, want)
		}
	}
}

func TestDetectCgroupMode(t *testing.T) {
	exists := func(paths ...string) func(string) (os.FileInfo, error) {
		set := map[string]bool{}
		for _, p := range paths {
			set[p] = true
		}
		return func(p string) (os.FileInfo, error) {
			if set[p] {
				return fakeFileInfo{name: filepath.Base(p)}, nil
			}
			return nil, os.ErrNotExist
		}
	}
	if got := DetectCgroupMode("/sys/fs/cgroup", nil, exists("/sys/fs/cgroup/cgroup.controllers")); got != CgroupModeV2 {
		t.Fatalf("v2 = %q", got)
	}
	if got := DetectCgroupMode("/sys/fs/cgroup", nil, exists("/sys/fs/cgroup/memory")); got != CgroupModeV1 {
		t.Fatalf("v1 = %q", got)
	}
	if got := DetectCgroupMode("/sys/fs/cgroup", []byte("10:memory:/user.slice\n"), exists()); got != CgroupModeV1 {
		t.Fatalf("v1 proc fallback = %q", got)
	}
	if got := DetectCgroupMode("/sys/fs/cgroup", []byte("1:name=systemd:/user.slice\n"), exists()); got != CgroupModeUnavailable {
		t.Fatalf("unavailable = %q", got)
	}
}

func TestInspectProtectionV2AndV1(t *testing.T) {
	baseEnv := func(files map[string]string, props map[string]string, mode string) hostEnv {
		return hostEnv{
			goos:    "linux",
			uid:     1001,
			home:    "/home/tester",
			xdgConf: "/home/tester/.config",
			xdgRt:   "/run/user/1001",
			cgRoot:  "/sys/fs/cgroup",
			getenv:  func(string) string { return "" },
			stat: func(p string) (os.FileInfo, error) {
				if p == "/run/user/1001/systemd/private" {
					return fakeFileInfo{name: "private"}, nil
				}
				if mode == CgroupModeV2 && p == "/sys/fs/cgroup/cgroup.controllers" {
					return fakeFileInfo{name: "cgroup.controllers"}, nil
				}
				if mode == CgroupModeV1 && p == "/sys/fs/cgroup/memory" {
					return fakeFileInfo{name: "memory"}, nil
				}
				if _, ok := files[p]; ok {
					return fakeFileInfo{name: filepath.Base(p)}, nil
				}
				return nil, os.ErrNotExist
			},
			readFile: func(p string) ([]byte, error) {
				if v, ok := files[p]; ok {
					return []byte(v), nil
				}
				return nil, os.ErrNotExist
			},
			lookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
			run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
				if len(args) == 1 && args[0] == "--version" {
					return []byte("systemd 255 (255.4)\n"), nil
				}
				key := strings.Join(args, " ")
				if v, ok := props[key]; ok {
					return []byte(v + "\n"), nil
				}
				return []byte("0\n"), nil
			},
		}
	}

	t.Run("cgroup v2 fully protected", func(t *testing.T) {
		files := map[string]string{
			"/proc/meminfo": "MemTotal:       33554432 kB\nSwapTotal:       8388608 kB\n",
			"/sys/fs/cgroup/user.slice/user-1001.slice/user@1001.service/cgroup.controllers": "cpu io memory pids\n",
			"/home/tester/.config/systemd/user.conf.d/" + ProtectDropinName:                  "[Manager]\nDefaultOOMScoreAdjust=200\n",
			"/home/tester/.config/systemd/user/personad.service":                             "[Unit]\n",
		}
		props := map[string]string{
			"show -p MemoryLow --value -- user.slice":                   "2147483648",
			"show -p MemoryLow --value -- user-1001.slice":              "2147483648",
			"show -p MemoryLow --value -- user@1001.service":            "2147483648",
			"--user show -p MemoryLow --value -- app.slice":             "2147483648",
			"show -p OOMScoreAdjust --value -- user@1001.service":       "-900",
			"--user show -p OOMScoreAdjust --value -- personad.service": "-900",
		}
		st := inspectProtectionWith(context.Background(), baseEnv(files, props, CgroupModeV2))
		if st.State() != ProtectStateProtectedV2 || !st.AncestorMemoryLowOK() || !st.ControlOOMScoreOK() {
			t.Fatalf("unexpected v2 protected status: state=%s low=%v oom=%v missing=%v",
				st.State(), st.AncestorMemoryLowOK(), st.ControlOOMScoreOK(), st.MissingAncestors())
		}
		line := StartupLogLine("node", st, "personad node protect")
		if !strings.Contains(line, "cgroup=v2") || !strings.Contains(line, "MemoryHigh=26G") || !strings.Contains(line, "MemoryMax=28G") {
			t.Fatalf("startup line = %q", line)
		}
	})

	t.Run("cgroup v2 missing ancestor MemoryLow", func(t *testing.T) {
		files := map[string]string{
			"/proc/meminfo": "MemTotal:       33554432 kB\nSwapTotal:             0 kB\n",
			"/sys/fs/cgroup/user.slice/user-1001.slice/user@1001.service/cgroup.controllers": "cpu io memory pids\n",
		}
		st := inspectProtectionWith(context.Background(), baseEnv(files, map[string]string{}, CgroupModeV2))
		if st.State() != ProtectStateUnprotected || len(st.MissingAncestors()) == 0 {
			t.Fatalf("expected unprotected v2, got state=%s missing=%v", st.State(), st.MissingAncestors())
		}
		if line := StartupLogLine("node", st, "personad node protect"); !strings.Contains(line, "personad node protect") {
			t.Fatalf("unprotected startup line should suggest protect: %q", line)
		}
	})

	t.Run("cgroup v1 degraded protected vs unprotected", func(t *testing.T) {
		files := map[string]string{
			"/proc/meminfo": "MemTotal:       268435456 kB\nSwapTotal:             0 kB\n",
			"/home/tester/.config/systemd/user/jarvisd.service":             "[Unit]\n",
			"/home/tester/.config/systemd/user/jarvisd-node.service":        "[Unit]\n",
			"/home/tester/.config/systemd/user.conf.d/" + ProtectDropinName: "[Manager]\nDefaultOOMScoreAdjust=200\n",
		}
		// Unprotected v1
		st := inspectProtectionWith(context.Background(), baseEnv(files, map[string]string{}, CgroupModeV1))
		if st.State() != ProtectStateUnprotected || st.CgroupMode() != CgroupModeV1 {
			t.Fatalf("expected unprotected v1, got state=%s mode=%s", st.State(), st.CgroupMode())
		}
		// Protected v1 via OOMScoreAdjust
		props := map[string]string{
			"show -p OOMScoreAdjust --value -- user@1001.service":           "-900",
			"--user show -p OOMScoreAdjust --value -- jarvisd.service":      "-900",
			"--user show -p OOMScoreAdjust --value -- jarvisd-node.service": "-900",
		}
		st = inspectProtectionWith(context.Background(), baseEnv(files, props, CgroupModeV1))
		if st.State() != ProtectStateProtectedV1 {
			t.Fatalf("expected protected v1, got state=%s missing=%v", st.State(), st.MissingAncestors())
		}
		line := StartupLogLine("hub", st, "personad hub protect")
		if !strings.Contains(line, "cgroup=v1 degraded") || !strings.Contains(line, "OOMScoreAdjust=ok") {
			t.Fatalf("v1 startup line = %q", line)
		}
	})
}

func TestConfigureAgentSliceV1DegradesGracefully(t *testing.T) {
	var calls [][]string
	e := hostEnv{
		goos:    "linux",
		uid:     1001,
		home:    "/home/tester",
		xdgConf: "/home/tester/.config",
		xdgRt:   "/run/user/1001",
		cgRoot:  "/sys/fs/cgroup",
		getenv:  func(string) string { return "" },
		stat: func(p string) (os.FileInfo, error) {
			if p == "/run/user/1001/systemd/private" || p == "/sys/fs/cgroup/memory" {
				return fakeFileInfo{name: filepath.Base(p)}, nil
			}
			return nil, os.ErrNotExist
		},
		readFile: func(p string) ([]byte, error) {
			if p == "/proc/meminfo" {
				return []byte("MemTotal:       268435456 kB\nSwapTotal: 0 kB\n"), nil
			}
			return nil, os.ErrNotExist
		},
		lookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
		run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			calls = append(calls, args)
			if slices.Contains(args, "set-property") {
				return []byte("Failed to set unit properties on app-persona-agents.slice: Operation not supported"), errors.New("exit 1")
			}
			return []byte("systemd 252 (252.30)\n"), nil
		},
	}
	st, err := configureAgentSliceWith(context.Background(), e)
	if err != nil {
		t.Fatalf("cgroup v1 must degrade gracefully without error, got: %v", err)
	}
	if st.CgroupMode() != CgroupModeV1 {
		t.Fatalf("cgroup mode = %q, want v1", st.CgroupMode())
	}
	for _, c := range calls {
		if slices.Contains(c, "set-property") {
			for _, arg := range c {
				if strings.HasPrefix(arg, "MemoryHigh=") || strings.HasPrefix(arg, "MemoryMax=") {
					t.Fatalf("cgroup v1 must not pass MemoryHigh/MemoryMax to set-property: %v", c)
				}
			}
		}
	}
}

func TestBuildAndApplyProtectPlanInstallAndUndo(t *testing.T) {
	home := t.TempDir()
	userUnits := filepath.Join(home, ".config", "systemd", "user")
	if err := os.MkdirAll(userUnits, 0o755); err != nil {
		t.Fatal(err)
	}
	// Simulate an existing machine running legacy jarvisd.service + jarvisd-node.service + persona-manager-assistant.service.
	for _, u := range []string{"jarvisd.service", "jarvisd-node.service", "persona-manager-assistant.service"} {
		if err := os.WriteFile(filepath.Join(userUnits, u), []byte("[Unit]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	makeEnv := func(cgMode string) hostEnv {
		return hostEnv{
			goos:    "linux",
			uid:     1001,
			home:    home,
			xdgConf: filepath.Join(home, ".config"),
			xdgRt:   filepath.Join(home, "run"),
			cgRoot:  "/sys/fs/cgroup",
			getenv:  func(string) string { return "" },
			stat: func(p string) (os.FileInfo, error) {
				switch p {
				case "/sys/fs/cgroup/cgroup.controllers":
					if cgMode == CgroupModeV2 {
						return fakeFileInfo{name: "cgroup.controllers"}, nil
					}
					return nil, os.ErrNotExist
				case "/sys/fs/cgroup/memory":
					if cgMode == CgroupModeV1 {
						return fakeFileInfo{name: "memory"}, nil
					}
					return nil, os.ErrNotExist
				case "/etc/systemd/system/sshd.service", "/lib/systemd/system/ssh.service", "/usr/lib/systemd/system/tailscaled.service":
					return fakeFileInfo{name: filepath.Base(p)}, nil
				}
				return os.Stat(p)
			},
			evalSymlinks: func(p string) (string, error) {
				if p == "/etc/systemd/system/sshd.service" {
					return "/lib/systemd/system/ssh.service", nil
				}
				return p, nil
			},
			readFile: os.ReadFile,
			lookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
			run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
				if len(args) == 1 && args[0] == "--version" {
					return []byte("systemd 252 (252.30)\n"), nil
				}
				return nil, nil
			},
		}
	}

	for _, mode := range []string{CgroupModeV2, CgroupModeV1} {
		t.Run("plan "+mode, func(t *testing.T) {
			e := makeEnv(mode)
			plan, err := buildProtectPlanWith(context.Background(), e, false)
			if err != nil {
				t.Fatal(err)
			}
			summary := plan.RenderSummary()
			script := plan.RenderSudoScript()
			for _, want := range []string{
				"/etc/systemd/system/user.slice.d/" + ProtectDropinName,
				"/etc/systemd/system/user-1001.slice.d/" + ProtectDropinName,
				"/etc/systemd/system/user@1001.service.d/" + ProtectDropinName,
				"/etc/systemd/system/system.slice.d/" + ProtectDropinName,
				"/etc/systemd/system/ssh.service.d/" + ProtectDropinName,
				"/etc/systemd/system/tailscaled.service.d/" + ProtectDropinName,
				"MemoryLow=2G",
				"MemoryLow=512M",
				"MemoryLow=256M",
				"OOMScoreAdjust=-900",
				"systemctl daemon-reload",
				"systemctl show -p MainPID --value -- 'user@1001.service'",
				"systemctl show -p MainPID --value -- 'ssh.service'",
				"/proc/$_pid/oom_score_adj",
			} {
				if !strings.Contains(script, want) {
					t.Errorf("sudo script missing %q:\n%s", want, script)
				}
			}
			// Alias symlink sshd.service -> ssh.service must be deduplicated to canonical ssh.service only.
			if strings.Contains(script, "/etc/systemd/system/sshd.service.d/") {
				t.Errorf("alias symlink sshd.service should be deduplicated to ssh.service:\n%s", script)
			}
			// init.scope drop-in must use [Scope] MemoryLow= (never invalid OOMScoreAdjust=).
			for _, f := range plan.UserFiles() {
				if strings.Contains(f.Path(), "init.scope.d") {
					if strings.Contains(f.Content(), "OOMScoreAdjust=") || !strings.Contains(f.Content(), "MemoryLow=256M") {
						t.Errorf("init.scope drop-in invalid:\n%s", f.Content())
					}
				}
			}
			if mode == CgroupModeV2 && !strings.Contains(script, "Delegate=cpu cpuset io memory pids") {
				t.Errorf("v2 plan should include memory delegation:\n%s", script)
			}
			if mode == CgroupModeV1 && !strings.Contains(summary, "cgroup v1") {
				t.Errorf("v1 summary should explain cgroup v1 behavior:\n%s", summary)
			}

			// Apply (using fake sudo runner — never touches /etc).
			var ranSudo string
			if err := applyProtectPlanWith(context.Background(), e, plan, func(_ context.Context, s string) error {
				ranSudo = s
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if ranSudo != script {
				t.Fatalf("sudo script mismatch")
			}
			for _, f := range plan.UserFiles() {
				b, err := os.ReadFile(f.Path())
				if err != nil {
					t.Fatalf("expected user drop-in %s: %v", f.Path(), err)
				}
				if string(b) != f.Content() {
					t.Fatalf("content mismatch for %s", f.Path())
				}
			}
			// Verify legacy unit drop-ins were written.
			for _, u := range []string{"jarvisd.service", "jarvisd-node.service", "persona-manager-assistant.service"} {
				p := filepath.Join(userUnits, u+".d", ProtectDropinName)
				b, err := os.ReadFile(p)
				if err != nil {
					t.Fatalf("missing drop-in for %s: %v", u, err)
				}
				if !strings.Contains(string(b), "OOMScoreAdjust=-900") || !strings.Contains(string(b), "OOMPolicy=continue") {
					t.Fatalf("unexpected drop-in for %s:\n%s", u, b)
				}
			}
			// Undo removes every user drop-in and renders rm -f for system drop-ins.
			undoPlan, err := buildProtectPlanWith(context.Background(), e, true)
			if err != nil {
				t.Fatal(err)
			}
			undoScript := undoPlan.RenderSudoScript()
			for _, want := range []string{
				"rm -f '/etc/systemd/system/user@1001.service.d/" + ProtectDropinName + "'",
				"for _f in /etc/systemd/system/user@*.service.d/" + ProtectDropinName,
				"rm -f '/etc/systemd/system/user.slice.d/" + ProtectDropinName + "'",
				"rm -f '/etc/systemd/system/system.slice.d/" + ProtectDropinName + "'",
				"rm -f '/etc/systemd/system/ssh.service.d/" + ProtectDropinName + "'",
				"systemctl show -p OOMScoreAdjust --value -- 'user@1001.service'",
				"systemctl show -p OOMScoreAdjust --value -- 'ssh.service'",
				"/proc/$_pid/oom_score_adj",
			} {
				if !strings.Contains(undoScript, want) {
					t.Fatalf("undo script missing %q:\n%s", want, undoScript)
				}
			}
			if err := applyProtectPlanWith(context.Background(), e, undoPlan, func(_ context.Context, s string) error {
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			for _, f := range undoPlan.UserFiles() {
				if _, err := os.Stat(f.Path()); !os.IsNotExist(err) {
					t.Fatalf("undo left user drop-in %s behind", f.Path())
				}
			}
		})
	}
}
