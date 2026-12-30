package nodekit

import (
	"context"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// PlistString extracts one raw string key from a macOS plist via plutil. It returns "" when plutil is absent (a
// non-Mac) or the key/file cannot be read; callers treat that as unknown.
func PlistString(ctx context.Context, plist, key string) string {
	out, err := exec.CommandContext(ctx, "/usr/bin/plutil", "-extract", key, "raw", "-o", "-", plist).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

var consoleLocked = lazyre.New(`"IOConsoleLocked" = Yes`)

// ParseConsole reads `ioreg -n Root -d1`: whose desktop is on screen (IOConsoleUsers) and whether it is locked.
// active: uid's desktop is on the console and unlocked; locked; away: uid has no desktop on the console (logged out,
// another user switched in, the login window). "" when ioreg says nothing about it.
func ParseConsole(out string, uid int) string {
	_, users, ok := strings.Cut(out, `"IOConsoleUsers" = (`)
	if !ok {
		return ""
	}
	mine := regexp.MustCompile(`"kCGSSessionUserIDKey"=` + strconv.Itoa(uid) + `\b`)
	for _, d := range strings.Split(users, "{") {
		if !mine.MatchString(d) || !strings.Contains(d, `"kCGSSessionOnConsoleKey"=Yes`) {
			continue
		}
		if strings.Contains(d, `"CGSSessionScreenIsLocked"=Yes`) || consoleLocked.MatchString(out) {
			return "locked"
		}
		return "active"
	}
	return "away"
}

// ConsoleDesktop queries macOS's IORegistry root for the current user's console desktop state ("active", "locked",
// "away", or "" off macOS / when unavailable).
func ConsoleDesktop(ctx context.Context) string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	out, err := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-n", "Root", "-d1").Output()
	if err != nil {
		return ""
	}
	return ParseConsole(string(out), os.Getuid())
}
