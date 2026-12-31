//go:build !darwin && !linux

package ownerlines

// lowerThreadPriority: no thread priority is set here.
func lowerThreadPriority() bool { return false }
