package mcpcatalog

import "testing"

func TestClaudeSettingsFlagAndPS(t *testing.T) {
	cases := []struct {
		name string
		argv []string
		want string
	}{
		{
			name: "separate flag",
			argv: []string{"claude", "--setting-sources", "project,local", "--settings", "/home/user/.claude/profiles/custom.json", "--resume", "abc"},
			want: "/home/user/.claude/profiles/custom.json",
		},
		{
			name: "equals flag",
			argv: []string{"claude", "--settings=/home/user/.claude/profiles/custom.json"},
			want: "/home/user/.claude/profiles/custom.json",
		},
		{
			name: "last settings wins",
			argv: []string{"claude", "--settings", "/tmp/first.json", "--settings=/tmp/second.json"},
			want: "/tmp/second.json",
		},
		{
			name: "ignores flag after double dash",
			argv: []string{"claude", "--", "--settings", "/tmp/ignored.json"},
			want: "",
		},
		{
			name: "ignores inline json",
			argv: []string{"claude", "--settings", `{"env":{"ANTHROPIC_BASE_URL":"https://example.com"}}`},
			want: "",
		},
		{
			name: "no settings flag",
			argv: []string{"claude", "--resume", "abc"},
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run("argv/"+tc.name, func(t *testing.T) {
			if got := SettingsFlag(tc.argv); got != tc.want {
				t.Fatalf("claudeSettingsFlag(%v) = %q, want %q", tc.argv, got, tc.want)
			}
		})
	}

	psCases := []struct {
		name string
		line string
		want string
	}{
		{
			name: "separate flag before env",
			line: " 4242 /usr/local/bin/claude --setting-sources project,local --settings /home/user/.claude/profiles/custom.json HOME=/home/user PATH=/usr/bin",
			want: "/home/user/.claude/profiles/custom.json",
		},
		{
			name: "equals flag before option",
			line: " 4242 claude --settings=/home/user/.claude/profiles/custom.json --resume sid HOME=/home/user",
			want: "/home/user/.claude/profiles/custom.json",
		},
		{
			name: "path with space before env",
			line: " 4242 claude --settings /home/a b/.claude/profiles/custom.json HOME=/home/a",
			want: "/home/a b/.claude/profiles/custom.json",
		},
		{
			name: "ignores inline json",
			line: ` 4242 claude --settings {"env":{"A":"B"}} HOME=/home/user`,
			want: "",
		},
		{
			name: "no settings flag",
			line: " 4242 claude --resume sid HOME=/home/user",
			want: "",
		},
	}
	for _, tc := range psCases {
		t.Run("ps/"+tc.name, func(t *testing.T) {
			if got := PSSettingsFlag(tc.line); got != tc.want {
				t.Fatalf("psSettingsFlag(%q) = %q, want %q", tc.line, got, tc.want)
			}
		})
	}
}
