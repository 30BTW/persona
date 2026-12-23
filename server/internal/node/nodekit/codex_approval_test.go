package nodekit

import "testing"

func TestUnwrapShell(t *testing.T) {
	for in, want := range map[string]string{
		`/bin/zsh -lc 'ol GET /me'`:            "ol GET /me",
		`/usr/bin/zsh -c 'echo hello > x.txt'`: "echo hello > x.txt",
		`bash -lc "ol POST /x '{\"a\":1}'"`:    `ol POST /x '{"a":1}'`,
		`ls -la`:                               "ls -la",
		`/bin/zsh -lc 'a' && /bin/zsh -lc 'b'`: `/bin/zsh -lc 'a' && /bin/zsh -lc 'b'`,
		`python3 -c 'print(1)'`:                `python3 -c 'print(1)'`,
	} {
		if got := UnwrapShell(in); got != want {
			t.Errorf("UnwrapShell(%q) = %q, want %q", in, got, want)
		}
	}
}
