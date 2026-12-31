//go:build windows

package localext

import "os"

// This platform refuses every local configuration before ownership matters
// (external_adapter_windows.go); the portable permission rule has no UID stat shape here.
func trustedOwner(os.FileInfo) bool { return true }

func statUID(os.FileInfo) uint32 { return 0 }
