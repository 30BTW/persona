package herdrcore

import (
	"fmt"
	"io"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"
)

// observedScreen emulates arbitrary PTY output once on the node. Mobile clients
// receive only SGR/text, clear and cursor positioning, as on classic herdr.
type observedScreen struct {
	vt      *vt.Emulator
	ready   bool
	drained chan struct{}
}

func validGrid(w, h int) bool { return w > 0 && h > 0 && w <= 4096 && h <= 4096 && w*h <= 1<<20 }

func newObservedScreen(w, h int) *observedScreen {
	s := &observedScreen{vt: vt.NewEmulator(w, h), drained: make(chan struct{})}
	// Queries can synchronously produce terminal replies. Drain them locally:
	// observers must never answer a query or count as typing at the computer.
	go func() { defer close(s.drained); _, _ = io.Copy(io.Discard, s.vt) }()
	for _, final := range []byte{'h', 'l'} {
		s.vt.RegisterCsiHandler(ansi.Command('?', 0, final), func(params ansi.Params) bool {
			mode, _, _ := params.Param(0, 0)
			if mode != 9001 {
				return false
			}
			// herdr-core's first_paint appends the Win32 input-mode state AFTER
			// the complete grid. This also works when the paint spans DATA chunks.
			s.ready = true
			return true
		})
	}
	return s
}

func (s *observedScreen) close()          { _ = s.vt.Close(); <-s.drained }
func (s *observedScreen) write(b []byte)  { _, _ = s.vt.Write(b) }
func (s *observedScreen) resize(w, h int) { s.ready = false; s.vt.Resize(w, h) }
func (s *observedScreen) ansi() string {
	return strings.ReplaceAll(strings.TrimRight(s.vt.Render(), "\n"), "\n", "\r\n") + "\x1b[0m"
}

func (s *observedScreen) redraw() string {
	p := s.vt.CursorPosition()
	visibility := "\x1b[?25h"
	if s.vt.CursorHidden() {
		visibility = "\x1b[?25l"
	}
	return "\x1b[0m\x1b[2J\x1b[H" + s.ansi() + fmt.Sprintf("\x1b[%d;%dH", p.Y+1, p.X+1) + visibility
}
