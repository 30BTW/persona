//go:build !linux && !darwin && !windows

package localimage

import "os"

func openedFilePath(*os.File) (string, bool, bool, error) {
	return "", false, false, nil
}
