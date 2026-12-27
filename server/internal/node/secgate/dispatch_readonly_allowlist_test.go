package secgate

import (
	"strings"
	"testing"
)

func TestMatchDispatchReadonlyPrefix(t *testing.T) {
	prefixes := [][]string{{"demo-cli", "catalog", "list"}, {"opsctl"}, {"demo-cli", "show", ".env"}, {"demo-cli", "dump", "--write"}}
	for _, tc := range []struct {
		line    string
		matched bool
		allowed bool
	}{
		{"demo-cli catalog list", true, true},
		{"demo-cli catalog list --filter=ready", true, true},
		{"opsctl", true, true},
		{"opsctl describe", true, true},
		{"demo-cli catalog", false, false},
		{"demo-cli catalogue list", false, false},
		{"demo-cli catalog list-all", false, false},
		{"Demo-cli catalog list", false, false},
		{"./demo-cli catalog list", false, false},
		{"demo-cli show .env", true, false},
		{"demo-cli dump --write", true, false},
	} {
		t.Run(tc.line, func(t *testing.T) {
			words := strings.Fields(tc.line)
			if matched, allowed := MatchDispatchReadonlyPrefix(prefixes, words[0], words[1:]); matched != tc.matched || allowed != tc.allowed {
				t.Errorf("matched=%v allowed=%v, want %v %v", matched, allowed, tc.matched, tc.allowed)
			}
		})
	}
	if matched, allowed := MatchDispatchReadonlyPrefix(nil, "demo-cli", []string{"catalog", "list"}); matched || allowed {
		t.Fatal("empty allowlist matched a command")
	}
}

func TestMatchDispatchReadonlyPrefixChecksArguments(t *testing.T) {
	prefixes := [][]string{{"demo-cli", "list"}}
	for _, tc := range []struct {
		args    string
		allowed bool
	}{
		{"-o json", true}, {"-o yaml", true}, {"-o table", true}, {"-o wide", true}, {"-o text", true},
		{"--output json", true}, {"--output=yaml", true}, {"-o=table", true}, {"-owide", true}, {"-votext", true},
		{"--format json --filter=ready", true}, {"--config=config/public.json", true},
		{"-o", false}, {"-o result.json", false}, {"-o result", false}, {"-o./result", false},
		{"--output=results/out", false}, {"--output ./out", false}, {"--output=", false}, {"--output=jso", false},
		{"-i", false}, {"-i.bak", false}, {"-vi", false}, {"--in-place=false", false},
		{"--write", false}, {"--out=report", false}, {"--output-file out", false}, {"--output-f=out", false},
		{"--out-file=out", false}, {"--output-path out", false}, {"-Oout", false}, {"-vO out", false},
		{".ssh/config", false}, {"--file=.aws/credentials", false}, {".persona/data", false},
		{"--config=hub.json", false}, {".lark-cli/profile", false}, {"id_rsa", false}, {"id_ed25519", false},
		{"/proc/1/environ", false}, {"file:///proc/1/environ", false}, {"--file=%2Eenv", false}, {"--file=work/.ENV.local", false},
		{"file://localhost/proc/1/environ", false}, {"-f.ssh/keys", false}, {".envrc", false},
		{"--config=private/*.json", false},
	} {
		t.Run(tc.args, func(t *testing.T) {
			args := append([]string{"list"}, strings.Fields(tc.args)...)
			if matched, allowed := MatchDispatchReadonlyPrefix(prefixes, "demo-cli", args); !matched || allowed != tc.allowed {
				t.Errorf("matched=%v allowed=%v, want true %v", matched, allowed, tc.allowed)
			}
		})
	}
}
