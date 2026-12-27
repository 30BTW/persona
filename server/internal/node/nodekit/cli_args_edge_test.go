package nodekit

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestSettingsArgIndexDoesNotReparseConsumedValue(t *testing.T) {
	cases := []struct {
		name      string
		args      []string
		wantVal   string
		wantIndex int
	}{
		{
			name:      "value looks like inline settings flag",
			args:      []string{"--settings", "--settings=foo"},
			wantVal:   "--settings=foo",
			wantIndex: 1,
		},
		{
			name:      "value is double dash before later settings flag",
			args:      []string{"--settings", "--", "--settings", "real.json"},
			wantVal:   "real.json",
			wantIndex: 3,
		},
		{
			name:      "value equals settings flag followed by positional arg",
			args:      []string{"--settings", "--settings", "positional.json"},
			wantVal:   "--settings",
			wantIndex: 1,
		},
		{
			name:      "flags after real double dash are ignored",
			args:      []string{"--settings", "first.json", "--", "--settings", "ignored.json"},
			wantVal:   "first.json",
			wantIndex: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotVal, gotIdx := SettingsArgIndex(tc.args)
			if gotVal != tc.wantVal || gotIdx != tc.wantIndex {
				t.Fatalf("SettingsArgIndex(%q) = (%q, %d), want (%q, %d)", tc.args, gotVal, gotIdx, tc.wantVal, tc.wantIndex)
			}
		})
	}
}

func TestLauncherArgsBesidePromptFileInlineOrderAndSeparator(t *testing.T) {
	data := t.TempDir()
	own := filepath.Join(data, "task-instructions", "prompt.txt")
	other := filepath.Join(data, "user.txt")
	launcher := []string{"--append-system-prompt", "launcher", "--verbose"}
	stripped := []string{"--verbose"}

	cases := []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "inline equals form",
			args: []string{"-p", "--append-system-prompt-file=" + own},
			want: stripped,
		},
		{
			name: "print flag after prompt file flag",
			args: []string{"--append-system-prompt-file", own, "-p"},
			want: stripped,
		},
		{
			name: "long print flag with inline prompt file",
			args: []string{"--append-system-prompt-file=" + own, "--print"},
			want: stripped,
		},
		{
			name: "prompt file after double dash ignored",
			args: []string{"-p", "--", "--append-system-prompt-file", own},
			want: launcher,
		},
		{
			name: "print flag after double dash ignored",
			args: []string{"--append-system-prompt-file", own, "--", "-p"},
			want: launcher,
		},
		{
			name: "later user prompt file overrides own file",
			args: []string{"-p", "--append-system-prompt-file", own, "--append-system-prompt-file=" + other},
			want: launcher,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := LauncherArgsBesidePromptFile("windows", data, launcher, tc.args); !slices.Equal(got, tc.want) {
				t.Fatalf("LauncherArgsBesidePromptFile(%q) = %q, want %q", tc.args, got, tc.want)
			}
		})
	}
}

func TestLogicalLinesCRLFContinuation(t *testing.T) {
	crlf := "# comment \\\r\nexec codex \\\r\n  --model o3 \\\r\n  \"$@\"\r\n"
	got := LogicalLines(crlf)
	want := []string{
		`# comment \`,
		`exec codex   --model o3   "$@"`,
		"",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("LogicalLines(CRLF) = %#v, want %#v", got, want)
	}
}

func TestRapidNodekitCLIArgsAndLogicalLines(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// Arbitrary value passed after --settings is returned verbatim without being re-parsed.
		val := rapid.SampledFrom([]string{"--settings", "--settings=other", "--", "a.json", ""}).Draw(rt, "val")
		prefix := rapid.SliceOfN(rapid.SampledFrom([]string{"--verbose", "-p", "--model", "opus"}), 0, 4).Draw(rt, "prefix")
		args := append(slices.Clone(prefix), "--settings", val, "--verbose")
		gotVal, gotIdx := SettingsArgIndex(args)
		if gotVal != val || gotIdx != len(prefix)+1 {
			rt.Fatalf("SettingsArgIndex(%q) = (%q, %d), want (%q, %d)", args, gotVal, gotIdx, val, len(prefix)+1)
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		// LogicalLines must produce identical lines for LF and CRLF inputs.
		n := rapid.IntRange(1, 6).Draw(rt, "lines")
		var parts []string
		for range n {
			line := rapid.SampledFrom([]string{
				"exec codex \\",
				"  --model o3 \\",
				`  "$@"`,
				`# comment \`,
				`echo foo\\`,
				"",
			}).Draw(rt, "line")
			parts = append(parts, line)
		}
		lf := strings.Join(parts, "\n")
		crlf := strings.Join(parts, "\r\n")
		if gotLF, gotCRLF := LogicalLines(lf), LogicalLines(crlf); !slices.Equal(gotLF, gotCRLF) {
			rt.Fatalf("LogicalLines LF vs CRLF mismatch:\nLF:   %#v\nCRLF: %#v", gotLF, gotCRLF)
		}
	})
}
