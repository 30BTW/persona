package doctor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/i18n"
)

func minimalDoctorOptions(t *testing.T) Options {
	t.Helper()
	dir := t.TempDir()
	claudeDir := t.TempDir()
	return Options{
		Dir:             dir,
		Bin:             filepath.Join(dir, "personad"),
		NodeSock:        filepath.Join(dir, "n.sock"),
		RuntimeSock:     filepath.Join(dir, "r.sock"),
		HerdrSock:       filepath.Join(dir, "h.sock"),
		ClaudeConfigDir: claudeDir,
		ClaudeVersion:   func(context.Context) string { return "2.1.5" },
		GenerateFiles:   func(_, _ string) ([]GeneratedFile, error) { return nil, nil },
		WriteFiles:      func(_ string, _ []GeneratedFile) error { return nil },
		SandboxOn:       func(string) (bool, string) { return false, "" },
		SandboxProbe:    func() sandbox.Support { return sandbox.Support{OS: "darwin", SandboxExec: true} },
		ReadSandboxStatus: func(string) map[string]SandboxStatus {
			return map[string]SandboxStatus{}
		},
	}
}

func TestDoctorLegacyAgyLaunchAgents(t *testing.T) {
	dir := t.TempDir()
	customDesktopPlist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>Label</key><string>com.example.custom-desktop-label</string>
  <key>ProgramArguments</key><array>
    <string>/opt/homebrew/bin/node</string>
    <string>/Users/example/.persona/runtime-packages/persona-antigravity-runtime/abc/antigravity/desktop.mjs</string>
  </array>
</dict></plist>`
	customCompanionPlist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>Label</key><string>org.example.agy-desktop</string>
  <key>ProgramArguments</key><array>
    <string>/usr/local/bin/node</string>
    <string>/Users/example/bin/desktop-companion.mjs</string>
  </array>
</dict></plist>`
	unrelatedEnvPlist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>Label</key><string>com.example.unrelated</string>
  <key>ProgramArguments</key><array>
    <string>/Users/example/.persona/bin/personad</string>
    <string>node</string>
  </array>
  <key>EnvironmentVariables</key><dict>
    <key>NOTE</key><string>antigravity/desktop.mjs</string>
  </dict>
</dict></plist>`
	want := []string{
		"com.example.custom-desktop.plist",
		"com.persona.antigravity.plist",
		"io.persona.antigravity-companion-old.plist",
		"io.persona.antigravity-companion.plist",
		"org.example.desktop-companion.plist",
	}
	for _, name := range []string{
		"com.persona.antigravity.plist",
		"io.persona.antigravity-companion-old.plist",
		"io.persona.antigravity-companion.plist",
		"com.persona.node.plist",
		"com.persona.antigravity.plist.disabled",
		"other.antigravity.plist",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("legacy agent"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{
		"com.example.custom-desktop.plist":    customDesktopPlist,
		"org.example.desktop-companion.plist": customCompanionPlist,
		"com.example.unrelated.plist":         unrelatedEnvPlist,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "com.persona.antigravity-directory.plist"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.Ja, i18n.ZhHans} {
		c, ok := checkLegacyAgyLaunchAgents(Options{Lang: lang, LegacyAgyLaunchAgentsDir: dir})
		if !ok || c.Name != legacyAgyLaunchAgentCheck || c.Status != DoctorWarn || !slices.Equal(c.Items, want) {
			t.Fatalf("%s: check = %+v, included = %v", lang, c, ok)
		}
		if c.Detail == "" || c.Hint == "" || strings.Contains(c.Detail+c.Hint, "node-doctor.") {
			t.Fatalf("%s: missing localization: %+v", lang, c)
		}
	}
	for _, dir := range []string{"", t.TempDir(), filepath.Join(t.TempDir(), "missing")} {
		if _, ok := checkLegacyAgyLaunchAgents(Options{LegacyAgyLaunchAgentsDir: dir}); ok {
			t.Fatalf("empty or missing directory %q included a check", dir)
		}
	}
}

func TestDoctorFixCustomAgyDesktopLaunchAgentUsesPlistLabel(t *testing.T) {
	opts := minimalDoctorOptions(t)
	dir := t.TempDir()
	body := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>Label</key><string>com.example.custom-label</string>
  <key>ProgramArguments</key><array>
    <string>/opt/homebrew/bin/node</string>
    <string>/Users/example/antigravity/desktop.mjs</string>
  </array>
</dict></plist>`
	name := "com.example.custom-file.plist"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	opts.LegacyAgyLaunchAgentsDir = dir
	opts.LaunchdTarget = "gui/123/com.persona.node"
	opts.Fix = true
	var calls [][]string
	opts.Launchctl = func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, args)
		return "", errors.New("not loaded")
	}
	rep := Run(t.Context(), opts)
	if !slices.Contains(rep.Fixed, legacyAgyLaunchAgentCheck) {
		t.Fatalf("fixed = %v, want %s", rep.Fixed, legacyAgyLaunchAgentCheck)
	}
	if len(calls) != 1 || !slices.Equal(calls[0], []string{"bootout", "gui/123/com.example.custom-label"}) {
		t.Fatalf("launchctl calls = %v, want bootout gui/123/com.example.custom-label", calls)
	}
	if _, err := os.Stat(filepath.Join(dir, name+".disabled")); err != nil {
		t.Fatalf("expected disabled custom plist: %v", err)
	}
}

func TestDoctorFixLegacyAgyLaunchAgents(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		fix, inside, launchctl, block bool
	}{
		{name: "read only", launchctl: true},
		{name: "inside node", fix: true, inside: true, launchctl: true},
		{name: "bootout failure is best effort", fix: true, launchctl: true},
		{name: "without launchctl", fix: true},
		{name: "remove if rename fails", fix: true, launchctl: true, block: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := minimalDoctorOptions(t)
			dir := t.TempDir()
			names := []string{"com.persona.antigravity.plist", "io.persona.antigravity-companion.plist"}
			for _, name := range append(slices.Clone(names), "com.persona.node.plist") {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("legacy agent"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.block {
				if err := os.Mkdir(filepath.Join(dir, names[0]+".disabled"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			opts.LegacyAgyLaunchAgentsDir = dir
			opts.LaunchdTarget = "gui/123/com.persona.node"
			opts.Fix, opts.InsideNode = tc.fix, tc.inside
			var calls [][]string
			if tc.launchctl {
				opts.Launchctl = func(_ context.Context, args ...string) (string, error) {
					calls = append(calls, args)
					return "", errors.New("not loaded")
				}
			}
			rep := Run(t.Context(), opts)
			fixed := tc.fix && !tc.inside
			if slices.Contains(rep.Fixed, legacyAgyLaunchAgentCheck) != fixed {
				t.Fatalf("fixed = %v, want cleanup = %v", rep.Fixed, fixed)
			}
			for i, name := range names {
				path := filepath.Join(dir, name)
				if fixed {
					if _, err := os.Stat(path); !os.IsNotExist(err) {
						t.Fatalf("legacy plist remains: %s: %v", path, err)
					}
					if !tc.block || i != 0 {
						if data, err := os.ReadFile(path + ".disabled"); err != nil || string(data) != "legacy agent" {
							t.Fatalf("disabled plist was not preserved: %s: %v", path, err)
						}
					}
				} else if _, err := os.Stat(path); err != nil {
					t.Fatalf("read-only run changed %s: %v", path, err)
				}
			}
			if _, err := os.Stat(filepath.Join(dir, "com.persona.node.plist")); err != nil {
				t.Fatalf("unrelated agent changed: %v", err)
			}
			wantCalls := 0
			if fixed && tc.launchctl {
				wantCalls = len(names)
			}
			if len(calls) != wantCalls {
				t.Fatalf("launchctl calls = %v, want %d", calls, wantCalls)
			}
			for i, call := range calls {
				if !slices.Equal(call, []string{"bootout", "gui/123/" + strings.TrimSuffix(names[i], ".plist")}) {
					t.Fatalf("bootout = %v", call)
				}
			}
			if _, ok := checkLegacyAgyLaunchAgents(opts); ok == fixed {
				t.Fatalf("check included after cleanup = %v, fixed = %v", ok, fixed)
			}
			if fixed {
				if again := Run(t.Context(), opts); slices.Contains(again.Fixed, legacyAgyLaunchAgentCheck) {
					t.Fatalf("cleanup is not idempotent: %v", again.Fixed)
				}
			}
		})
	}
}
