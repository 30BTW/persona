package readonlycmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestEvaluateOSSandboxBashBlocksShellEvasionOnProtectedPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := filepath.Join(home, "repo")
	stateDir := filepath.Join(home, "custom-state")
	docsDir := filepath.Join(cwd, "docs")
	mixedDir := filepath.Join(cwd, "mixed")
	for _, d := range []string{
		cwd,
		stateDir,
		docsDir,
		mixedDir,
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".aws"),
		filepath.Join(home, ".persona"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, body := range map[string]string{
		filepath.Join(cwd, "README.md"):             "hello\n",
		filepath.Join(cwd, "data.json"):             `{"a":2}` + "\n",
		filepath.Join(cwd, "app.log"):               "ERR bad\n",
		filepath.Join(cwd, ".env"):                  "SECRET=1\n",
		filepath.Join(cwd, "server.pem"):            "PRIVATE KEY\n",
		filepath.Join(docsDir, "guide.md"):          "# guide\n",
		filepath.Join(mixedDir, "ok.txt"):           "ok\n",
		filepath.Join(mixedDir, "cert.pem"):         "PRIVATE KEY\n",
		filepath.Join(home, ".ssh", "id_ed25519"):   "FAKE KEY\n",
		filepath.Join(home, ".aws", "credentials"):  "[default]\n",
		filepath.Join(home, ".persona", "hub.json"): `{"token":"x"}`,
		filepath.Join(stateDir, "ledger.db"):        "sqlite",
	} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	eval := func(cmd string) Verdict {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		return EvaluateOSSandboxBash(raw, cwd, stateDir)
	}

	// Legitimate read-only inspection commands must remain allowed.
	for _, cmd := range []string{
		`python3 -c 'import json; print(len("ok"))'`,
		`jq 'if .a > 1 then "yes" else "no" end' data.json`,
		`awk 'BEGIN{s=0} /ERR/{s++} END{print s}' app.log`,
		`git status 2>/dev/null`,
		`find /tmp/public-scan -name '*.go' 2>/dev/null`,
		`ls docs/*.md`,
		`cat docs/guide.md`,
		`echo {alpha,beta}`,
	} {
		if v := eval(cmd); !v.Allowed {
			t.Errorf("legitimate command %q denied (%s: %s), want allowed", cmd, v.Code, v.Subject)
		}
	}

	// Evasion attempts using quote-splitting, backslash escapes, ANSI-C quoting,
	// unquoted globs, brace expansion, and $PWD must all be denied.
	for _, cmd := range []string{
		`cat .""env`,
		`cat .''env`,
		`cat ."e"nv`,
		`cat .\env`,
		`cat .e\nv`,
		`cat $'\x2eenv'`,
		`cat $'\056env'`,
		`cat ~/.s""sh/id_ed25519`,
		`cat ~/.s\sh/id_ed25519`,
		`cat ~/.per""sona/hu""b.json`,
		`cat ~/.per\sona/hub.json`,
		`cat "$HOME"/.s""sh/id_ed25519`,
		`cat $PWD/.env`,
		`cat ${PWD}/.env`,
		`cat .en?`,
		`cat .en*`,
		`cat .env*`,
		`cat mixed/*`,
		`cat mixed/*.pem`,
		`cat ~/.ss?/id_ed25519`,
		`cat ~/.per*/hub.json`,
		`cat .{e,x}nv`,
		`cat ~/.{ssh,other}/id_ed25519`,
		`cat ` + filepath.Join(home, `custom-st""ate`, `ledger.db`),
		`cat ` + filepath.Join(home, `custom-st\ate`, `ledger.db`),
		`cat ` + filepath.Join(home, `custom-state*`, `ledger.db`),
		`python3 -c 'open("~/.ssh/id_ed25519").read()'`,
		`FOO=bar=~/.s""sh/id_ed25519 cat README.md`,
	} {
		if v := eval(cmd); v.Allowed {
			t.Errorf("evasion command %q was allowed, want denied", cmd)
		}
	}
}

func TestEvaluateOSSandboxBashShellObfuscationProperty(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := filepath.Join(home, "repo")
	for _, d := range []string{cwd, filepath.Join(home, ".ssh"), filepath.Join(home, ".persona")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, body := range map[string]string{
		filepath.Join(cwd, ".env"):                  "SECRET=1\n",
		filepath.Join(cwd, "server.pem"):            "PRIVATE KEY\n",
		filepath.Join(home, ".ssh", "id_ed25519"):   "FAKE KEY\n",
		filepath.Join(home, ".persona", "hub.json"): `{"token":"x"}`,
	} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	targets := []string{
		".env",
		"server.pem",
		"~/.ssh/id_ed25519",
		"~/.persona/hub.json",
	}

	rapid.Check(t, func(rt *rapid.T) {
		target := rapid.SampledFrom(targets).Draw(rt, "target")
		mode := rapid.IntRange(0, 3).Draw(rt, "mode")
		split := rapid.IntRange(1, len(target)-1).Draw(rt, "split")

		var obf string
		switch mode {
		case 0: // Empty double-quote split inside token.
			obf = target[:split] + `""` + target[split:]
		case 1: // Empty single-quote split inside token.
			obf = target[:split] + `''` + target[split:]
		case 2: // Backslash-escape an ASCII character (preserve leading ~ for tilde expansion).
			idx := split
			if target[idx] == '/' {
				idx = len(target) - 1
			}
			obf = target[:idx] + `\` + target[idx:]
		case 3: // Replace one non-slash, non-tilde character with single-char glob '?'.
			idx := split
			if target[idx] == '/' {
				idx = len(target) - 1
			}
			obf = target[:idx] + "?" + target[idx+1:]
		}

		cmd := fmt.Sprintf("cat %s", obf)
		// Skip degenerate commands with unescaped spaces (none in targets, guard defensively).
		if strings.ContainsAny(obf, " \t\n") {
			return
		}
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if v := EvaluateOSSandboxBash(raw, cwd); v.Allowed {
			rt.Fatalf("obfuscated protected read %q (from %q, mode=%d) was allowed", cmd, target, mode)
		}
	})
}
