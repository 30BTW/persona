// Wave 12-3b Claude start argument assembly that needs no Node state beyond
// a prompt-file writer: the one system-layer text is passed inline or through
// a file for Windows command-line length limits.
package assistant

import (
	"fmt"

	"github.com/nwverse/persona/server/internal/node/nodekit"
)

// UnixInlinePromptMax is the longest system layer (in bytes) a Unix start passes inline on the
// command line. Linux caps any single argv string at MAX_ARG_STRLEN (128 KiB); keeping inline
// arguments under 64 KiB leaves wide headroom while short prompts stay inline.
const UnixInlinePromptMax = 64 << 10

// AppendSystemPromptArgs appends the single system-layer prompt flag to args.
// isolated guests/visitors never load owner source settings, so an empty
// prompt or an isolated process contributes nothing. On Windows a prompt
// longer than WindowsInlinePromptMax, and on Unix a prompt longer than
// UnixInlinePromptMax, is written to a task instruction file through writeFile
// and passed by path via --append-system-prompt-file.
func AppendSystemPromptArgs(args []string, goos, system string, isolated bool, writeFile func(string) (string, error)) ([]string, error) {
	if system == "" || isolated {
		return args, nil
	}
	inlineLimit := UnixInlinePromptMax
	if goos == "windows" {
		inlineLimit = nodekit.WindowsInlinePromptMax
	}
	if len(system) > inlineLimit {
		path, err := writeFile(system)
		if err != nil {
			return args, fmt.Errorf("write Claude system prompt file: %w", err)
		}
		return append(args, "--append-system-prompt-file", path), nil
	}
	return append(args, "--append-system-prompt", system), nil
}
