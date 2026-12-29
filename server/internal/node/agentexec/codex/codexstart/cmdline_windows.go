//go:build windows

package codexstart

import (
	"fmt"

	"golang.org/x/sys/windows"

	"github.com/nwverse/persona/server/internal/i18n"
)

// CheckCommandLine validates the final native command line, including quoting
// and its NUL terminator, against Windows CreateProcessW's 32,767 UTF-16 limit.
// Oversized prompts are routed off CLI argv before reaching this OS boundary;
// CheckCommandLine remains a fail-closed guard that never truncates.
func CheckCommandLine(argv []string) error {
	line, err := windows.UTF16FromString(windows.ComposeCommandLine(argv))
	if err != nil {
		return err
	}
	if len(line) > WindowsCommandLineLimit {
		return fmt.Errorf("%s", i18n.T(i18n.Default, "node-codex-start.command_line_too_long", i18n.Args{"units": len(line), "limit": WindowsCommandLineLimit}))
	}
	return nil
}
