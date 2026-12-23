package hostpressure

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/extension/hostpressure/pressurewire"
)

// The snapshot file is for processes on the same machine that have no credentials, such as a host backup that
// waits while the foreground is busy (docs/operations/runtime-layout.md). Its contract, which those readers check
// with O_NOFOLLOW, is:
//
//   - It is replaced, never edited: each sample is written to a new temporary file in the same directory (created
//     exclusively, so never through a symlink), set to 0600, closed and renamed over the target. A reader therefore
//     always sees one complete compact JSON document in a regular, single-link, 0600 file that is no symlink.
//   - It stays well under MaxSnapshotBytes, and its sampled_at / sampled_at_unix are at most SampleEvery old while
//     the sampler runs (a reader treats an older file as no signal).
//   - It is not synced to disk: it describes the present, and a crash leaves either the previous or the new file.

const (
	// EnvSnapshot moves the file (an absolute path) or switches it off ("off").
	EnvSnapshot = "PERSONA_HEAVY_DISK_PRESSURE"
	// MaxSnapshotBytes bounds the file; a larger document is not written.
	MaxSnapshotBytes = 16 << 10
	// SampleEvery is how often the sampler reads and the file is replaced.
	SampleEvery = time.Second
)

// SnapshotPath is where the file goes: pressurewire.SnapshotName in runtimeDir, the override when it is an absolute
// path, or "" (no file) when the override switches it off or names no usable path.
func SnapshotPath(runtimeDir, override string) string {
	override = strings.TrimSpace(override)
	switch {
	case snapshotOff(override):
		return ""
	case override == "":
		if runtimeDir == "" {
			return ""
		}
		return filepath.Join(runtimeDir, pressurewire.SnapshotName)
	case !filepath.IsAbs(override):
		return ""
	}
	return filepath.Clean(override)
}

func snapshotOff(override string) bool {
	switch strings.ToLower(strings.TrimSpace(override)) {
	case "off", "0", "false", "no":
		return true
	}
	return false
}

// writeSnapshot replaces path with snap (see the contract above).
func writeSnapshot(path string, snap pressurewire.Snapshot) error {
	body, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	body = append(body, '\n')
	if len(body) > MaxSnapshotBytes {
		return fmt.Errorf("pressure snapshot is %d bytes, over %d", len(body), MaxSnapshotBytes)
	}
	f, err := os.CreateTemp(filepath.Dir(path), tempPrefix(path)+"*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	done := false
	defer func() {
		if !done {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	if _, err := f.Write(body); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	done = true
	return nil
}

// tempPrefix is the name this process's temporary files for path start with. It carries the process id, so while
// an old and a new Manager overlap during a cutover neither removes the other's temporary file mid-write.
func tempPrefix(path string) string {
	return filepath.Base(path) + ".tmp-" + strconv.Itoa(os.Getpid()) + "-"
}

// removeTemporaries removes what an interrupted write of this process left next to path: regular files with its
// temporary prefix (another process's are left alone).
func removeTemporaries(path string) {
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(path), globEscape(tempPrefix(path))+"*"))
	for _, m := range matches {
		if fi, err := os.Lstat(m); err == nil && fi.Mode().IsRegular() {
			_ = os.Remove(m)
		}
	}
}

func globEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(s)
}

// options configure start. Tests set the seams: the sources, the clock, the ticks (instead of a SampleEvery ticker)
// and a callback after each step.
type options struct {
	runtimeDir string // the snapshot file's default directory ("" with no override: no file)
	override   string // EnvSnapshot's value
	src        *sources
	logf       func(string, ...any)
	now        func() time.Time
	ticks      <-chan time.Time
	stepped    func(pressurewire.Snapshot, error)
}

// Running is a started sampler.
type Running struct {
	path   string
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

// Start installs a sampler for this process (Current, host.pressure) and runs it until ctx ends or Stop, sampling
// every SampleEvery and replacing the snapshot file at SnapshotPath(runtimeDir, override) when there is one. A write
// that fails is logged once, and again when writing works again; the sampling goes on either way.
func Start(ctx context.Context, runtimeDir, override string, logf func(string, ...any)) *Running {
	return start(ctx, options{runtimeDir: runtimeDir, override: override, logf: logf})
}

func start(ctx context.Context, o options) *Running {
	src := localSources()
	if o.src != nil {
		src = *o.src
	}
	now := o.now
	if now == nil {
		now = time.Now
	}
	logf := o.logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	s := newSampler(src)
	undo := Install(s)
	ctx, cancel := context.WithCancel(ctx)
	r := &Running{path: SnapshotPath(o.runtimeDir, o.override), cancel: cancel, done: make(chan struct{})}
	if r.path == "" && strings.TrimSpace(o.override) != "" && !snapshotOff(o.override) {
		logf("host pressure: %s is neither an absolute path nor off; no snapshot file", EnvSnapshot)
	}
	ticks := o.ticks
	var ticker *time.Ticker
	if ticks == nil {
		ticker = time.NewTicker(SampleEvery)
		ticks = ticker.C
	}
	go func() {
		defer close(r.done)
		defer undo()
		if ticker != nil {
			defer ticker.Stop()
		}
		if r.path != "" {
			defer removeTemporaries(r.path)
		}
		failing := false
		step := func() {
			snap := s.Sample(now())
			var err error
			if r.path != "" {
				err = writeSnapshot(r.path, snap)
				switch {
				case err != nil && !failing:
					logf("host pressure: snapshot file not written: %v", err)
				case err == nil && failing:
					logf("host pressure: snapshot file written again")
				}
				failing = err != nil
			}
			if o.stepped != nil {
				o.stepped(snap, err)
			}
		}
		step()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticks:
				if ctx.Err() != nil {
					return
				}
				step()
			}
		}
	}()
	return r
}

// Path is the snapshot file the sampler replaces ("" for none).
func (r *Running) Path() string { return r.path }

// Stop ends the sampler and waits for it: no goroutine stays, the process's sampler is uninstalled and temporary
// files are removed. The last snapshot file stays; its timestamp ages, which readers take as no signal. Stop may be
// called more than once.
func (r *Running) Stop() {
	r.once.Do(r.cancel)
	<-r.done
}
