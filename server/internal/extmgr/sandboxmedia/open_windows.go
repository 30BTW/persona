//go:build windows

package sandboxmedia

import (
	"errors"
	"os"
)

// The relay is created only on Linux hubs. This package still has to compile
// for Windows releases; a commitment replayed on Windows fails closed rather
// than pretending the Unix O_NOFOLLOW descriptor check exists there.
var errRelayUnsupported = errors.New("media relay is only supported on Linux")

func openHostFile(string) (*os.File, error) { return nil, errRelayUnsupported }

func openStagedFile(string) (*os.File, error) { return nil, errRelayUnsupported }
