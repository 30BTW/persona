package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCleanPlanBindsCacheToHomeAndKind(t *testing.T) {
	st, m := scanFor(t, sampleProbeLocal)
	sc := st.Scans[m.ID]
	for _, p := range []string{
		"/home/dev/.config/gh/", "/home/dev/Library/Keychains", "/home/dev/Documents",
		"/home/dev2/.cache/go-build", "/home/dev/.cache/go-build-old", "/home/dev/.cache/go-build/",
		"/home/dev/.cache/go-build ", "/home/dev/.cache/go-build/child", "/home/dev/go/pkg/mod",
	} {
		sc.Items = []ScanItem{{ID: "cache-gobuild", Category: CatGoCache, Path: p, CacheID: "501:1:3", Bytes: 1, Safety: SafetySafe}}
		if _, err := BuildCleanPlan(m, sc, nil, nil, false); err == nil {
			t.Errorf("allowed unexpected build cache %q", p)
		}
	}
}

func TestLegacyScanRequiresRescanBeforeCleanup(t *testing.T) {
	st, m := scanFor(t, sampleProbeLocal)
	scan := st.Scans[m.ID]
	for i := range scan.Items {
		scan.Items[i].CacheID = ""
	}
	if _, err := BuildCleanPlan(m, scan, nil, []string{"cache-gobuild"}, false); err == nil {
		t.Fatal("preview allowed a cache with no directory identity")
	}
}

func probeCaches(t *testing.T, home string) *Scan {
	t.Helper()
	_, m := localState(t)
	probe := ProbeScript[strings.Index(ProbeScript, `echo "@@SECTION:CACHES"`):strings.Index(ProbeScript, `echo "@@SECTION:TMP_LOGS"`)]
	out, err := DefaultRunner(t.Context(), m, probe, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return ParseProbeOutput(m, "@@SECTION:HOME\n"+home+"\n"+out, t0)
}

// isolatedGoEnv puts a stand-in go first on PATH so the probe's go env lookups never reach the
// host Go toolchain (an older system go could try to download a toolchain into the test HOME).
func isolatedGoEnv(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \"$1 $2\" in\n  \"env GOMODCACHE\") echo \"$HOME/go/pkg/mod\" ;;\n  *) echo \"$HOME/.cache/go-build\" ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestProbeScriptGoEnvUsesLocalToolchain(t *testing.T) {
	home := t.TempDir()
	bin := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "go.log")
	script := "#!/bin/sh\nprintf '%s %s\\n' \"$GOTOOLCHAIN\" \"$*\" >> " + shellQuote(logPath) +
		"\ncase \"$*\" in *GOMODCACHE*) echo \"$HOME/go/pkg/mod\" ;; *) echo \"$HOME/.cache/go-build\" ;; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	_ = probeCaches(t, home)
	logRaw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("probe did not consult go env: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(logRaw)), "\n")
	if len(lines) < 2 {
		t.Fatalf("go env calls = %q, want GOCACHE and GOMODCACHE", lines)
	}
	for _, line := range lines {
		if !strings.HasPrefix(line, "local ") {
			t.Fatalf("probe ran go with GOTOOLCHAIN=%q, want local", line)
		}
	}
}

func TestProbeRejectsRedirectedCaches(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", home+":/usr/bin:/bin")
	if err := os.WriteFile(filepath.Join(home, "go"), []byte("#!/bin/sh\necho \"$HOME/Documents\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "Documents", "yarn"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "Documents", "yarn", "file"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if !createSymlink(t, "Documents", filepath.Join(home, ".cache")) {
		t.Skip("symlinks are unavailable on this platform")
	}
	if items := probeCaches(t, home).Items; len(items) != 0 {
		t.Errorf("probe reported redirected caches: %v", items)
	}
}

func TestProbeRejectsHomeResolvingIntoCredentials(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	protected := filepath.Join(root, ".config", "gh")
	if err := os.MkdirAll(filepath.Join(protected, ".npm"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(protected, ".npm", "file"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if !createSymlink(t, protected, home) {
		t.Skip("symlinks are unavailable on this platform")
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", isolatedGoEnv(t)+":/usr/bin:/bin")
	if len(probeCaches(t, home).Items) != 0 {
		t.Error("accepted a cache under the physical credentials directory")
	}
}

func TestCleanChecksPhysicalTargetAfterScan(t *testing.T) {
	for _, target := range []string{"unchanged", "parent link", "cache link", "new directory"} {
		t.Run(target, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			// Never invoke a host privilege helper during the regression test.
			if err := os.WriteFile(filepath.Join(home, "sudo"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", isolatedGoEnv(t)+":"+home+":/usr/bin:/bin")
			cache := filepath.Join(home, ".cache", "yarn")
			if err := os.MkdirAll(cache, 0700); err != nil {
				t.Fatal(err)
			}
			write := func(dir string) string {
				t.Helper()
				p := filepath.Join(dir, "sentinel")
				if err := os.WriteFile(p, []byte("fixture"), 0600); err != nil {
					t.Fatal(err)
				}
				return p
			}
			write(cache)
			st, m := localState(t)
			st.Scans[m.ID] = probeCaches(t, home)
			plan, err := BuildCleanPlan(m, st.Scans[m.ID], nil, []string{"cache-yarn"}, false)
			if err != nil || len(plan.Items) != 1 {
				t.Fatalf("expected a valid cache, got %+v, %v", plan, err)
			}
			if target != "unchanged" {
				swapped := cache
				if target == "parent link" {
					swapped = filepath.Dir(cache)
				}
				if err := os.Rename(swapped, filepath.Join(home, "old")); err != nil {
					t.Fatal(err)
				}
				if target != "new directory" {
					secret := filepath.Join(home, ".config", "gh")
					if err := os.MkdirAll(secret, 0700); err != nil {
						t.Fatal(err)
					}
					if !createSymlink(t, secret, swapped) {
						t.Skip("symlinks are unavailable on this platform")
					}
				}
				if err := os.MkdirAll(cache, 0700); err != nil {
					t.Fatal(err)
				}
			}
			marker := write(cache)
			out, err := DefaultRunner(t.Context(), m, BuildItemCleanScript(plan.Items[0], nil), 10*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			_, err = os.Stat(marker)
			rc := parseCleanScriptOutput(out).exitCode
			if target == "unchanged" {
				if !os.IsNotExist(err) || rc != 0 {
					t.Fatalf("expected cache to be cleaned, stat %v, output %s", err, out)
				}
			} else if err != nil || rc == 0 {
				t.Fatalf("cleanup did not reject replacement, stat %v, output %s", err, out)
			}
		})
	}
}

func TestShellCommandDoesNotForwardHostSecrets(t *testing.T) {
	t.Setenv("PERSONA_EXTENSION_SECRETS", "fixture")
	t.Setenv("JARVIS_HUB_TOKEN", "fixture")
	t.Setenv("SSH_AUTH_SOCK", "/fixture")
	for _, m := range []*Machine{{IsLocal: true}, {Host: "build-box"}} {
		cmd, err := shellCommand(t.Context(), m, "sh -s", "-s")
		if err != nil {
			t.Fatal(err)
		}
		env := cmd.Environ()
		if slices.Contains(env, "PERSONA_EXTENSION_SECRETS=fixture") || slices.Contains(env, "JARVIS_HUB_TOKEN=fixture") || !slices.Contains(env, "SSH_AUTH_SOCK=/fixture") {
			t.Errorf("wrong child environment for local=%v", m.IsLocal)
		}
	}
}

func TestCleanRequiresSuccessAndMeasuredDelta(t *testing.T) {
	for _, tc := range []struct {
		output string
		fail   bool
	}{
		{"@@RC 1\n", true},
		{"@@RC invalid\n", true},
		{"", true},
		{"@@RC 0\n@@AFTER_B 5000\n", false},
		{"@@RC 0\n@@BEFORE_B 2000\n@@AFTER_B 2000\n", false},
	} {
		st, m := scanFor(t, sampleProbeLocal)
		runner := func(_ context.Context, _ *Machine, script string, _ time.Duration) (string, error) {
			if script == ProbeScript {
				return sampleProbeLocal, nil
			}
			return tc.output, nil
		}
		_, rec, err := ExecuteClean(t.Context(), runner, st, m, nil, []string{"cache-gobuild"}, false, false, nil, t0)
		if tc.fail {
			if err == nil || rec != nil || len(st.History) != 0 {
				t.Errorf("recorded a successful cleanup for %q", tc.output)
			}
		} else if err != nil || rec == nil || rec.FreedBytes != 0 || !slices.ContainsFunc(st.Scans[m.ID].Items, func(it ScanItem) bool { return it.ID == "cache-gobuild" }) {
			t.Errorf("replaced actual scan with an estimate for %q, error %v", tc.output, err)
		}
	}
}
