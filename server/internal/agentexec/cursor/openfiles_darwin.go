//go:build darwin

package cursor

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
)

func agyOpenFiles(_ context.Context, pid int) ([]string, bool) {
	out, err := exec.Command("lsof", "-n", "-P", "-p", strconv.Itoa(pid), "-Fn").Output()
	if err != nil {
		return nil, false
	}
	var files []string
	for line := range strings.SplitSeq(string(out), "\n") {
		if path, ok := strings.CutPrefix(line, "n"); ok {
			files = append(files, path)
		}
	}
	return files, true
}
