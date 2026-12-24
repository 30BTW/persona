package todopush_test

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todopush"
)

// changed and changedAll are what every write of the test goes by, changedAll also by a function of its own.
func changed(w *todopush.Writes) { w.Up("changed", "changedAll") }
func changedAll(w *todopush.Writes) {
	func() { changed(w) }()
}

func here() int {
	_, _, line, _ := runtime.Caller(1)
	return line
}

func closeTask(w *todopush.Writes) (line int) {
	line = here() + 1
	changedAll(w)
	return line
}

func renameTask(w *todopush.Writes) (line int) {
	line = here() + 1
	changed(w)
	return line
}

// Every ten minutes one line says how often each place in the code wrote: the one before the functions every write goes
// by, and its caller.
func TestWritersAreCountedByPlace(t *testing.T) {
	var w todopush.Writes
	var lines []string
	logf := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	at := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	if w.Load() != 0 {
		t.Fatalf("a number before the first write: %d", w.Load())
	}
	w.LogWriters(at, logf)
	renamedBy := here() + 1
	renamed := renameTask(&w)
	first := w.Load()
	closed, closedBy := 0, 0
	for range 3 {
		closedBy = here() + 1
		closed = closeTask(&w)
	}
	if n := w.Load() - first; n != 3 {
		t.Fatalf("three writes moved the number by %d", n)
	}
	w.LogWriters(at.Add(10*time.Minute-time.Second), logf)
	if len(lines) != 0 {
		t.Fatalf("a line before its time: %q", lines)
	}
	w.LogWriters(at.Add(10*time.Minute), logf)
	w.LogWriters(at.Add(time.Hour), logf) // nothing was written since
	want := fmt.Sprintf("INFO to-do list writes: 4 in 10m0s writes_test.go:%d<writes_test.go:%d=3 writes_test.go:%d<writes_test.go:%d=1", closed, closedBy, renamed, renamedBy)
	if len(lines) != 1 || lines[0] != want {
		t.Errorf("lines %q, want one: %s", lines, want)
	}
}

// A line names the twenty places that wrote most, and says how many it leaves out.
func TestWritersLineIsBounded(t *testing.T) {
	var w todopush.Writes
	at := time.Now()
	w.LogWriters(at, t.Logf)
	for _, fromALineOfItsOwn := range []func(){
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
		func() { renameTask(&w) },
	} {
		fromALineOfItsOwn()
	}
	renameTask(&w)
	renameTask(&w)
	var line string
	w.LogWriters(at.Add(time.Hour), func(format string, args ...any) { line = fmt.Sprintf(format, args...) })
	if strings.Count(line, "<") != 20 || !strings.HasSuffix(line, " and 4 other places") || !strings.HasPrefix(line, "INFO to-do list writes: 24 in 1h0m0s ") {
		t.Errorf("line %q", line)
	}
}

// Writes may come from many goroutines at once; none is lost.
func TestWritesAtOnce(t *testing.T) {
	var w todopush.Writes
	at := time.Now()
	w.LogWriters(at, t.Logf)
	changed(&w)
	first := w.Load()
	var all sync.WaitGroup
	for range 50 {
		all.Go(func() {
			closeTask(&w)
			w.LogWriters(at, t.Logf)
		})
	}
	all.Wait()
	if n := w.Load() - first; n != 50 {
		t.Errorf("%d writes were counted, want 50", n)
	}
	var line string
	w.LogWriters(at.Add(time.Hour), func(format string, args ...any) { line = fmt.Sprintf(format, args...) })
	if !strings.HasPrefix(line, "INFO to-do list writes: 51 in ") || !strings.Contains(line, "=50") {
		t.Errorf("the places of 51 writes: %q", line)
	}
}
