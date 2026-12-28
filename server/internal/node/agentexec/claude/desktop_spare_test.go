package claude

import "testing"

// The desktop app's warm claude for a session, still marked spare before its first turn, is that session's claude only
// for a session the app owns (#37657). It stays off the list, and a terminal's or a program's spare is never one. The
// node's TestADesktopSessionAnotherClaudeHasIsNotOpened and the desktop start tests run the lookups that ask for it.
func TestADesktopAppSpareIsOnlyTheAppsSessionClaude(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000001"
	for _, tc := range []struct {
		name string
		c    BgProc
		app  bool
	}{
		{"desktop spare", BgProc{pid: 42, sessionID: id, kind: "interactive", entrypoint: "claude-desktop", spare: true}, true},
		{"third-party desktop spare", BgProc{pid: 42, sessionID: id, kind: "interactive", entrypoint: "claude-desktop-3p", spare: true}, true},
		{"terminal spare", BgProc{pid: 42, sessionID: id, kind: "interactive", entrypoint: "cli", spare: true}, false},
		{"program spare", BgProc{pid: 42, sessionID: id, kind: "interactive", entrypoint: "sdk-ts", spare: true}, false},
		{"parked desktop spare", BgProc{pid: 42, sessionID: id, kind: "interactive", entrypoint: "claude-desktop", spare: true, parkedJobID: "job"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DesktopAppSpare(tc.c); got != tc.app {
				t.Fatalf("DesktopAppSpare = %v, want %v", got, tc.app)
			}
			if src := OutsideSource(tc.c); src != "" {
				t.Fatalf("a spare is listed as %q", src)
			}
		})
	}
}
