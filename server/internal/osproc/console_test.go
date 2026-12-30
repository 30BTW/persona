package osproc

import (
	"strings"
	"testing"
)

func TestParseConsole(t *testing.T) {
	user := func(uid, extra string) string {
		return `{"kCGSSessionOnConsoleKey"=Yes,"kCGSSessionUserIDKey"=` + uid + `,"kCGSSessionLoginDoneKey"=Yes` + extra + `}`
	}
	root := func(locked string, users ...string) string {
		return "+-o Root  <class IORegistryEntry>\n{\n  \"IOConsoleLocked\" = " + locked + "\n  \"IOConsoleUsers\" = (" + strings.Join(users, ",") + ")\n}"
	}
	for _, tc := range []struct{ name, out, want string }{
		{"active", root("No", user("501", "")), "active"},
		{"locked", root("Yes", user("501", `,"CGSSessionScreenIsLocked"=Yes`)), "locked"},
		{"login window (no console users)", root("No"), "away"},
		{"another user on console", root("No", user("502", "")), "away"},
		{"uid prefix mismatch", root("No", user("5010", "")), "away"},
		{"non-ioreg output", "nothing", ""},
	} {
		if got := ParseConsole(tc.out, 501); got != tc.want {
			t.Errorf("%s: ParseConsole = %q, want %q", tc.name, got, tc.want)
		}
	}
}
