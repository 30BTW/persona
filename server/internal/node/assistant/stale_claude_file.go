// Wave 12-2 stale-turn Claude process-record core: reading the sessions/<pid>.json
// Claude Code rewrites while a process runs, limited to this exact process.
// The node root owns config directories, file parsing and pid-start matching;
// the port supplies those facts.
package assistant

import (
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// ClaudeSessionFileDeps supplies the node-side facts for a process record.
type ClaudeSessionFileDeps interface {
	ProcessPID() int
	ClaudeConfigDirs() []string
	// ParseSessionFile parses one Claude session record, returning its status,
	// process start mark and status update time in epoch milliseconds.
	ParseSessionFile(path string, info os.FileInfo) (status, procStart string, updatedAt int64, ok bool)
	// SameClaudeProcess reports whether pid names the process that wrote the
	// record (the start mark is normalized by the root helper).
	SameClaudeProcess(pid int, procStart string) bool
}

// ClaudeSessionFileTurn reads this process's sessions/<pid>.json in the config
// directories Claude Code writes to, matching only this process (sameProcess:
// a pid can be reused).
func ClaudeSessionFileTurn(d ClaudeSessionFileDeps) (string, time.Time, bool) {
	pid := d.ProcessPID()
	if pid <= 0 {
		return "", time.Time{}, false
	}
	name := strconv.Itoa(pid) + ".json"
	for _, dir := range d.ClaudeConfigDirs() {
		f := filepath.Join(dir, "sessions", name)
		st, err := os.Stat(f)
		if err != nil || st.Size() > 64<<10 {
			continue
		}
		status, procStart, updatedAt, ok := d.ParseSessionFile(f, st)
		if !ok || status == "" || !d.SameClaudeProcess(pid, procStart) {
			continue
		}
		var since time.Time
		if updatedAt > 0 {
			since = time.UnixMilli(updatedAt)
		}
		return status, since, true
	}
	return "", time.Time{}, false
}
