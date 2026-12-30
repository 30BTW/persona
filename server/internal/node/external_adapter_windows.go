//go:build windows

package node

import (
	"os"

	"github.com/nwverse/persona/server/internal/node/localext"
)

func externalAdapterPlatformSupported() bool { return false }

func externalAdapterTrustedPath(string, bool, bool) (string, error) {
	return "", localext.ExternalAdapterFailure("adapter_platform_unsupported")
}

func externalAdapterOpenConfig(string) (*os.File, string, error) {
	return nil, "", localext.ExternalAdapterFailure("adapter_platform_unsupported")
}
