package transcript

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/proto"
)

// The cold prefix scans: the user input index (navigation.go) and the turn highlights (timeline_highlights.go) of a
// big file opened cold need lines 1..base, which the page cache has not parsed. A scan decodes every one of them: on a
// transcript of a few GB that takes minutes, longer than a hub call waits (#28382). Run under File.mu and with the
// request's context, it held every other read of the session (pages, catch-up, watch, info) for as long as the
// request lived, and a request the hub gave up on threw away what it had read, so the next one started over from
// line 1 and the scan never finished.
//
// So a scan runs outside File.mu, on its own goroutine, and once started it reads to the end of the prefix whether or
// not anyone still waits: a request waits for it only until its own context ends and leaves it running, and the next
// request finds it further on or done. It reads only what it captured when it started (the file's path, inode,
// generation and window, and a copy of what the File's branch tree keeps across a rebuild) and keeps what it builds to
// itself, the cold lines' branch tree included: building that tree is most of the work on a big file. The File takes
// the result under File.mu, briefly, adding the lines it parsed itself to the tree, and only while the file is still
// the version scanned, its parsed window has not moved and its tree keeps what it kept: otherwise the scan starts again.
// A File read again from the start (rewritten, replaced, rewound) or parsed to its first line stops and drops its
// scans.

// The projection a cold prefix scan builds: the user inputs, or the turn highlights (a scan's highlights).
const (
	coldScanInputs     = false
	coldScanHighlights = true
)

// coldScanChunk is how many lines a scan reads between looks at whether it was stopped.
const coldScanChunk = 512

// errColdScanStopped: the File dropped the scan before it finished (the file it read is not the File's any more).
var errColdScanStopped = errors.New("transcript: cold scan stopped")

// errColdScanChanged: the file under the path is not the one the scan started on.
var errColdScanChanged = errors.New("transcript changed during navigation read")

// coldScanLineHook, when set (tests), is called for every line a cold prefix scan visits.
var coldScanLineHook atomic.Pointer[func(highlights bool, seq int)]

func coldScanLine(highlights bool, seq int) {
	if h := coldScanLineHook.Load(); h != nil {
		(*h)(highlights, seq)
	}
}

// coldScan is one scan of lines 1..end of a version of a File's transcript.
type coldScan struct {
	highlights bool
	// The version scanned: the File installs the result only while these are still its own.
	path string
	ino  uint64
	gen  int
	win  *window
	end  int
	// withTree: the scan builds the branch tree of the lines it reads, to install the File's tree (the other
	// projection had not installed it when this one started). kept is what the File's tree kept across a rebuild then.
	withTree bool
	kept     branchTree

	stop atomic.Bool   // set by the File that dropped the scan
	done chan struct{} // closed when the scan ends: read through, stopped or failed

	// Built by the scan's goroutine only; read by the File only after done is closed.
	meta   Meta
	tree   *branchTree // the cold lines' branches, from kept (withTree)
	inputs []inputGroup
	events []highlightEvent
	err    error
}

// coldScanSlot is where the File keeps its scan of the projection (highlights or inputs). Callers hold f.mu.
func (f *File) coldScanSlot(highlights bool) **coldScan {
	if highlights {
		return &f.highlightScan
	}
	return &f.inputScan
}

// coldStructureInstalled says the projection is installed. Callers hold f.mu.
func (f *File) coldStructureInstalled(highlights bool) bool {
	if highlights {
		return f.coldHighlights != nil
	}
	return f.coldInputs != nil
}

// coldTreeInstalled says the other projection already installed the cold lines' branch records in the File's tree.
// Callers hold f.mu.
func (f *File) coldTreeInstalled(highlights bool) bool {
	if highlights {
		return f.coldInputs != nil
	}
	return f.coldHighlights != nil
}

// ensureColdStructure installs the projection for lines 1..f.base, starting the scan or joining the one
// under way. f.mu is released while it waits for the scan and held again when it returns. It returns ctx's error when
// ctx ends first: the scan goes on. Callers hold f.mu.
func (f *File) ensureColdStructure(ctx context.Context, highlights bool) error {
	for {
		if err := ctx.Err(); err != nil || f.base == 0 || f.coldStructureInstalled(highlights) {
			return err
		}
		s := f.coldScanFor(highlights)
		f.mu.Unlock()
		var err error
		select {
		case <-s.done:
		case <-ctx.Done():
			err = ctx.Err()
		}
		f.mu.Lock()
		if err != nil {
			return err
		}
		if err := f.installColdScan(s); err != nil {
			return err
		}
	}
}

// coldScanFor is the File's scan of the projection for the version it reads now, started when there is none. Callers hold f.mu.
func (f *File) coldScanFor(highlights bool) *coldScan {
	slot := f.coldScanSlot(highlights)
	if s := *slot; s != nil {
		if s.of(f) {
			return s
		}
		s.stop.Store(true)
	}
	s := &coldScan{
		highlights: highlights, path: f.Path, ino: f.ino, gen: f.gen, win: f.win, end: f.base,
		withTree: !f.coldTreeInstalled(highlights),
		meta:     Meta{Sidechain: f.meta.Sidechain, Codex: f.win.codex},
		done:     make(chan struct{}),
	}
	if s.withTree {
		s.kept = f.tree.keptCopy()
		tree := f.tree.keptCopy()
		s.tree = &tree
	}
	*slot = s
	go s.run()
	return s
}

// of says s scans the version of the file f reads now. Callers hold f.mu.
func (s *coldScan) of(f *File) bool {
	return s.ino == f.ino && s.gen == f.gen && s.win == f.win && f.win != nil && f.base <= s.end
}

// dropColdScans stops the File's scans: what they read is not the File's any more, or not needed. Callers hold f.mu.
func (f *File) dropColdScans() {
	for _, slot := range []**coldScan{&f.inputScan, &f.highlightScan} {
		if s := *slot; s != nil {
			s.stop.Store(true)
			*slot = nil
		}
	}
}

// installColdScan takes a finished scan's result into the File, when the file is still the version scanned and the
// projection is still missing; otherwise it drops the scan and the caller's loop starts another for the version read
// now. A scan that failed reading reports its error. Callers hold f.mu: what it does under it is adding the File's
// own lines to the tree the scan built, which is what the cold prefix scan did after its lines before (#20752).
func (f *File) installColdScan(s *coldScan) error {
	slot := f.coldScanSlot(s.highlights)
	if *slot == s {
		*slot = nil
	}
	switch {
	case errors.Is(s.err, errColdScanStopped):
		return nil
	case s.err != nil:
		return s.err
	case !s.of(f) || f.base == 0 || f.coldStructureInstalled(s.highlights):
		return nil
	}
	if !f.coldTreeInstalled(s.highlights) {
		// The tree the scan built is for lines 1..end under the roots and marks the File's tree had when it started.
		// An older page parsed meanwhile moved f.base back and put lines it covers in f.tree too, and a rewind or a
		// withdrawal changed what the tree keeps: either way it does not fit, and the scan starts again.
		if !s.withTree || f.base != s.end || !f.tree.sameKept(s.kept) {
			return nil
		}
		tree := s.tree
		if f.tree != nil {
			for _, rec := range f.tree.recs {
				tree.add(rec)
			}
		}
		f.items = withoutLines(f.items, tree.hidden)
		tree.syncWithdrawn(f.items)
		tree.flips = nil
		f.tree = tree
	}
	if s.highlights {
		f.coldHighlights = &coldHighlightStructure{events: s.events}
	} else {
		f.coldInputs = &coldInputStructure{inputs: s.inputs}
	}
	return nil
}

// run reads lines 1..end and builds the projection, outside File.mu.
func (s *coldScan) run() {
	defer close(s.done)
	fh, err := openTranscript(s.path)
	if err != nil {
		s.err = err
		return
	}
	defer fh.Close()
	st, err := statOpenedTranscript(fh)
	if err == nil && ((s.ino != 0 && inode(st) != s.ino) || st.Size() < s.win.starts[s.end]) {
		err = errColdScanChanged
	}
	if err != nil {
		s.err = err
		return
	}
	visit := s.visitInput
	if s.highlights {
		visit = s.visitHighlight
	}
	for first := 1; first <= s.end; first += coldScanChunk {
		if s.stop.Load() {
			s.err = errColdScanStopped
			return
		}
		if err := readNavigationLines(context.Background(), fh, s.win, first, min(first+coldScanChunk-1, s.end), visit); err != nil {
			s.err = err
			return
		}
	}
}

// keepTree adds the line just decoded to the scan's branch tree.
func (s *coldScan) keepTree(items []proto.Item) {
	if tl := s.meta.tree; s.withTree && tl.uuid != "" && !tl.sidechain && !s.meta.Sidechain && !s.meta.Codex {
		s.tree.add(tl.rec(items))
	}
	s.meta.tree = treeLine{}
}

func (s *coldScan) visitInput(seq int, line []byte) {
	coldScanLine(coldScanInputs, seq)
	items := navigationInputLine(seq, line, &s.meta)
	s.keepTree(items)
	for i := range items {
		if items[i].Role == "user" && items[i].Kind == proto.KindText {
			items[i] = LightItem(items[i])
		}
	}
	s.inputs = append(s.inputs, inputGroups(items, nil)...)
}

func (s *coldScan) visitHighlight(seq int, line []byte) {
	coldScanLine(coldScanHighlights, seq)
	items := navigationHighlightLine(seq, line, &s.meta)
	s.keepTree(items)
	for _, it := range items {
		s.events = append(s.events, extractHighlightEvent(it))
	}
}
