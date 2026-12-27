package doctor

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
	"pgregory.net/rapid"
)

func TestShellFirstWordDoubleQuoteEscapes(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{`"/opt/my \"quoted\" dir/bin" hook`, `/opt/my "quoted" dir/bin`},
		{`"/opt/back\\slash/bin" hook`, `/opt/back\slash/bin`},
		{`ENV="a \"b\" c" "/opt/tool \"1\"/run" --flag`, `/opt/tool "1"/run`},
		{`"/opt/keep\n/bin" hook`, `/opt/keep\n/bin`},
		{`"/unterminated\"`, ``},
	}
	for _, tc := range cases {
		if got := shellFirstWord(tc.in); got != tc.want {
			t.Errorf("shellFirstWord(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestVersionAtLeastSemVerMetadataAndSigns(t *testing.T) {
	min := [3]int{2, 1, 0}
	for _, v := range []string{
		"2.1.0",
		"2.1.3+build.1",
		"2.1.0-beta.1+meta",
		"v2.1.3",
		" V2.2.0\n",
		"2.1.318 (Claude Code)",
	} {
		if !versionAtLeast(v, min) {
			t.Errorf("versionAtLeast(%q, %v) = false, want true", v, min)
		}
	}
	for _, v := range []string{
		"",
		"2.0.99",
		"v2.0.99+build.1",
		"+2.1.0",
		"2.+1.0",
		"2.1",
		"abc",
	} {
		if versionAtLeast(v, min) {
			t.Errorf("versionAtLeast(%q, %v) = true, want false", v, min)
		}
	}
}

func TestPlistTopBOMAndMalformedKeys(t *testing.T) {
	// Valid XML plist prefixed with UTF-8 BOM must parse and preserve exact byte offsets into b.
	bomPlist := []byte("\xef\xbb\xbf" + `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>com.example.agy</string>
<key>ProgramArguments</key><array><string>/usr/bin/node</string><string>/opt/antigravity/desktop.mjs</string></array>
</dict></plist>`)
	entries, closeAt, err := plistTop(bomPlist)
	if err != nil {
		t.Fatalf("plistTop(BOM) error = %v, want nil", err)
	}
	if entries["Label"].text != "com.example.agy" {
		t.Fatalf("Label = %q, want com.example.agy", entries["Label"].text)
	}
	argsEntry := entries["ProgramArguments"]
	gotArgs := plistStrings(bomPlist[argsEntry.start:argsEntry.end])
	if len(gotArgs) != 2 || gotArgs[1] != "/opt/antigravity/desktop.mjs" {
		t.Fatalf("ProgramArguments slice = %q -> %v, want 2 args", bomPlist[argsEntry.start:argsEntry.end], gotArgs)
	}
	if !strings.HasPrefix(string(bomPlist[closeAt:]), "</dict>") {
		t.Fatalf("closeAt points to %q, want </dict>", bomPlist[closeAt:])
	}

	// Dangling key at end of dict must fail.
	dangling := []byte(`<plist version="1.0"><dict><key>Label</key><string>x</string><key>Dangling</key></dict></plist>`)
	if _, _, err := plistTop(dangling); err == nil {
		t.Fatal("plistTop(dangling key) = nil error, want error")
	}

	// Consecutive keys without a value between them must fail.
	consecutive := []byte(`<plist version="1.0"><dict><key>First</key><key>Second</key><string>x</string></dict></plist>`)
	if _, _, err := plistTop(consecutive); err == nil {
		t.Fatal("plistTop(consecutive keys) = nil error, want error")
	}
}

func TestDoctorJSONBOMAndCodexHooksDedupAndNilInstalled(t *testing.T) {
	// configCommands with UTF-8 BOM.
	bomCfg := []byte("\xef\xbb\xbf" + `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/usr/bin/personad hook"}]}]}}`)
	if got := configCommands(bomCfg); len(got) != 1 || got[0] != "/usr/bin/personad" {
		t.Fatalf("configCommands(BOM) = %v, want [/usr/bin/personad]", got)
	}

	// checkGlobalPermissionHooksIn with UTF-8 BOM settings.json.
	cfgDir := t.TempDir()
	bomSettings := []byte("\xef\xbb\xbf" + `{"hooks":{}}`)
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), bomSettings, 0o600); err != nil {
		t.Fatal(err)
	}
	chk := checkGlobalPermissionHooksIn(cfgDir, t.TempDir(), i18n.En, nil)
	if chk.Status != DoctorOK {
		t.Fatalf("checkGlobalPermissionHooksIn(BOM) = %+v, want DoctorOK", chk)
	}

	// codexHooksFileIssues: BOM-prefixed valid hooks.json must pass, nil installed must not panic.
	codexHome := t.TempDir()
	hooksPath := filepath.Join(codexHome, "hooks.json")
	if _, err := codexhooks.InstallHooks(hooksPath, "personad codex-hook"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(hooksPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hooksPath, append([]byte("\xef\xbb\xbf"), raw...), 0o600); err != nil {
		t.Fatal(err)
	}
	if issues := codexHooksFileIssues(codexHome, i18n.En, nil); len(issues) != 0 {
		t.Fatalf("codexHooksFileIssues(BOM, nil installed) = %v, want empty", issues)
	}

	// Multiple unsafe hooks in one file should emit codex_hooks_unsafe once, not N duplicates.
	unsafeRaw := strings.ReplaceAll(string(raw), `"async": true`, `"async": false`)
	if err := os.WriteFile(hooksPath, []byte(unsafeRaw), 0o600); err != nil {
		t.Fatal(err)
	}
	installed := false
	issues := codexHooksFileIssues(codexHome, i18n.En, &installed)
	if !installed {
		t.Fatal("expected installed=true for unsafe persona hooks")
	}
	seen := map[string]int{}
	for _, it := range issues {
		seen[it]++
		if seen[it] > 1 {
			t.Fatalf("codexHooksFileIssues returned duplicate issue %q in %v", it, issues)
		}
	}
}

func TestRapidDoctorVersionAndDoubleQuoteRoundTrip(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		maj := rapid.IntRange(0, 9).Draw(rt, "maj")
		min := rapid.IntRange(0, 9).Draw(rt, "min")
		pat := rapid.IntRange(0, 99).Draw(rt, "pat")
		base := fmt.Sprintf("%d.%d.%d", maj, min, pat)
		meta := rapid.SampledFrom([]string{"", "+build.42", "-rc.1+abc", " (Claude Code)"}).Draw(rt, "meta")
		prefix := rapid.SampledFrom([]string{"", "v", "V", "  "}).Draw(rt, "prefix")
		target := [3]int{2, 1, 0}
		want := maj > 2 || (maj == 2 && (min > 1 || (min == 1 && pat >= 0)))
		if got := versionAtLeast(prefix+base+meta, target); got != want {
			rt.Fatalf("versionAtLeast(%q, %v) = %v, want %v", prefix+base+meta, target, got, want)
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		// Any path without control chars/newlines double-quoted with \" and \\ round-trips through shellFirstWord.
		seg := rapid.StringMatching(`[A-Za-z0-9_./ "\\$]{1,24}`).Draw(rt, "seg")
		if strings.HasPrefix(seg, "A=") {
			return
		}
		var q strings.Builder
		q.WriteByte('"')
		for i := 0; i < len(seg); i++ {
			switch seg[i] {
			case '"', '\\', '$', '`':
				q.WriteByte('\\')
			}
			q.WriteByte(seg[i])
		}
		q.WriteByte('"')
		if got := shellFirstWord(q.String() + " hook"); got != seg {
			rt.Fatalf("shellFirstWord(%q) = %q, want %q", q.String()+" hook", got, seg)
		}
	})
}
