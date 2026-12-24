package managerconf

import (
	"fmt"
	"path/filepath"
)

// keepOwnBuildKey is the optional top-level manager.json switch of a manager that runs a build of its owner's: true
// keeps it on the installed program instead of following the Hub's builds. Absent or false follows them.
const keepOwnBuildKey = "keep_own_build"

// KeepOwnBuild reports whether manager.json in dir keeps this manager on its installed program. No file: false.
func KeepOwnBuild(dir string) (bool, error) {
	path := filepath.Join(dir, ManagerFile)
	b, err := ReadFile(path)
	if err != nil || b == nil {
		return false, err
	}
	o, err := ParseObject(b)
	if err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	raw, ok := o.Get(keepOwnBuildKey)
	if !ok {
		return false, nil
	}
	switch string(raw) {
	case "true":
		return true, nil
	case "false", "null":
		return false, nil
	}
	return false, fmt.Errorf("%s: %s: want true or false", path, keepOwnBuildKey)
}
