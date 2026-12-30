package claude

import (
	"path/filepath"
	"strings"
)

// TaskOutputName is the base name of a Claude Code task's output file ("b85polnoj.output") that path is, "" when it is
// none (a terminal, a pipe, a file of the command's own).
func TaskOutputName(path string) string {
	base := filepath.Base(path)
	if filepath.Base(filepath.Dir(path)) != "tasks" || !strings.HasSuffix(base, ".output") || base == ".output" {
		return ""
	}
	return base
}
