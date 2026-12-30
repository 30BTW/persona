package modelswitch

import (
	"testing"
)

// One rule for a line, the hub's (checkEnv) and the apps' too: "export" and any space after it, a byte-order mark,
// quotes, and a comment after an unquoted value.
func TestLauncherEnvLines(t *testing.T) {
	for line, want := range map[string][3]string{
		"export\tFOO=1":            {"FOO", "1", "ok"},
		"\uFEFFFOO=1":              {"FOO", "1", "ok"},
		"HTTP_PROXY= # off":        {"HTTP_PROXY", "", "ok"},
		`A="x # y" # z`:            {"A", "x # y", "ok"},
		"A='it''s'":                {"A", "it", "ok"},
		"B=p#q":                    {"B", "p#q", "ok"},
		"  # a note":               {"", "", "ok"},
		"export =1":                {"", "", "bad"},
		"1A=x":                     {"", "", "bad"},
		"no assignment":            {"", "", "bad"},
		"export FOO_BAR=a b":       {"FOO_BAR", "a b", "ok"},
		"exportFOO=1":              {"exportFOO", "1", "ok"},
		"FOO = spaced  ":           {"FOO", "spaced", "ok"},
		"PATH_LIKE=$HOME/bin:/usr": {"PATH_LIKE", "$HOME/bin:/usr", "ok"},
	} {
		k, v, ok := envLine(line)
		if got := [3]string{k, v, map[bool]string{true: "ok", false: "bad"}[ok]}; got != want {
			t.Errorf("%q: %q, want %q", line, got, want)
		}
	}
}

// The hub writes an imported alias's other variables as env lines (assistant/models/models_import_env.go importEnvLine):
// these are its expectations, and envLine must read back exactly the value from each.
func TestImportedEnvLinesReadBack(t *testing.T) {
	for _, c := range []struct{ line, name, value string }{
		{"DISABLE_TELEMETRY=1", "DISABLE_TELEMETRY", "1"},
		{"EMPTY=", "EMPTY", ""},
		{`SPACED="a b"`, "SPACED", "a b"},
		{`EDGES=" padded "`, "EDGES", " padded "},
		{`HASH="a#b"`, "HASH", "a#b"},
		{`AFTER="x #y"`, "AFTER", "x #y"},
		{`SINGLE="it's"`, "SINGLE", "it's"},
		{`DOUBLE='say "hi"'`, "DOUBLE", `say "hi"`},
		{`TABBED="a	b"`, "TABBED", "a\tb"},
		{`BACKSLASH=C:\x\y`, "BACKSLASH", `C:\x\y`},
		{`EQUALS=a=b`, "EQUALS", "a=b"},
		{`URL=https://example.com/x?y=1`, "URL", "https://example.com/x?y=1"},
	} {
		k, v, ok := EnvLine(c.line)
		if !ok || k != c.name || v != c.value {
			t.Errorf("%s: read %q=%q %v, want %q=%q", c.line, k, v, ok, c.name, c.value)
		}
	}
}
