//go:build !linux && !darwin

package node

func workspaceFreeBytes(string) (int64, bool) { return 0, false }
