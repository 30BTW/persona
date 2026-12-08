package node

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// processCwdsIn is shared by automatic reclaim and the legacy path adapter.
var processCwdsIn = processCwdInside

// processCwdInside: some process other than this one has its working directory at dir or under it. macOS asks lsof,
// Linux reads /proc; elsewhere the node cannot tell, an error.
func processCwdInside(ctx context.Context, dir string) (bool, error) {
	d := realPath(filepath.Clean(dir))
	var cwds []string
	var err error
	switch runtime.GOOS {
	case "darwin":
		cwds, err = lsofCwds(ctx)
	case "linux":
		cwds, err = procCwds()
	default:
		return false, errors.New("no process listing on " + runtime.GOOS)
	}
	for _, cwd := range cwds {
		if within(realPath(filepath.Clean(cwd)), d) {
			return true, nil
		}
	}
	return false, err
}

// lsofCwds returns observed working directories and reports incomplete scans.
func lsofCwds(ctx context.Context) ([]string, error) {
	cmd := exec.CommandContext(ctx, "lsof", "-n", "-w", "-a", "-d", "cwd", "-Fpn")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	runErr := cmd.Run()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	cwds := parseLsofCwds(out.Bytes(), os.Getpid())
	if len(cwds) == 0 {
		if runErr == nil {
			runErr = errors.New("lsof listed no working directories")
		}
		return nil, runErr
	}
	return cwds, runErr
}

// parseLsofCwds reads lsof -Fpn output: p<pid> then n<path> lines; self's are left out.
func parseLsofCwds(out []byte, self int) []string {
	var cwds []string
	pid := 0
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "p"):
			pid, _ = strconv.Atoi(line[1:])
		case strings.HasPrefix(line, "n") && pid != self && len(line) > 1:
			cwds = append(cwds, line[1:])
		}
	}
	return cwds
}

// procCwds checks visible processes, including all readable processes of the
// signed-in user. A same-user process whose cwd cannot be read is unknown.
func procCwds() ([]string, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	self := strconv.Itoa(os.Getpid())
	uid := strconv.Itoa(os.Geteuid())
	var cwds []string
	var incomplete error
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil || e.Name() == self {
			continue
		}
		pid := filepath.Join("/proc", e.Name())
		cwd, err := os.Readlink(filepath.Join(pid, "cwd"))
		if err == nil {
			cwds = append(cwds, cwd)
		} else if !errors.Is(err, os.ErrNotExist) {
			if !errors.Is(err, os.ErrPermission) {
				incomplete = err
				continue
			}
			status, readErr := os.ReadFile(filepath.Join(pid, "status"))
			if errors.Is(readErr, os.ErrNotExist) {
				continue
			}
			if readErr != nil {
				incomplete = readErr
				continue
			}
			_, uidLine, found := strings.Cut(string(status), "\nUid:")
			fields := strings.Fields(strings.SplitN(uidLine, "\n", 2)[0])
			if !found || len(fields) < 2 || fields[0] == uid || fields[1] == uid {
				incomplete = err
			}
		}
	}
	return cwds, incomplete
}
