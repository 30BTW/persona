package nodecmd

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Linux derives comm from the exec path, including a numeric /proc fd.
// During initialization the main goroutine is on the process leader.
// Restore only the display name; never infer an update target from argv.
func init() {
	comm, err := os.ReadFile("/proc/self/comm")
	if err != nil {
		return
	}
	if _, err := strconv.ParseUint(strings.TrimSpace(string(comm)), 10, 32); err != nil {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	name := strings.TrimSuffix(filepath.Base(exe), ".old")
	if name != "personad" && name != "persona-link" {
		return
	}
	if f, err := os.OpenFile("/proc/self/comm", os.O_WRONLY, 0); err == nil {
		_, _ = f.WriteString(name)
		_ = f.Close()
	}
}
