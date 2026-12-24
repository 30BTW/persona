package todopush

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	writersEvery = 10 * time.Minute // how long LogWriters counts for one line
	writersNamed = 20               // the most places one line names
)

// Writes counts the writes that make the apps read the to-dos again, and where in the code they come from. Its number
// only goes up, from the time of the first write, so it is another one after a restart too. The zero Writes is ready.
type Writes struct {
	number atomic.Uint64
	seed   sync.Once

	mu     sync.Mutex
	since  time.Time
	places map[string]int
}

// Load is the number of the last write, 0 before the first.
func (w *Writes) Load() uint64 { return w.number.Load() }

// Up is one more write. It is counted for the place that made it: the first caller whose function is not one of through,
// the functions every write goes by, and that one's caller.
func (w *Writes) Up(through ...string) {
	// A millisecond seed keeps a persisted card mark comparable after restart and exact in JavaScript.
	w.seed.Do(func() { w.number.Store(uint64(time.Now().UnixMilli())) })
	w.number.Add(1)
	place := writer(through)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.places == nil {
		w.places = map[string]int{}
	}
	w.places[place]++
}

// writer is where in the code the write came from, as "file.go:line<file.go:line".
func writer(through []string) string {
	var pcs [24]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs[:])])
	var places []string
	for more := true; more && len(places) < 2; {
		var f runtime.Frame
		f, more = frames.Next()
		name := f.Function[strings.LastIndexByte(f.Function, '/')+1:]
		if parts := strings.Split(name, "."); len(places) == 0 && slices.ContainsFunc(parts, func(p string) bool { return slices.Contains(through, p) }) {
			continue
		}
		places = append(places, fmt.Sprintf("%s:%d", path.Base(f.File), f.Line))
	}
	return strings.Join(places, "<")
}

// LogWriters logs, at the first call ten minutes after its last line, where the writes since came from: the places in the
// code and their counts, the most frequent first, and nothing of what was written. At every other call it logs nothing.
func (w *Writes) LogWriters(now time.Time, logf func(string, ...any)) {
	w.mu.Lock()
	places, since := w.places, w.since
	due := !since.IsZero() && now.Sub(since) >= writersEvery && len(places) > 0
	if since.IsZero() || due {
		w.since = now
	}
	if due {
		w.places = nil
	}
	w.mu.Unlock()
	if due {
		logf("INFO to-do list writes: %s", writersLine(places, now.Sub(since)))
	}
}

// writersLine is how many writes came in took, and from where.
func writersLine(places map[string]int, took time.Duration) string {
	total, at := 0, slices.Collect(maps.Keys(places))
	for _, n := range places {
		total += n
	}
	slices.SortFunc(at, func(a, b string) int { return cmp.Or(places[b]-places[a], strings.Compare(a, b)) })
	line := fmt.Sprintf("%d in %s", total, took.Round(time.Second))
	for i, place := range at {
		if i == writersNamed {
			return line + fmt.Sprintf(" and %d other places", len(at)-i)
		}
		line += fmt.Sprintf(" %s=%d", place, places[place])
	}
	return line
}
