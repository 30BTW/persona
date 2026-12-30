//go:build !windows

package local

// Only Windows has the handle-based fallback. An empty path preserves the EvalSymlinks error.
func openWorkspaceDirectory(string) string { return "" }
