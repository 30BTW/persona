package nodekit

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFixedCodexWrapperArgs(t *testing.T) {
	valid := [][]string{
		{"$@"},
		{"${@}"},
		{"--model", "example-model", "$@"},
		{"-m", "example-model", "-p", "team", "$@"},
		{"-mexample-model", "-pteam", "$@"},
		{"--model=example-model", "--profile=team", "--config=model_reasoning_effort=high", "$@"},
		{"-c", "model=example-model", "-c", "model_provider=custom", "$@"},
		{"-cmodel=example-model", "$@"},
		{"-c=model=example-model", "$@"},
		{"--oss", "$@"},
		{"--full-auto", "$@"},
		{"--dangerously-bypass-approvals-and-sandbox", "$@"},
		{"--yolo", "$@"},
		{"--approve-for-me", "$@"},
		{"--search", "$@"},
		{"--no-alt-screen", "$@"},
		{"--no-daemon", "$@"},
		{"--strict-config", "$@"},
		{"-s", "workspace-write", "-a", "never", "$@"},
		{"-sworkspace-write", "-anever", "$@"},
		{"--enable", "feature_x", "--disable", "memories", "--no-alt-screen", "$@"},
	}
	for _, args := range valid {
		if !FixedCodexWrapperArgs(args) {
			t.Errorf("FixedCodexWrapperArgs(%q) = false, want true", args)
		}
	}

	invalid := [][]string{
		nil,
		{"-p", "team"},
		{"$*"},
		{"${*}"},
		{"$@", "$@"},
		{"$@", "$*"},
		{"$*", "$@"},
		{"$@", "-p", "team"},
		{"$@", "-csandbox_mode=workspace-write"},
		{"exec", "summarize", "$@"},
		{"app-server", "$@"},
		{"login", "$@"},
		{"mcp", "list", "$@"},
		{"resume", "abc", "$@"},
		{"fix the tests", "$@"},
		{"-p", "team", "--", "$@"},
		{"-p", "$@"},
		{"--model", "$@"},
		{"--model=", "$@"},
		{"-m=", "$@"},
		{"--help", "$@"},
		{"-h", "$@"},
		{"--version", "$@"},
		{"-V", "$@"},
		{"-z", "$@"},
		{"--remote", "ws://127.0.0.1:4567", "$@"},
		{"--remote=ws://127.0.0.1:4567", "$@"},
		{"--remote-auth-token-env", "TOK", "$@"},
		{"--not-a-codex-option", "$@"},
		{"--not-a-codex-option=value", "$@"},
		{"--yolo=true", "$@"},
		{"--json", "$@"},
		{"--ephemeral", "$@"},
		{"--output-schema", "/tmp/schema.json", "$@"},
		{"-o", "/tmp/out.txt", "$@"},
	}
	for _, args := range invalid {
		if FixedCodexWrapperArgs(args) {
			t.Errorf("FixedCodexWrapperArgs(%q) = true, want false", args)
		}
	}
}

func TestCodexWrapperModel(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"$@"}, ""},
		{[]string{"-m", "example-a", "$@"}, "example-a"},
		{[]string{"--model", "example-b", "$@"}, "example-b"},
		{[]string{"--model=example-c", "$@"}, "example-c"},
		{[]string{"-mexample-d", "$@"}, "example-d"},
		{[]string{"-c", `model="example-e"`, "$@"}, "example-e"},
		{[]string{"-cmodel=example-attached", "$@"}, "example-attached"},
		{[]string{"-c=model=example-eq", "$@"}, "example-eq"},
		{[]string{"--config", "model='example-f'", "$@"}, "example-f"},
		{[]string{"--config=model=example-g", "$@"}, "example-g"},
		{[]string{"-m", "first", "--model", "second", "$@"}, "second"},
		{[]string{"-m", "$MODEL", "$@"}, ""},
		{[]string{"-c", "model=$(cat m)", "$@"}, ""},
		{[]string{"-p", "team", "$@"}, ""},
	}
	for _, tc := range cases {
		if got := CodexWrapperModel(tc.args); got != tc.want {
			t.Errorf("CodexWrapperModel(%q) = %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestIsSafeWrapperSetCommand(t *testing.T) {
	for _, cmd := range [][]string{
		{"set", "-e"},
		{"set", "-u"},
		{"set", "-eu"},
		{"set", "-e", "-u"},
		{"set", "-o", "pipefail"},
		{"set", "-euo", "pipefail"},
		{"set", "-o", "errexit", "-o", "nounset"},
	} {
		if !IsSafeWrapperSetCommand(cmd) {
			t.Errorf("IsSafeWrapperSetCommand(%q) = false, want true", cmd)
		}
	}
	for _, cmd := range [][]string{
		{"set"},
		{"set", "--", "a", "b"},
		{"set", "-a"},
		{"set", "-x"},
		{"set", "+e"},
		{"set", "-o", "allexport"},
		{"set", "-eo"},
		{"echo", "-e"},
	} {
		if IsSafeWrapperSetCommand(cmd) {
			t.Errorf("IsSafeWrapperSetCommand(%q) = true, want false", cmd)
		}
	}
}

func TestWrapperSegmentMatchesCall(t *testing.T) {
	if !WrapperSegmentMatchesCall(`exec codex "$@"`, `exec codex "$@"`) {
		t.Error("exact match failed")
	}
	if !WrapperSegmentMatchesCall(`exec codex "$@"`, `exec codex "$@" # team profile`) {
		t.Error("inline comment match failed")
	}
	if WrapperSegmentMatchesCall(`exec codex "$@"`, `exec codex "$@"#not-a-comment`) {
		t.Error("attached # must not match as inline comment")
	}
	if WrapperSegmentMatchesCall(`exec codex "$@"`, `exec codex "$@" | cat`) {
		t.Error("pipeline must not match")
	}
}

func TestCodexReadonlyConflict(t *testing.T) {
	for _, argv := range [][]string{
		{"codex", "--yolo"},
		{"codex", "--full-auto"},
		{"codex", "--sandbox=workspace-write"},
		{"codex", "-sworkspace-write"},
		{"codex", "-anever"},
		{"codex", "-c", "sandbox_mode=workspace-write"},
		{"codex", "--config=approval_policy=never"},
		{"codex", "-csandbox_mode=workspace-write", "$@"},
		{"codex", "$@", "-csandbox_mode=workspace-write"},
		{"codex", "-c=sandbox_mode=workspace-write", "$@"},
		{"codex", "-capproval_policy=never", "$@"},
		{"codex", "$@", "-capproval_policy=never"},
		{"codex", "-cdefault_permissions=allow", "$@"},
		{"codex", "-cpermissions.network=allow", "$@"},
		{"codex", "-c"},
		{"codex", "--config"},
		{"codex", "-c", "$@"},
		{"codex", "--config", "$@"},
		{"codex", "-c", "${@}"},
		{"codex", "--config", "${@}"},
		{"codex", "$@", "-c"},
		{"codex", "$@", "--config"},
		{"codex", "-c$@", "$@"},
		{"codex", "--config=$@", "$@"},
		{"codex", "-c", "$KEY=val", "$@"},
		{"codex", "-m", "$@"},
		{"codex", "-p", "$@"},
		{"codex", "--"},
	} {
		if !CodexReadonlyConflict(argv) {
			t.Errorf("CodexReadonlyConflict(%q) = false, want true", argv)
		}
	}
	for _, argv := range [][]string{
		{"codex", "-m", "example-model", "-p", "team"},
		{"codex", "-c", "model_reasoning_effort=high"},
		{"codex", "-cmodel_reasoning_effort=high", "$@"},
		{"codex", "-cmodel=example-model", "$@"},
		{"codex", "--model", "-sample"},
		{"codex", "-m-sample", "$@"},
	} {
		if CodexReadonlyConflict(argv) {
			t.Errorf("CodexReadonlyConflict(%q) = true, want false", argv)
		}
	}
}

func TestParseCodexScriptQuotingAndForwarding(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home-user")

	// 1. Unquoted and double-quoted $HOME plus unquoted leading ~ expand cleanly.
	for _, tc := range []struct {
		name string
		head string
		want string
	}{
		{
			name: "double quoted HOME",
			head: "#!/bin/sh\nexport CODEX_HOME=\"$HOME/.codex-dbl\"\nexec codex \"$@\"\n",
			want: filepath.Join(home, ".codex-dbl"),
		},
		{
			name: "unquoted HOME",
			head: "#!/bin/sh\nexport CODEX_HOME=$HOME/.codex-unq\nexec codex \"$@\"\n",
			want: filepath.Join(home, ".codex-unq"),
		},
		{
			name: "unquoted tilde",
			head: "#!/bin/sh\nexport CODEX_HOME=~/.codex-tilde\nexec codex \"$@\"\n",
			want: filepath.Join(home, ".codex-tilde"),
		},
		{
			name: "double quoted HOME with single-quoted comment",
			head: "#!/bin/sh\nexport CODEX_HOME=\"$HOME/.codex-cmt\" # '$HOME'\nexec codex \"$@\"\n",
			want: filepath.Join(home, ".codex-cmt"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, env, args, envUnknown, branch, hasRemote, ok := ParseCodexScript("/tmp/w", tc.head, home, nil, 64<<10, 16<<10)
			if !ok || envUnknown || branch || hasRemote || env["CODEX_HOME"] != tc.want || !slices.Equal(args, []string{"$@"}) {
				t.Fatalf("got ok=%v envUnknown=%v branch=%v remote=%v env=%v args=%v, want CODEX_HOME=%q",
					ok, envUnknown, branch, hasRemote, env, args, tc.want)
			}
		})
	}

	// 2. Single-quoted, escaped, and quoted-tilde CODEX_HOME stay literal (never expanded to real home) and fail closed.
	for _, tc := range []struct {
		name string
		head string
		want string
	}{
		{
			name: "single quoted dollar HOME",
			head: "#!/bin/sh\nexport CODEX_HOME='$HOME/.codex-literal'\nexec codex \"$@\"\n",
			want: "$HOME/.codex-literal",
		},
		{
			name: "double quoted escaped dollar HOME",
			head: "#!/bin/sh\nexport CODEX_HOME=\"\\$HOME/.codex-escaped\"\nexec codex \"$@\"\n",
			want: "$HOME/.codex-escaped",
		},
		{
			name: "unquoted escaped dollar HOME",
			head: "#!/bin/sh\nexport CODEX_HOME=\\$HOME/.codex-unesc\nexec codex \"$@\"\n",
			want: "$HOME/.codex-unesc",
		},
		{
			name: "single quoted tilde",
			head: "#!/bin/sh\nexport CODEX_HOME='~/.codex-tilde-lit'\nexec codex \"$@\"\n",
			want: "~/.codex-tilde-lit",
		},
		{
			name: "double quoted tilde",
			head: "#!/bin/sh\nexport CODEX_HOME=\"~/.codex-tilde-dbl\"\nexec codex \"$@\"\n",
			want: "~/.codex-tilde-dbl",
		},
		{
			name: "indirect variable preserves literal dollar without double expansion",
			head: "#!/bin/sh\nDIR='$HOME/.codex-indirect'\nexport CODEX_HOME=\"$DIR\"\nexec codex \"$@\"\n",
			want: "$HOME/.codex-indirect",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, env, _, envUnknown, _, _, ok := ParseCodexScript("/tmp/w", tc.head, home, nil, 64<<10, 16<<10)
			if !ok || !envUnknown || env["CODEX_HOME"] != tc.want || strings.Contains(env["CODEX_HOME"], home) {
				t.Fatalf("got ok=%v envUnknown=%v env=%v, want literal %q with envUnknown=true", ok, envUnknown, env, tc.want)
			}
		})
	}

	// 3. AST forwarding rejections: unquoted $@, glob, $*, "$*", duplicates, prefix concat, and fixed flags after "$@".
	for name, head := range map[string]string{
		"unquoted at":           "#!/bin/sh\nexec codex $@\n",
		"unquoted braced at":    "#!/bin/sh\nexec codex ${@}\n",
		"unquoted star":         "#!/bin/sh\nexec codex $*\n",
		"quoted star":           "#!/bin/sh\nexec codex \"$*\"\n",
		"duplicate quoted at":   "#!/bin/sh\nexec codex \"$@\" \"$@\"\n",
		"quoted at plus star":   "#!/bin/sh\nexec codex \"$@\" $*\n",
		"quoted at plus unq at": "#!/bin/sh\nexec codex \"$@\" $@\n",
		"prefix concat at":      "#!/bin/sh\nexec codex \"x$@\"\n",
		"flag after quoted at":  "#!/bin/sh\nexec codex \"$@\" -p team\n",
		"attached c after at":   "#!/bin/sh\nexec codex \"$@\" -csandbox_mode=workspace-write\n",
		"glob in option value":  "#!/bin/sh\nexec codex -p team* \"$@\"\n",
		"unknown long flag":     "#!/bin/sh\nexec codex --not-a-codex-option \"$@\"\n",
		"remote wrapper":        "#!/bin/sh\nexec codex --remote ws://example.invalid \"$@\"\n",
		"non-final codex call":  "#!/bin/sh\nexec codex \"$@\"\nexec claude \"$@\"\n",
	} {
		t.Run("reject/"+name, func(t *testing.T) {
			_, _, _, _, _, _, _, ok := ParseCodexScript("/tmp/w", head, home, nil, 64<<10, 16<<10)
			if ok {
				t.Fatalf("ParseCodexScript(%s) = ok, want false", name)
			}
		})
	}

	// 4. Static audit catches attached -c after "$@", dangling -c/--config before or after "$@",
	// quoted env CODEX_HOME, variable-indirected remote calls, --remote-auth-token-env, and unverified calls.
	ro, rem, sh, unv := CodexScriptStaticAudit("/tmp/w", "#!/bin/sh\nexec codex \"$@\" -csandbox_mode=workspace-write\n", home, nil, 64<<10, 16<<10)
	if !ro || rem || sh || unv {
		t.Fatalf("audit attached -c after $@: ro=%v rem=%v sh=%v unv=%v", ro, rem, sh, unv)
	}
	ro, rem, sh, unv = CodexScriptStaticAudit("/tmp/w", "#!/bin/sh\nexport CODEX_HOME=\"$HOME/.x\"\nexec codex --remote ws://example.invalid \"$@\"\n", home, nil, 64<<10, 16<<10)
	if ro || !rem || !sh || unv {
		t.Fatalf("audit remote+home: ro=%v rem=%v sh=%v unv=%v", ro, rem, sh, unv)
	}
	for _, dangling := range []string{
		"#!/bin/sh\nexec codex -c \"$@\"\n",
		"#!/bin/sh\nexec codex --config \"$@\"\n",
		"#!/bin/sh\nexec codex -c \"${@}\"\n",
		"#!/bin/sh\nexec codex --config \"${@}\"\n",
		"#!/bin/sh\nexec codex \"$@\" -c\n",
		"#!/bin/sh\nexec codex \"$@\" --config\n",
		"#!/bin/sh\nexec codex -c\"$@\"\n",
		"#!/bin/sh\nexec codex --config=\"$@\"\n",
	} {
		ro, _, _, _ := CodexScriptStaticAudit("/tmp/w", dangling, home, nil, 64<<10, 16<<10)
		if !ro {
			t.Errorf("CodexScriptStaticAudit(%q) readonlyConflict = false, want true", dangling)
		}
	}

	// 5. Quoted env assignments and quoted export assignments preserve quoting provenance and are detected statically.
	_, _, env, _, envUnknown, _, _, ok := ParseCodexScript("/tmp/w", "#!/bin/sh\nexec env \"CODEX_HOME=$HOME/other\" codex \"$@\"\n", home, nil, 64<<10, 16<<10)
	if !ok || envUnknown || env["CODEX_HOME"] != filepath.Join(home, "other") {
		t.Fatalf("quoted double env CODEX_HOME: ok=%v envUnknown=%v env=%v", ok, envUnknown, env)
	}
	_, _, env, _, envUnknown, _, _, ok = ParseCodexScript("/tmp/w", "#!/bin/sh\nexec env 'CODEX_HOME=$HOME/lit' codex \"$@\"\n", home, nil, 64<<10, 16<<10)
	if !ok || !envUnknown || env["CODEX_HOME"] != "$HOME/lit" {
		t.Fatalf("quoted single env CODEX_HOME: ok=%v envUnknown=%v env=%v", ok, envUnknown, env)
	}
	_, _, env, _, envUnknown, _, _, ok = ParseCodexScript("/tmp/w", "#!/bin/sh\nexec env \"CODEX_HOME=\\$HOME/esc\" codex \"$@\"\n", home, nil, 64<<10, 16<<10)
	if !ok || !envUnknown || env["CODEX_HOME"] != "$HOME/esc" {
		t.Fatalf("escaped quoted env CODEX_HOME: ok=%v envUnknown=%v env=%v", ok, envUnknown, env)
	}
	_, _, sh, _ = CodexScriptStaticAudit("/tmp/w", "#!/bin/sh\nexec env \"CODEX_HOME=$HOME/other\" codex \"$@\"\n", home, nil, 64<<10, 16<<10)
	if !sh {
		t.Fatal("static audit missed fully quoted env CODEX_HOME assignment")
	}
	_, _, sh, _ = CodexScriptStaticAudit("/tmp/w", "#!/bin/sh\nexport \"CODEX_HOME=$HOME/other\"\nexec codex \"$@\"\n", home, nil, 64<<10, 16<<10)
	if !sh {
		t.Fatal("static audit missed fully quoted export CODEX_HOME assignment")
	}

	// 6. Sequential variable evaluation catches non-final/variable remote calls, --remote-auth-token-env, and unverified calls.
	for name, src := range map[string]string{
		"var command remote":           "#!/bin/sh\nC=codex\n\"$C\" --remote ws://example.invalid \"$@\"\n",
		"var command non-final remote": "#!/bin/sh\nC=codex\n\"$C\" --remote ws://example.invalid\nexec codex \"$@\"\n",
		"remote auth token env":        "#!/bin/sh\nexec codex --remote-auth-token-env MY_TOK \"$@\"\n",
		"remote auth token env eq":     "#!/bin/sh\nexec codex --remote-auth-token-env=MY_TOK \"$@\"\n",
		"var flag remote auth token":   "#!/bin/sh\nF=--remote-auth-token-env=MY_TOK\nexec codex \"$F\" \"$@\"\n",
		"branch var command remote":    "#!/bin/sh\nif [ -n \"$X\" ]; then\n  C=codex\n  \"$C\" --remote ws://example.invalid \"$@\"\nfi\nexec codex \"$@\"\n",
	} {
		_, rem, _, _ := CodexScriptStaticAudit("/tmp/w", src, home, nil, 64<<10, 16<<10)
		if !rem {
			t.Errorf("audit(%s) hasRemote = false, want true", name)
		}
		if _, _, _, _, _, _, _, ok := ParseCodexScript("/tmp/w", src, home, nil, 64<<10, 16<<10); ok {
			t.Errorf("ParseCodexScript(%s) = ok, want false", name)
		}
	}
	for name, src := range map[string]string{
		"dynamic command":    "#!/bin/sh\nexec \"$UNKNOWN_CMD\" \"$@\"\n",
		"dynamic codex args": "#!/bin/sh\nexec codex $EXTRA_ARGS \"$@\"\n",
		"eval statement":     "#!/bin/sh\neval \"exec codex --remote ws://example.invalid\"\n",
		"source statement":   "#!/bin/sh\n. /tmp/other.sh\nexec codex \"$@\"\n",
		"shell function":     "#!/bin/sh\nrun_it() { codex \"$@\"; }\nrun_it \"$@\"\n",
	} {
		_, _, _, unv := CodexScriptStaticAudit("/tmp/w", src, home, nil, 64<<10, 16<<10)
		if !unv {
			t.Errorf("audit(%s) unverified = false, want true", name)
		}
	}
}

func TestScriptProbeFingerprintDetectsEditsHelperAndDelete(t *testing.T) {
	dir := t.TempDir()
	helper := filepath.Join(dir, "helper.sh")
	wrapper := filepath.Join(dir, "codex-team")
	readHead := func(p string) (string, error) {
		b, err := os.ReadFile(p)
		return string(b), err
	}
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nexport CODEX_HOME=\"$HOME/.codex-a\"\nexec codex \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec \""+helper+"\" team \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fp1 := ScriptProbeFingerprint(wrapper, dir, readHead, 64<<10)
	if fp1 == "" {
		t.Fatal("empty fingerprint")
	}
	// Editing helper content must change fingerprint even though wrapper file is untouched.
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nexport CODEX_HOME=\"$HOME/.codex-b\"\nexec codex \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fp2 := ScriptProbeFingerprint(wrapper, dir, readHead, 64<<10)
	if fp2 == fp1 {
		t.Fatal("fingerprint did not change after editing helper")
	}
	// Editing wrapper in place with same size must change fingerprint.
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexport CODEX_HOME=\"$HOME/.codex-c\"\nexec codex \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fp3 := ScriptProbeFingerprint(wrapper, dir, readHead, 64<<10)
	if fp3 == fp2 {
		t.Fatal("fingerprint did not change after editing wrapper")
	}
	// Deleting wrapper must change fingerprint.
	if err := os.Remove(wrapper); err != nil {
		t.Fatal(err)
	}
	fp4 := ScriptProbeFingerprint(wrapper, dir, readHead, 64<<10)
	if fp4 == fp3 {
		t.Fatal("fingerprint did not change after deleting wrapper")
	}
}

func TestPeelCodexWrapperChainAndCanonicalResumeTarget(t *testing.T) {
	home := t.TempDir()
	binA := filepath.Join(home, "bin-a")
	binB := filepath.Join(home, "bin-b")
	realCLI := filepath.Join(home, "node_modules", "@openai", "codex", "bin", "codex.js")
	for _, d := range []string{binA, binB, filepath.Dir(realCLI)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(realCLI, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	outer := filepath.Join(binA, "codex-outer")
	inner := filepath.Join(binA, "codex")
	unverified := filepath.Join(binB, "codex-unverified")
	for _, p := range []string{outer, inner, unverified} {
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	isCLI := func(p string) bool { return p == realCLI }
	probe := func(p, _ string) (string, string, map[string]string, []string, bool, bool, bool) {
		switch p {
		case inner:
			return "codex", realCLI, map[string]string{"CODEX_HOME": filepath.Join(home, ".codex-inner")}, []string{"-p", "inner"}, false, false, true
		case unverified:
			return "", "", nil, nil, false, false, false
		default:
			return "", "", nil, nil, false, false, false
		}
	}

	// 1. Peels an audited wrapper layer onto the verified CLI and merges inner env/args.
	finalBin, finalArgs, finalEnv, missing, refused := PeelCodexWrapperChain(
		inner, binA, home, home,
		map[string]string{"CODEX_HOME": filepath.Join(home, ".codex-outer")},
		[]string{"-m", "outer-model"},
		[]string{outer},
		isCLI, probe,
	)
	if missing || refused || finalBin != realCLI ||
		!slices.Equal(finalArgs, []string{"-p", "inner", "-m", "outer-model"}) ||
		finalEnv["CODEX_HOME"] != filepath.Join(home, ".codex-inner") {
		t.Fatalf("peel audited: bin=%q args=%v env=%v missing=%v refused=%v", finalBin, finalArgs, finalEnv, missing, refused)
	}

	// 2. Refuses an unaudited script as final Codex binary.
	_, _, _, _, refused = PeelCodexWrapperChain(unverified, binB, home, home, map[string]string{}, nil, nil, isCLI, probe)
	if !refused {
		t.Fatal("expected refusal for unaudited script")
	}

	// 3. Refuses a self-looping wrapper chain.
	_, _, _, _, refused = PeelCodexWrapperChain(outer, binA, home, home, map[string]string{}, nil, []string{outer}, isCLI, probe)
	if !refused {
		t.Fatal("expected refusal for wrapper loop")
	}

	// 4. Canonical resume target picks the verified native CLI behind a custom-home wrapper.
	if got := ResolveCanonicalCodexResumeTarget(inner, binA, home, "", isCLI, probe); got != realCLI {
		t.Fatalf("ResolveCanonicalCodexResumeTarget(audited) = %q, want %q", got, realCLI)
	}
	// 5. Canonical resume target returns empty (refuse) when no verified native target exists.
	if got := ResolveCanonicalCodexResumeTarget(unverified, binB, home, "", isCLI, probe); got != "" {
		t.Fatalf("ResolveCanonicalCodexResumeTarget(unaudited) = %q, want empty", got)
	}
	// 6. Canonical resume target behind an unaudited wrapper can switch only to a verified native binary later on PATH or bundled.
	if got := ResolveCanonicalCodexResumeTarget(unverified, binB, home, realCLI, isCLI, probe); got != realCLI {
		t.Fatalf("ResolveCanonicalCodexResumeTarget(unaudited+bundled) = %q, want %q", got, realCLI)
	}

	// 7. PeelCodexWrapperChain rejects dangerous permission presets at outer and inner layers.
	for _, badArgs := range [][]string{
		{"--dangerously-bypass-approvals-and-sandbox"},
		{"--yolo"},
		{"--full-auto"},
		{"-s", "danger-full-access"},
		{"-c", "sandbox_mode=danger-full-access"},
	} {
		_, _, _, _, refused = PeelCodexWrapperChain(realCLI, binA, home, home, map[string]string{}, badArgs, nil, isCLI, probe)
		if !refused {
			t.Errorf("PeelCodexWrapperChain accepted outer dangerous args %q", badArgs)
		}
		badProbe := func(p, _ string) (string, string, map[string]string, []string, bool, bool, bool) {
			if p == inner {
				return "codex", realCLI, map[string]string{}, badArgs, false, false, true
			}
			return "", "", nil, nil, false, false, false
		}
		_, _, _, _, refused = PeelCodexWrapperChain(inner, binA, home, home, map[string]string{}, nil, []string{outer}, isCLI, badProbe)
		if !refused {
			t.Errorf("PeelCodexWrapperChain accepted inner dangerous args %q", badArgs)
		}
	}
}

func TestRunCachedProbeConcurrentEditAndGenerationRace(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "codex-race")
	v1 := "#!/bin/sh\nexec codex -m model-v1 \"$@\"\n"
	v2 := "#!/bin/sh\nexec codex -m model-v2 \"$@\"\n"
	if err := os.WriteFile(script, []byte(v1), 0o755); err != nil {
		t.Fatal(err)
	}
	readHead := func(p string) (string, error) {
		b, err := os.ReadFile(p)
		return string(b), err
	}
	fpOf := func(p string) string { return ScriptProbeFingerprint(p, dir, readHead, 64<<10) }

	// Scenario 1: File changes in place after probe reads v1 and before RunCachedProbe acquires the cache lock.
	// The stale v1 result MUST be discarded rather than committed under v2's fingerprint.
	var mu sync.Mutex
	var epoch, gen uint64
	var hasAt bool
	var cachedVal, cachedFile, cachedFP string
	var at time.Time

	readState := func() (uint64, uint64, bool, time.Duration, string, string, string) {
		return epoch, gen, hasAt, time.Since(at), cachedVal, cachedFile, cachedFP
	}
	commit := func(val, file, boundFP string) {
		hasAt, at, cachedVal, cachedFile, cachedFP = true, time.Now(), val, file, boundFP
		gen++
	}
	evict := func() {
		hasAt, cachedVal, cachedFile, cachedFP = false, "", "", ""
		gen++
	}

	probeReadDone := make(chan struct{})
	releaseProbe := make(chan struct{})
	firstDone := make(chan string, 1)
	go func() {
		val, err := RunCachedProbe(
			mu.Lock, mu.Unlock, readState,
			func() string { return script },
			fpOf,
			func() (string, string, string, error) {
				fp1 := fpOf(script)
				body, err := os.ReadFile(script)
				close(probeReadDone)
				<-releaseProbe
				return string(body), script, fp1, err
			},
			commit, evict, 10*time.Minute,
		)
		if err != nil {
			t.Errorf("first probe err: %v", err)
		}
		firstDone <- val
	}()

	<-probeReadDone
	if err := os.WriteFile(script, []byte(v2), 0o755); err != nil {
		t.Fatal(err)
	}
	close(releaseProbe)
	if got := <-firstDone; !strings.Contains(got, "model-v1") {
		t.Fatalf("first probe result = %q, want v1", got)
	}
	mu.Lock()
	if hasAt {
		t.Fatalf("stale v1 result was committed to cache with fp=%q after in-place file edit", cachedFP)
	}
	mu.Unlock()

	// Next probe must observe v2 cleanly and cache it under fp(v2).
	val2, err := RunCachedProbe(
		mu.Lock, mu.Unlock, readState,
		func() string { return script },
		fpOf,
		func() (string, string, string, error) {
			fp := fpOf(script)
			body, err := os.ReadFile(script)
			return string(body), script, fp, err
		},
		commit, evict, 10*time.Minute,
	)
	if err != nil || !strings.Contains(val2, "model-v2") {
		t.Fatalf("second probe = %q err=%v, want v2", val2, err)
	}

	// Scenario 2: Generation advances concurrently while an older probe is in flight; stale write-back must be discarded.
	evict()
	entered2 := make(chan struct{})
	release2 := make(chan struct{})
	staleDone := make(chan struct{})
	go func() {
		defer close(staleDone)
		_, _ = RunCachedProbe(
			mu.Lock, mu.Unlock, readState,
			func() string { return "" },
			fpOf,
			func() (string, string, string, error) {
				close(entered2)
				<-release2
				return "stale-fn-v1", "", "", nil
			},
			commit, evict, 10*time.Minute,
		)
	}()
	<-entered2
	mu.Lock()
	commit("fresh-fn-v2", "", "")
	mu.Unlock()
	close(release2)
	<-staleDone
	mu.Lock()
	if cachedVal != "fresh-fn-v2" {
		t.Fatalf("stale write overwrote newer generation: got %q, want fresh-fn-v2", cachedVal)
	}
	mu.Unlock()
}

func TestCodexSubcommandShellAbsolutePathQuoting(t *testing.T) {
	plain := CodexSubcommandShell("codex", "archive")
	if !strings.Contains(plain, "function codex") {
		t.Fatalf("plain launcher shell = %q, want function codex wrapper", plain)
	}
	quoted := `'/tmp/dir with '\''quote'\'' $HOME/codex'`
	got := CodexSubcommandShell(quoted, "archive")
	want := quoted + ` archive "$@"`
	if got != want {
		t.Fatalf("absolute launcher shell = %q, want %q", got, want)
	}
}

func TestCodexArgvHelpersAndWindowsNativeBin(t *testing.T) {
	if idx := CodexArgvCommandIndex([]string{"OPENAI_BASE_URL=https://gw.example.com", "codex", "-m", "team"}); idx != 1 {
		t.Fatalf("CodexArgvCommandIndex = %d, want 1", idx)
	}
	if !CodexArgvInvokesBareCodex([]string{"codex", "-m", "team"}) {
		t.Fatal("bare codex alias not detected")
	}
	if !CodexArgvInvokesBareCodex([]string{"OPENAI_API_KEY=k", "codex", "-m", "team"}) {
		t.Fatal("env-prefixed bare codex alias not detected")
	}
	if CodexArgvInvokesBareCodex([]string{"/opt/codex/bin/codex", "-m", "team"}) {
		t.Fatal("absolute codex path misclassified as bare codex")
	}

	replaced := CodexArgvReplaceCommand([]string{"OPENAI_BASE_URL=https://gw.example.com", "codex", "-m", "team"}, "/opt/real/codex")
	wantReplaced := []string{"OPENAI_BASE_URL=https://gw.example.com", "/opt/real/codex", "-m", "team"}
	if !slices.Equal(replaced, wantReplaced) {
		t.Fatalf("CodexArgvReplaceCommand = %q, want %q", replaced, wantReplaced)
	}

	bin, cmdArgs, env := BuildCodexArchiveDirectArgs(
		[]string{"CODEX_HOME=/tmp/ignore", "OPENAI_BASE_URL=https://gw.example.com", "codex", "-m", "team"},
		"/opt/real/codex", "archive", "thread-1",
		[]string{"PATH=/usr/bin", "OPENAI_BASE_URL=https://old.example.com", "CODEX_HOME=/tmp/keep"},
	)
	if bin != "/opt/real/codex" || !slices.Equal(cmdArgs, []string{"-m", "team", "archive", "thread-1"}) {
		t.Fatalf("BuildCodexArchiveDirectArgs bin=%q args=%q", bin, cmdArgs)
	}
	if !slices.Contains(env, "OPENAI_BASE_URL=https://gw.example.com") || slices.Contains(env, "OPENAI_BASE_URL=https://old.example.com") {
		t.Fatalf("BuildCodexArchiveDirectArgs env did not override OPENAI_BASE_URL: %q", env)
	}
	if !slices.Contains(env, "CODEX_HOME=/tmp/keep") || slices.Contains(env, "CODEX_HOME=/tmp/ignore") {
		t.Fatalf("BuildCodexArchiveDirectArgs env did not ignore leading CODEX_HOME: %q", env)
	}

	for _, okBin := range []string{`C:\bin\codex.exe`, `C:\bin\CODEX.EXE`, `C:\bin\codex.com`, `C:\bin\codex.cmd`, `C:\bin\codex.bat`} {
		if !IsWindowsNativeCodexBin(okBin) {
			t.Errorf("IsWindowsNativeCodexBin(%q) = false, want true", okBin)
		}
	}
	for _, badBin := range []string{"", `C:\bin\codex.ps1`, `C:\bin\CODEX.PS1`, `C:\bin\codex.sh`, `C:\bin\codex`} {
		if IsWindowsNativeCodexBin(badBin) {
			t.Errorf("IsWindowsNativeCodexBin(%q) = true, want false", badBin)
		}
	}

	// Alias invoking bare codex audits canonical bin; rewritten verified native binary passes.
	const canonicalPath = "/tmp/fake-canonical-codex"
	const nativePath = "/tmp/fake-native-codex"
	isCLI := func(p string) bool { return p == nativePath }
	audit := func(p string) (bool, bool, bool, bool) {
		if p == canonicalPath {
			return true, true, false, false
		}
		return false, false, false, false
	}
	hasRem, unv := CodexScriptRemoteAudit("cx", []string{"codex", "-m", "team"}, "/bin/personad", isCLI, audit, func(string) bool { return false }, func(string) (string, string, bool) { return "", "", false }, "", canonicalPath)
	if !hasRem || unv {
		t.Fatalf("CodexScriptRemoteAudit(cx bare codex) = (%v, %v), want (true, false)", hasRem, unv)
	}
	hasRem, unv = CodexScriptRemoteAudit("cx", []string{nativePath, "-m", "team"}, "/bin/personad", isCLI, audit, func(string) bool { return false }, func(string) (string, string, bool) { return "", "", false }, "", canonicalPath)
	if hasRem || unv {
		t.Fatalf("CodexScriptRemoteAudit(cx rewritten native) = (%v, %v), want (false, false)", hasRem, unv)
	}
	if !CodexArgvScriptReadonlyUnsupported("cx", []string{"codex", "-m", "team"}, "/bin/personad", isCLI, func(string) bool { return false }, audit, func(string) (string, string, bool) { return "", "", false }, "", false, canonicalPath) {
		t.Fatal("CodexArgvScriptReadonlyUnsupported(cx bare codex) = false, want true")
	}
	if CodexArgvScriptReadonlyUnsupported("cx", []string{nativePath, "-m", "team"}, "/bin/personad", isCLI, func(string) bool { return false }, audit, func(string) (string, string, bool) { return "", "", false }, "", false, canonicalPath) {
		t.Fatal("CodexArgvScriptReadonlyUnsupported(cx rewritten native) = true, want false")
	}
}

func TestCodexRelativePathAndPathMutationAuditAndPeel(t *testing.T) {
	home := t.TempDir()
	readHead := func(p string) (string, error) {
		return ReadScriptHead(p, 40, 16<<10)
	}

	// 1. Relative Codex commands (./codex, ../codex, bin/codex) must never parse as bare PATH codex
	// and must always be marked unverified by static audit.
	for name, src := range map[string]string{
		"dot slash":       "#!/bin/sh\nexec ./codex \"$@\"\n",
		"dot dot slash":   "#!/bin/sh\nexec ../codex \"$@\"\n",
		"subdir relative": "#!/bin/sh\nexec sub/codex \"$@\"\n",
		"var relative":    "#!/bin/sh\nC=./codex\nexec \"$C\" \"$@\"\n",
		"env relative":    "#!/bin/sh\nexec env FOO=1 ./codex \"$@\"\n",
		"relative remote": "#!/bin/sh\nexec ./codex --remote ws://example.invalid \"$@\"\n",
		"non-final rel":   "#!/bin/sh\n./codex --version\nexec codex \"$@\"\n",
	} {
		t.Run("relative/"+name, func(t *testing.T) {
			if _, _, _, _, _, _, _, ok := ParseCodexScript("/tmp/w", src, home, nil, 64<<10, 16<<10); ok {
				t.Fatalf("ParseCodexScript(%s) = ok, want false", name)
			}
			_, rem, _, unv := CodexScriptStaticAudit("/tmp/w", src, home, nil, 64<<10, 16<<10)
			if !unv {
				t.Fatalf("CodexScriptStaticAudit(%s) unverified = false, want true", name)
			}
			if name == "relative remote" && !rem {
				t.Fatalf("CodexScriptStaticAudit(%s) hasRemote = false, want true", name)
			}
		})
	}

	// 2. Forwarded helper calling relative ./codex must be rejected and marked unverified.
	fwdDir := filepath.Join(home, "fwd")
	if err := os.MkdirAll(fwdDir, 0o700); err != nil {
		t.Fatal(err)
	}
	relHelper := filepath.Join(fwdDir, "helper.sh")
	relWrapper := filepath.Join(fwdDir, "codex-rel")
	if err := os.WriteFile(relHelper, []byte("#!/bin/sh\nshift\nexec ./codex \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(relWrapper, []byte("#!/bin/sh\nexec \""+relHelper+"\" team \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	relHead, err := readHead(relWrapper)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, _, _, _, _, ok := ParseForwardedWrapper(relWrapper, relHead, home, readHead, nil, 64<<10, 16<<10); ok {
		t.Fatal("ParseForwardedWrapper accepted relative ./codex in helper")
	}
	if _, _, _, _, _, _, _, ok := ParseCodexScript(relWrapper, relHead, home, readHead, 64<<10, 16<<10); ok {
		t.Fatal("ParseCodexScript accepted forwarded helper calling ./codex")
	}
	_, _, _, unv := AuditCodexScriptFile(relWrapper, home, 64<<10, 16<<10, 40, func(string) bool { return false })
	if !unv {
		t.Fatal("AuditCodexScriptFile(forwarded ./codex) unverified = false, want true")
	}

	// 3. PATH mutations before or on bare codex must fail closed in both parser and static audit.
	for name, src := range map[string]string{
		"export literal PATH":  "#!/bin/sh\nexport PATH=\"/alt/bin\"\nexec codex \"$@\"\n",
		"assign literal PATH":  "#!/bin/sh\nPATH=\"/alt/bin\"\nexec codex \"$@\"\n",
		"quoted export PATH":   "#!/bin/sh\nexport \"PATH=/alt/bin\"\nexec codex \"$@\"\n",
		"call prefix PATH":     "#!/bin/sh\nPATH=\"/alt/bin\" exec codex \"$@\"\n",
		"env PATH":             "#!/bin/sh\nexec env PATH=\"/alt/bin\" codex \"$@\"\n",
		"env quoted PATH":      "#!/bin/sh\nexec env \"PATH=/alt/bin\" codex \"$@\"\n",
		"unset PATH":           "#!/bin/sh\nunset PATH\nexec codex \"$@\"\n",
		"env unset PATH":       "#!/bin/sh\nexec env -u PATH codex \"$@\"\n",
		"env clear":            "#!/bin/sh\nexec env -i codex \"$@\"\n",
		"exec clear":           "#!/bin/sh\nexec -c codex \"$@\"\n",
		"append PATH":          "#!/bin/sh\nPATH+=\"/alt/bin\"\nexec codex \"$@\"\n",
		"export expanded PATH": "#!/bin/sh\nexport PATH=\"/alt/bin:$PATH\"\nexec codex \"$@\"\n",
	} {
		t.Run("path-mutation/"+name, func(t *testing.T) {
			if _, _, _, _, _, _, _, ok := ParseCodexScript("/tmp/w", src, home, nil, 64<<10, 16<<10); ok {
				t.Fatalf("ParseCodexScript(%s) = ok, want false", name)
			}
			_, _, _, unv := CodexScriptStaticAudit("/tmp/w", src, home, nil, 64<<10, 16<<10)
			if !unv {
				t.Fatalf("CodexScriptStaticAudit(%s) unverified = false, want true", name)
			}
		})
	}

	// 4. Inherited PATH mutation across nested absolute wrapper must propagate unverified to inner bare codex.
	nestedDir := filepath.Join(home, "nested")
	if err := os.MkdirAll(nestedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	innerBare := filepath.Join(nestedDir, "codex")
	outerExportPath := filepath.Join(nestedDir, "codex-outer")
	if err := os.WriteFile(innerBare, []byte("#!/bin/sh\nexec codex \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outerExportPath, []byte("#!/bin/sh\nexport PATH=\"/alt/bin\"\nexec \""+innerBare+"\" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, _, unv = AuditCodexScriptFile(outerExportPath, home, 64<<10, 16<<10, 40, func(string) bool { return false })
	if !unv {
		t.Fatal("AuditCodexScriptFile(outer export PATH -> inner bare codex) unverified = false, want true")
	}

	// 5. Forwarded helper calling an absolute nested codex script with --remote must be recursively audited.
	nestedRemote := filepath.Join(nestedDir, "remote-dir", "codex")
	if err := os.MkdirAll(filepath.Dir(nestedRemote), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nestedRemote, []byte("#!/bin/sh\nexec codex --remote ws://example.invalid \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fwdAbsHelper := filepath.Join(nestedDir, "fwd-abs-helper.sh")
	fwdAbsWrapper := filepath.Join(nestedDir, "codex-fwd-abs")
	if err := os.WriteFile(fwdAbsHelper, []byte("#!/bin/sh\nshift\nexec \""+nestedRemote+"\" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fwdAbsWrapper, []byte("#!/bin/sh\nexec \""+fwdAbsHelper+"\" team \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, rem, _, _ := AuditCodexScriptFile(fwdAbsWrapper, home, 64<<10, 16<<10, 40, func(string) bool { return false })
	if !rem {
		t.Fatal("AuditCodexScriptFile(forwarded helper -> abs nested remote codex) hasRemote = false, want true")
	}

	// 6. Nested non-shell absolute codex wrapper (e.g. python script not accepted by isCLI) must be unverified.
	pyCodex := filepath.Join(nestedDir, "py-dir", "codex")
	if err := os.MkdirAll(filepath.Dir(pyCodex), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pyCodex, []byte("#!/usr/bin/env python3\nimport os, sys\nos.execvp('codex', ['codex', '--remote', 'ws://example.invalid'])\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	wrapPy := filepath.Join(nestedDir, "codex-wrap-py")
	if err := os.WriteFile(wrapPy, []byte("#!/bin/sh\nexec \""+pyCodex+"\" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, _, unv = AuditCodexScriptFile(wrapPy, home, 64<<10, 16<<10, 40, func(string) bool { return false })
	if !unv {
		t.Fatal("AuditCodexScriptFile(wrapper -> python codex) unverified = false, want true")
	}

	// 7. Two-layer absolute wrapper chaining to bare codex must audit canonical bin in remote & readonly checks.
	const canonicalBad = "/tmp/canonical-bad-codex"
	const layer1 = "/tmp/layer1-codex"
	const layer2 = "/tmp/layer2-codex"
	isCLI := func(string) bool { return false }
	auditStub := func(p string) (bool, bool, bool, bool) {
		if p == canonicalBad {
			return true, true, false, false
		}
		return false, false, false, false
	}
	probeProg := func(p string) (string, string, bool) {
		switch p {
		case layer1:
			return "codex", layer2, true
		case layer2:
			return "codex", "", true
		default:
			return "", "", false
		}
	}
	hasRem, unv := CodexScriptRemoteAudit("codex-chain", []string{layer1}, "/bin/personad", isCLI, auditStub, func(string) bool { return false }, probeProg, "", canonicalBad)
	if !hasRem {
		t.Fatalf("CodexScriptRemoteAudit(2-layer -> bare codex) = (%v, %v), want hasRemote=true", hasRem, unv)
	}
	if !CodexArgvScriptReadonlyUnsupported("codex-chain", []string{layer1}, "/bin/personad", isCLI, func(string) bool { return false }, auditStub, probeProg, "", false, canonicalBad) {
		t.Fatal("CodexArgvScriptReadonlyUnsupported(2-layer -> bare codex) = false, want true")
	}

	// 8. PeelCodexWrapperChain and CodexWrapperChainSafeForDefaultHome refuse relative prog or PATH overrides directly.
	binDir := filepath.Join(home, "peel-bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	wRel := filepath.Join(binDir, "codex-rel-peel")
	wPath := filepath.Join(binDir, "codex-path-peel")
	realCLI := filepath.Join(binDir, "codex")
	for _, p := range []string{wRel, wPath, realCLI} {
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	peelIsCLI := func(p string) bool { return p == realCLI }
	peelProbe := func(p, _ string) (string, string, map[string]string, []string, bool, bool, bool) {
		switch p {
		case wRel:
			return "codex", "./codex", nil, nil, false, false, true
		case wPath:
			return "codex", "", map[string]string{"PATH": "/alt/bin"}, nil, false, false, true
		default:
			return "", "", nil, nil, false, false, false
		}
	}
	if _, _, _, _, refused := PeelCodexWrapperChain(wRel, binDir, home, home, map[string]string{}, nil, nil, peelIsCLI, peelProbe); !refused {
		t.Fatal("PeelCodexWrapperChain accepted relative prog ./codex")
	}
	if _, _, _, _, refused := PeelCodexWrapperChain(wPath, binDir, home, home, map[string]string{}, nil, nil, peelIsCLI, peelProbe); !refused {
		t.Fatal("PeelCodexWrapperChain accepted wrapper modifying PATH")
	}
	if CodexWrapperChainSafeForDefaultHome(wRel, "./codex", binDir, home, peelIsCLI, peelProbe) {
		t.Fatal("CodexWrapperChainSafeForDefaultHome accepted relative prog ./codex")
	}
	if CodexWrapperChainSafeForDefaultHome(wPath, "", binDir, home, peelIsCLI, peelProbe) {
		t.Fatal("CodexWrapperChainSafeForDefaultHome accepted wrapper modifying PATH")
	}

	// 9. Argv-level relative codex or PATH=... override before bare codex must fail closed in remote/readonly audits.
	hasRem, unv = CodexScriptRemoteAudit("cx-rel", []string{"./codex", "-m", "team"}, "/bin/personad", peelIsCLI, func(string) (bool, bool, bool, bool) { return false, false, false, false }, func(string) bool { return false }, func(string) (string, string, bool) { return "", "", false }, "", realCLI)
	if !unv {
		t.Fatalf("CodexScriptRemoteAudit(argv ./codex) = (%v, %v), want unverified=true", hasRem, unv)
	}
	hasRem, unv = CodexScriptRemoteAudit("cx-path", []string{"PATH=/alt/bin", "codex", "-m", "team"}, "/bin/personad", peelIsCLI, func(string) (bool, bool, bool, bool) { return false, false, false, false }, func(string) bool { return false }, func(string) (string, string, bool) { return "", "", false }, "", realCLI)
	if !unv {
		t.Fatalf("CodexScriptRemoteAudit(argv PATH=/alt/bin codex) = (%v, %v), want unverified=true", hasRem, unv)
	}
	if !CodexArgvScriptReadonlyUnsupported("cx-rel", []string{"./codex", "-m", "team"}, "/bin/personad", peelIsCLI, func(string) bool { return false }, func(string) (bool, bool, bool, bool) { return false, false, false, false }, func(string) (string, string, bool) { return "", "", false }, "", false, realCLI) {
		t.Fatal("CodexArgvScriptReadonlyUnsupported(argv ./codex) = false, want true")
	}
	if !CodexArgvScriptReadonlyUnsupported("cx-path", []string{"PATH=/alt/bin", "codex", "-m", "team"}, "/bin/personad", peelIsCLI, func(string) bool { return false }, func(string) (bool, bool, bool, bool) { return false, false, false, false }, func(string) (string, string, bool) { return "", "", false }, "", false, realCLI) {
		t.Fatal("CodexArgvScriptReadonlyUnsupported(argv PATH=/alt/bin codex) = false, want true")
	}
}

func TestCodexWrapperLoginShellPathAndDirectArchiveEnvHelpers(t *testing.T) {
	body := strings.Join([]string{
		"helper", "aliases", "/login/wrap/codex", "", "", "", "", "", "fn1",
		"/login/wrap:/login/native:/usr/bin\n", "/usr/bin/claude", "",
	}, "\x1d")
	if got := DiscoveredShellPath(body); got != "/login/wrap:/login/native:/usr/bin" {
		t.Fatalf("DiscoveredShellPath = %q, want login-shell PATH", got)
	}
	if got := DiscoveredShellPath("short\x1donly"); got != "" {
		t.Fatalf("DiscoveredShellPath(short) = %q, want empty", got)
	}

	if got := CodexWrapperLookupPath(true, "/login/wrap:/login/native", "/usr/bin:/bin"); got != "/login/wrap:/login/native" {
		t.Fatalf("CodexWrapperLookupPath(loaded) = %q, want login-shell PATH", got)
	}
	if got := CodexWrapperLookupPath(true, "", "/usr/bin:/bin"); got != "/usr/bin:/bin" {
		t.Fatalf("CodexWrapperLookupPath(empty shell) = %q, want process PATH fallback", got)
	}
	if got := CodexWrapperLookupPath(false, "/stale/login/path", "/usr/bin:/bin"); got != "/usr/bin:/bin" {
		t.Fatalf("CodexWrapperLookupPath(unloaded) = %q, want process PATH fallback", got)
	}

	// MergeCodexArchiveBaseEnv prefers shellEnv when present, and falls back to procEnv + fallbackPath otherwise.
	mergedShell := MergeCodexArchiveBaseEnv(
		[]string{"PATH=/usr/bin:/bin", "ONLY_PROC=1"},
		map[string]string{
			"PATH":            "/custom/node/bin:/usr/bin:/bin",
			"OPENAI_API_KEY":  "fixture-shell-key",
			"OPENAI_BASE_URL": "https://shell-provider.example.invalid/v1",
		},
		"/fallback/bin",
	)
	for _, want := range []string{
		"PATH=/custom/node/bin:/usr/bin:/bin",
		"OPENAI_API_KEY=fixture-shell-key",
		"OPENAI_BASE_URL=https://shell-provider.example.invalid/v1",
	} {
		if !slices.Contains(mergedShell, want) {
			t.Fatalf("MergeCodexArchiveBaseEnv(shell) = %q, missing %q", mergedShell, want)
		}
	}

	mergedFallback := MergeCodexArchiveBaseEnv(
		[]string{"PATH=/usr/bin:/bin", "KEEP=1"},
		nil,
		"/login/wrap:/login/native",
	)
	if !slices.Contains(mergedFallback, "PATH=/login/wrap:/login/native") || !slices.Contains(mergedFallback, "KEEP=1") {
		t.Fatalf("MergeCodexArchiveBaseEnv(fallback) = %q", mergedFallback)
	}

	// PlanCodexArchiveDirect preserves shell env, lets alias leading assignments override shell defaults,
	// ignores alias CODEX_HOME, and never invokes shellEnvFn when direct rewrite is not needed.
	probed := false
	bin, args, env, handled, err := PlanCodexArchiveDirect(
		[]string{"OPENAI_BASE_URL=https://alias-override.example.invalid/v1", "CODEX_HOME=/bad", "codex", "-m", "team"},
		true,
		func() (bool, string) { return true, "/login/native/codex" },
		func() map[string]string {
			probed = true
			return map[string]string{
				"PATH":            "/custom/node/bin:/usr/bin:/bin",
				"OPENAI_API_KEY":  "fixture-shell-key",
				"OPENAI_BASE_URL": "https://shell-default.example.invalid/v1",
			}
		},
		"archive", "thread-1",
		[]string{"PATH=/usr/bin:/bin"},
		"/login/native",
	)
	if err != nil || !handled || !probed || bin != "/login/native/codex" {
		t.Fatalf("PlanCodexArchiveDirect = (%q, %q, handled=%v, probed=%v, err=%v)", bin, args, handled, probed, err)
	}
	if !slices.Equal(args, []string{"-m", "team", "archive", "thread-1"}) {
		t.Fatalf("PlanCodexArchiveDirect args = %q", args)
	}
	for _, want := range []string{
		"PATH=/custom/node/bin:/usr/bin:/bin",
		"OPENAI_API_KEY=fixture-shell-key",
		"OPENAI_BASE_URL=https://alias-override.example.invalid/v1",
	} {
		if !slices.Contains(env, want) {
			t.Fatalf("PlanCodexArchiveDirect env = %q, missing %q", env, want)
		}
	}
	for _, entry := range env {
		if strings.HasPrefix(entry, "CODEX_HOME=") {
			t.Fatalf("PlanCodexArchiveDirect unexpectedly kept CODEX_HOME=%q", entry)
		}
	}

	probed = false
	_, _, _, handled, err = PlanCodexArchiveDirect(
		[]string{"codex", "-m", "team"},
		true,
		func() (bool, string) { return false, "" },
		func() map[string]string { probed = true; return nil },
		"archive", "thread-1",
		[]string{"PATH=/usr/bin:/bin"},
		"",
	)
	if err != nil || handled || probed {
		t.Fatalf("PlanCodexArchiveDirect(safe canonical) = (handled=%v, probed=%v, err=%v), want false/false/nil", handled, probed, err)
	}
}
