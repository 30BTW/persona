package claude

import (
	"os"
)

// TakeoverPlan is one prepared Claude takeover: the transcript identity the
// confirmation must re-check, the launch identity to preserve, and the only
// writer that may be stopped. Its fields are private; the node gathers the
// facts through its records and terminal hosts.
type TakeoverPlan struct {
	path    string
	file    os.FileInfo
	cwd     string
	desktop bool

	launcher string
	mode     string
	model    string

	writer TakeoverWriter
}

// NewTakeoverPlan builds the value held between prepare and commit.
func NewTakeoverPlan(path string, file os.FileInfo, desktop bool, cwd, launcher, mode, model string, writer TakeoverWriter) TakeoverPlan {
	return TakeoverPlan{
		path: path, file: file, cwd: cwd, desktop: desktop,
		launcher: launcher, mode: mode, model: model, writer: writer,
	}
}

// Writer is the live writer approved at prepare time.
func (p TakeoverPlan) Writer() TakeoverWriter { return p.writer }

// StoredResume is the launcher, mode and model captured at prepare, including
// the writer's argv overrides already merged by the node.
func (p TakeoverPlan) StoredResume() (launcher, mode, model string) {
	return p.launcher, p.mode, p.model
}

// SourceChanged reports whether the transcript or project changed between
// prepare and commit. The order and conditions are CommitSourceChanged's.
func (p TakeoverPlan) SourceChanged(currentPath, currentCwd string, currentFile os.FileInfo, currentDesktop bool) bool {
	sameFile := os.SameFile(currentFile, p.file)
	return CommitSourceChanged(currentDesktop, currentPath, sameFile, currentCwd, p.path, p.cwd)
}
