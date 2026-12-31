//go:build windows

package localext

import "os"

func externalAdapterPlatformSupported() bool { return false }

func externalAdapterTrustedPath(string, bool, bool) (string, error) {
	return "", ExternalAdapterFailure("adapter_platform_unsupported")
}

// OpenTrustedConfig refuses every file: this platform has no trusted local configuration.
func OpenTrustedConfig(string) (*os.File, string, error) {
	return nil, "", ExternalAdapterFailure("adapter_platform_unsupported")
}
