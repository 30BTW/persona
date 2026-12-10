//go:build !linux

package ossandbox

import "errors"

func replaceWithRestrictedProcess(_, _ []string) error {
	return errors.New("Landlock is only available on Linux")
}
