package pgdocker

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
)

// HostPath is where dir, a directory of the Postgres server behind databaseURL, is on this computer: dir itself for a
// server that runs here on its own, and where Docker keeps it for one in a container here, which is found by the port it
// publishes. ok is false when that cannot be told: the server is on another computer, or its files are inside a
// container and on none of its mounts. A directory this user may not look into counts when Docker runs no such container.
func HostPath(ctx context.Context, run Runner, databaseURL, dir string) (hostPath string, ok bool) {
	u, err := url.Parse(databaseURL)
	if err != nil || dir == "" || u.Query().Has("host") || u.Query().Has("hostaddr") || u.Query().Has("port") {
		return "", false
	}
	if ip := net.ParseIP(u.Hostname()); !strings.EqualFold(u.Hostname(), "localhost") && (ip == nil || !ip.IsLoopback()) {
		return "", false
	}
	port := u.Port()
	if port == "" {
		port = "5432"
	}
	out, err := run(ctx, nil, "docker", "ps", "--filter", "publish="+port, "--format", "{{.Names}}")
	if name := strings.TrimSpace(string(out)); err == nil && name != "" {
		if strings.ContainsAny(name, " \n") {
			return "", false // two: which one answers is not known
		}
		mounts, err := run(ctx, nil, "docker", "inspect", "-f", "{{range .Mounts}}{{println .Destination}}{{println .Source}}{{end}}", name)
		if err != nil {
			return "", false
		}
		return throughMounts(strings.Split(string(mounts), "\n"), dir)
	}
	noContainer := err == nil || errors.Is(err, exec.ErrNotFound)
	if _, err := os.Stat(dir); err != nil && !(noContainer && errors.Is(err, fs.ErrPermission)) {
		return "", false
	}
	return dir, true
}

// throughMounts is dir of a container on the computer that runs it. mounts are, in turn, where the container has each
// one and where it is outside.
func throughMounts(mounts []string, dir string) (string, bool) {
	dir = strings.TrimSpace(dir)
	if !strings.HasPrefix(dir, "/") {
		return "", false
	}
	dir = path.Clean(dir)
	inside, outside := "", ""
	for i := 0; i+1 < len(mounts); i += 2 {
		at, from := strings.TrimSpace(mounts[i]), strings.TrimSpace(mounts[i+1])
		if !strings.HasPrefix(at, "/") || from == "" {
			continue
		}
		at = path.Clean(at)
		if len(at) < len(inside) || dir != at && !strings.HasPrefix(dir, strings.TrimSuffix(at, "/")+"/") {
			continue
		}
		inside, outside = at, from
	}
	if inside == "" {
		return "", false
	}
	rel := strings.TrimPrefix(strings.TrimPrefix(dir, inside), "/")
	return filepath.Join(outside, filepath.FromSlash(rel)), true
}
