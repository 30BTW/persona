package cursor

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"pgregory.net/rapid"
)

func TestCursorHooksUTF8BOMAndEmptyFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hooks.json")
	want := cursorHooksWanted("/opt/persona/personad", dir, dir)

	bomContent := "\xef\xbb\xbf{\n    \"version\": 1,\n    \"extra\": true,\n    \"hooks\": {\n        \"stop\": [{\"command\": \"echo user\"}]\n    }\n}\n"
	if err := os.WriteFile(path, []byte(bomContent), 0o644); err != nil {
		t.Fatal(err)
	}
	if st, err := cursorHooksState(path, want); err != nil || st != "missing" {
		t.Fatalf("cursorHooksState(BOM) = (%q, %v), want (missing, nil)", st, err)
	}
	if changed, err := editCursorHooks(path, want); err != nil || !changed {
		t.Fatalf("editCursorHooks(BOM install) = (%v, %v), want (true, nil)", changed, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.HasPrefix(raw, []byte{0xef, 0xbb, 0xbf}) {
		t.Fatalf("rewritten hooks.json kept UTF-8 BOM: %q", raw)
	}
	if !strings.Contains(string(raw), "\n    \"version\": 1") {
		t.Fatalf("4-space indentation was lost after BOM strip:\n%s", raw)
	}
	if st, err := cursorHooksState(path, want); err != nil || st != "installed" {
		t.Fatalf("cursorHooksState(after BOM install) = (%q, %v), want (installed, nil)", st, err)
	}

	// Empty, whitespace-only, and BOM-only files must report "missing" (matching editSettings).
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"whitespace", []byte("  \r\n\t ")},
		{"bom-only", []byte("\xef\xbb\xbf \n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "hooks.json")
			if err := os.WriteFile(p, tc.data, 0o600); err != nil {
				t.Fatal(err)
			}
			if st, err := cursorHooksState(p, want); err != nil || st != "missing" {
				t.Fatalf("cursorHooksState(%s) = (%q, %v), want (missing, nil)", tc.name, st, err)
			}
			if changed, err := editCursorHooks(p, want); err != nil || !changed {
				t.Fatalf("editCursorHooks(%s) = (%v, %v), want (true, nil)", tc.name, changed, err)
			}
			if st, err := cursorHooksState(p, want); err != nil || st != "installed" {
				t.Fatalf("cursorHooksState(%s after install) = (%q, %v), want (installed, nil)", tc.name, st, err)
			}
		})
	}
}

func TestCursorHooksDuplicateKeysLastWinsAndDeduplicates(t *testing.T) {
	dir := t.TempDir()
	want := cursorHooksWanted("/opt/persona/personad", dir, dir)
	oldWant := cursorHooksWanted("/old/personad", dir, dir)

	// Build an object string with every Persona event installed.
	var fullHooks jsonObject
	for _, ev := range nodeclient.CursorEvents {
		fullHooks.set(ev, []json.RawMessage{want[ev]})
	}
	fullHooksJSON, err := marshalPlain(fullHooks)
	if err != nil {
		t.Fatal(err)
	}

	// Case A: first "hooks" has Persona entries, trailing effective "hooks" is empty.
	// Cursor reads the trailing "hooks", so status must be "missing" and install must
	// deduplicate and install into the single effective "hooks" key.
	pA := filepath.Join(dir, "dup-a.json")
	rawA := `{"version":1,"hooks":` + string(fullHooksJSON) + `,"hooks":{}}`
	if err := os.WriteFile(pA, []byte(rawA), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, err := cursorHooksState(pA, want); err != nil || st != "missing" {
		t.Fatalf("Case A cursorHooksState = (%q, %v), want (missing, nil)", st, err)
	}
	if changed, err := editCursorHooks(pA, want); err != nil || !changed {
		t.Fatalf("Case A editCursorHooks(install) = (%v, %v), want (true, nil)", changed, err)
	}
	afterA, err := os.ReadFile(pA)
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(afterA), `"hooks"`); count != 1 {
		t.Fatalf("Case A duplicate hooks keys left on disk (count=%d):\n%s", count, afterA)
	}
	if st, err := cursorHooksState(pA, want); err != nil || st != "installed" {
		t.Fatalf("Case A after install state = (%q, %v), want (installed, nil)", st, err)
	}

	// Case B: first "hooks" is empty, trailing effective "hooks" has stale Persona entry.
	// Status must be "stale", and uninstall must remove it without leaving a shadowing duplicate.
	pB := filepath.Join(dir, "dup-b.json")
	rawB := `{"version":1,"hooks":{},"hooks":{"stop":[` + string(oldWant["stop"]) + `]}}`
	if err := os.WriteFile(pB, []byte(rawB), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, err := cursorHooksState(pB, want); err != nil || st != "stale" {
		t.Fatalf("Case B cursorHooksState = (%q, %v), want (stale, nil)", st, err)
	}
	if changed, err := editCursorHooks(pB, nil); err != nil || !changed {
		t.Fatalf("Case B editCursorHooks(uninstall) = (%v, %v), want (true, nil)", changed, err)
	}
	afterB, err := os.ReadFile(pB)
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(afterB), `"hooks"`); count != 1 {
		t.Fatalf("Case B duplicate hooks keys left on disk (count=%d):\n%s", count, afterB)
	}
	if st, err := cursorHooksState(pB, want); err != nil || st != "missing" {
		t.Fatalf("Case B after uninstall state = (%q, %v), want (missing, nil)", st, err)
	}

	// Case C: duplicate event key inside "hooks" must keep the last (effective) event list.
	pC := filepath.Join(dir, "dup-c.json")
	rawC := `{"version":1,"hooks":{"stop":[{"command":"echo shadowed"}],"stop":[{"command":"echo active"}]}}`
	if err := os.WriteFile(pC, []byte(rawC), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := editCursorHooks(pC, want); err != nil || !changed {
		t.Fatalf("Case C editCursorHooks(install) = (%v, %v), want (true, nil)", changed, err)
	}
	afterC, err := os.ReadFile(pC)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(afterC), "echo shadowed") || !strings.Contains(string(afterC), "echo active") {
		t.Fatalf("Case C did not preserve effective last stop entry:\n%s", afterC)
	}
	if count := strings.Count(string(afterC), `"stop"`); count != 1 {
		t.Fatalf("Case C duplicate stop keys left on disk (count=%d):\n%s", count, afterC)
	}
}

func TestJSONObjectUnmarshalStrictDelimAndEOF(t *testing.T) {
	for _, bad := range []string{
		`{"a":1`,
		`{"a":"x"`,
		`{"a":1} extra`,
		`{"a":1}{"b":2}`,
		`{"a":1]`,
		`[1,2]`,
		`null`,
	} {
		var o jsonObject
		if err := o.UnmarshalJSON([]byte(bad)); err == nil {
			t.Errorf("jsonObject.UnmarshalJSON(%q) = nil (got %+v), want error", bad, o)
		}
	}
	var o jsonObject
	if err := o.UnmarshalJSON([]byte("{\"a\":1, \"b\":2} \n\t")); err != nil {
		t.Fatalf("valid trailing whitespace rejected: %v", err)
	}
	if len(o) != 2 {
		t.Fatalf("len(o) = %d, want 2", len(o))
	}
}

func TestRunHooksCommandUninstallCreatesMissingDataDir(t *testing.T) {
	home := t.TempDir()
	missingDir := filepath.Join(home, "nested", ".persona")
	path := filepath.Join(home, ".cursor", "hooks.json")
	var out bytes.Buffer
	if err := RunHooksCommand(path, "/usr/local/bin/personad", missingDir, home, []string{"uninstall"}, &out); err != nil {
		t.Fatalf("RunHooksCommand(uninstall) with missing dir failed: %v", err)
	}
	if !HooksOptedOut(missingDir) {
		t.Fatal("HooksOptedOut = false after uninstall with missing dir")
	}
	if !strings.Contains(out.String(), "cursor-hooks: not installed") {
		t.Fatalf("unexpected uninstall output: %q", out.String())
	}
}

func TestJSONObjectRapidLastKeyWinsAndRoundTrip(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		keyPool := []string{"version", "hooks", "stop", "extra", "a<b&c>"}
		n := rapid.IntRange(0, 12).Draw(rt, "n")
		var buf bytes.Buffer
		buf.WriteByte('{')
		for i := range n {
			if i > 0 {
				buf.WriteByte(',')
			}
			k := rapid.SampledFrom(keyPool).Draw(rt, "k")
			v := rapid.SampledFrom([]string{`1`, `"x"`, `"<tag>&"`, `true`, `null`, `{"inner":1}`, `[1,2]`}).Draw(rt, "v")
			kb, _ := json.Marshal(k)
			buf.Write(kb)
			buf.WriteByte(':')
			buf.WriteString(v)
		}
		buf.WriteByte('}')
		raw := buf.Bytes()

		var std map[string]json.RawMessage
		if err := json.Unmarshal(raw, &std); err != nil {
			rt.Fatalf("std unmarshal failed: %v", err)
		}
		var obj jsonObject
		if err := json.Unmarshal(raw, &obj); err != nil {
			rt.Fatalf("jsonObject unmarshal failed: %v", err)
		}
		if len(obj) != len(std) {
			rt.Fatalf("deduplicated len=%d, want %d (raw=%s)", len(obj), len(std), raw)
		}
		seen := map[string]bool{}
		for _, m := range obj {
			if seen[m.Key] {
				rt.Fatalf("duplicate key %q in %+v", m.Key, obj)
			}
			seen[m.Key] = true
			got, ok := obj.get(m.Key)
			if !ok {
				rt.Fatalf("get(%q) missing", m.Key)
			}
			var a, b bytes.Buffer
			_ = json.Compact(&a, got)
			_ = json.Compact(&b, std[m.Key])
			if !bytes.Equal(a.Bytes(), b.Bytes()) {
				rt.Fatalf("key %q: got %s, want %s (raw=%s)", m.Key, a.Bytes(), b.Bytes(), raw)
			}
		}
		encoded, err := marshalPlain(obj)
		if err != nil {
			rt.Fatalf("marshalPlain: %v", err)
		}
		var roundTrip map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &roundTrip); err != nil {
			rt.Fatalf("roundTrip unmarshal failed: %v (encoded=%s)", err, encoded)
		}
		if len(roundTrip) != len(std) {
			rt.Fatalf("roundTrip len=%d, want %d", len(roundTrip), len(std))
		}
		for k, sv := range std {
			var a, b bytes.Buffer
			_ = json.Compact(&a, roundTrip[k])
			_ = json.Compact(&b, sv)
			if !bytes.Equal(a.Bytes(), b.Bytes()) {
				rt.Fatalf("roundTrip key %q: got %s, want %s", k, a.Bytes(), b.Bytes())
			}
		}
	})
}
