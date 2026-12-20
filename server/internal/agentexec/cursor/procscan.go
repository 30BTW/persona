package cursor

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// procListsAll checks the proc mount first. With hidepid, a successful
// directory read can omit entire processes without reporting an error.
func procListsAll(info []byte) bool {
	mounted := false
	for line := range strings.SplitSeq(string(info), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || fields[4] != "/proc" {
			continue
		}
		_, post, ok := strings.Cut(line, " - ")
		fs := strings.Fields(post)
		if !ok || len(fields) < 6 || len(fs) < 3 || fields[3] != "/" || fs[0] != "proc" {
			return false
		}
		for _, opts := range []string{fields[5], fs[2]} {
			for opt := range strings.SplitSeq(opts, ",") {
				if strings.HasPrefix(opt, "hidepid") && opt != "hidepid=0" && opt != "hidepid=off" {
					return false
				}
			}
		}
		mounted = true
	}
	return mounted
}

// procStoresQuiet compares kernel paths with the physical stores. A
// missing optional sidecar is normal, but a broken link is not a clean read.
func procStoresQuiet(ctx context.Context, root string, stores []string) bool {
	targets := make([]string, 0, len(stores))
	for _, store := range stores {
		if ctx.Err() != nil {
			return false
		}
		name, err := filepath.Abs(store)
		if err != nil {
			return false
		}
		realDB, err := filepath.EvalSymlinks(name)
		if err != nil {
			return false
		}
		// SQLite can put regular sidecars next to the link or the target.
		// Cover both directories even if a sidecar appears during the scan.
		dir, err := filepath.EvalSymlinks(filepath.Dir(name))
		if err != nil {
			return false
		}
		alias := filepath.Join(dir, filepath.Base(name))
		bases := []string{realDB}
		if alias != realDB {
			bases = append(bases, alias)
		}
		for _, base := range bases {
			targets = append(targets, base)
			for _, suffix := range []string{"-wal", "-shm"} {
				path := base + suffix
				if _, err := os.Lstat(path); os.IsNotExist(err) {
					continue
				} else if err != nil {
					return false
				}
				physical, err := filepath.EvalSymlinks(path)
				if err != nil {
					return false
				}
				if physical != path {
					targets = append(targets, physical)
				}
			}
		}
	}
	found, complete := inspectOpenPaths(ctx, root, targets, 0)
	return complete && len(found) == 0 && ctx.Err() == nil
}

// inspectOpenPaths reports matches separately from coverage. A disappearing
// process, denied descriptor or cancelled scan cannot establish absence.
func inspectOpenPaths(ctx context.Context, root string, targets []string, excludePID int) (map[string]int, bool) {
	if len(targets) == 0 {
		return nil, false
	}
	wanted := make(map[string]string, len(targets)*3)
	remaining := 0
	for _, raw := range targets {
		if raw == "" {
			continue
		}
		clean := filepath.Clean(raw)
		if _, exists := wanted[clean]; exists {
			continue
		}
		remaining++
		wanted[clean] = clean
		wanted[clean+"-wal"] = clean
		wanted[clean+"-shm"] = clean
	}
	if remaining == 0 {
		return nil, false
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, false
	}
	complete, listedSelf := true, false
	selfPID := os.Getpid()
	found := make(map[string]int, remaining)
	for _, entry := range entries {
		if ctx.Err() != nil {
			return found, false
		}
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if pid == selfPID {
			listedSelf = true
			continue
		}
		if err != nil || pid <= 0 || (excludePID > 0 && pid == excludePID) {
			continue
		}
		fdDir := filepath.Join(root, entry.Name(), "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			complete = false
			continue
		}
		for _, fd := range fds {
			if ctx.Err() != nil {
				return found, false
			}
			target, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
			if err != nil {
				complete = false
				continue
			}
			cleanTarget := strings.TrimSuffix(target, " (deleted)")
			if canonical, ok := wanted[cleanTarget]; ok {
				if _, already := found[canonical]; !already {
					found[canonical] = pid
					if len(found) == remaining {
						return found, false
					}
				}
			}
		}
	}
	return found, complete && listedSelf && ctx.Err() == nil
}
