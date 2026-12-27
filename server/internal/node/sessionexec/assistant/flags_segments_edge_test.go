package assistant

import (
	"os"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestTUIArgsInlinePrintFlagsAndDoubleDash(t *testing.T) {
	in := []string{
		"--print=true",
		"--input-format=stream-json",
		"--output-format=stream-json",
		"--verbose=true",
		"--include-partial-messages=true",
		"--model", "opus",
		"--", "-p", "--output-format", "stream-json",
	}
	got := TUIArgs(in)
	want := []string{"--model", "opus", "--", "-p", "--output-format", "stream-json"}
	if !slices.Equal(got, want) {
		t.Fatalf("TUIArgs(%v) = %v, want %v", in, got, want)
	}
}

func TestWithStartModesInlineFlagsAndDoubleDash(t *testing.T) {
	in := []string{"--permission-mode=plan", "--effort=high", "--model", "opus"}
	got := WithStartModes(in, "acceptEdits", "medium")
	if !slices.Equal(got, in) {
		t.Fatalf("WithStartModes duplicated inline flags: got %v, want %v", got, in)
	}

	withSep := []string{"--model", "opus", "--", "--permission-mode", "plan"}
	gotSep := WithStartModes(withSep, "acceptEdits", "high")
	wantSep := []string{"--model", "opus", "--permission-mode", "acceptEdits", "--effort", "high", "--", "--permission-mode", "plan"}
	if !slices.Equal(gotSep, wantSep) {
		t.Fatalf("WithStartModes(--) = %v, want %v", gotSep, wantSep)
	}
}

func TestPrivateMCPFlagsInlineFormAndDoubleDash(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	_ = assistantMCPTestCache(t)

	in := []string{"--model", "opus", "--mcp-config=" + windowsMCPJSON, "--", "--mcp-config", "literal"}
	got, cleanup, err := PrivateMCPFlags(in)
	defer cleanup()
	if err != nil {
		t.Fatalf("PrivateMCPFlags(inline) error: %v", err)
	}
	if len(got) != len(in) || !strings.HasPrefix(got[2], "--mcp-config=") {
		t.Fatalf("PrivateMCPFlags(inline) = %v, want inline rewritten flag", got)
	}
	path := strings.TrimPrefix(got[2], "--mcp-config=")
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != windowsMCPJSON {
		t.Fatalf("private file bytes = (%q, %v), want exact JSON", string(raw), err)
	}
	if !slices.Equal(got[3:], []string{"--", "--mcp-config", "literal"}) {
		t.Fatalf("post-dashdash args mutated: %v", got[3:])
	}
	cleanup()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("cleanup did not remove %q: %v", path, err)
	}

	// --mcp-config after "--" must not be treated as a flag.
	if flags, c2, err := PrivateMCPFlags([]string{"--", "--mcp-config", windowsMCPJSON}); err == nil || flags != nil {
		c2()
		t.Fatalf("PrivateMCPFlags(after --) unexpectedly succeeded: %v", flags)
	}
}

func TestSegmentsReleaseIdempotent(t *testing.T) {
	var s Segments
	done, ok := s.Restore("seg1")
	if !ok {
		t.Fatal("initial Restore failed")
	}
	done()
	done() // second release must be a no-op, not drive active to -1

	retire, ok := s.Retire("seg1")
	if !ok {
		t.Fatal("Retire blocked after double Restore release (active corrupted)")
	}
	retire()
	retire() // second release must be a no-op, not drive active to +1

	retire2, ok := s.Retire("seg1")
	if !ok {
		t.Fatal("second Retire blocked after double Retire release (active corrupted)")
	}
	retire2()
}

func TestRapidSegmentsReservationStateMachineAndTUIArgs(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var s Segments
		type handle struct {
			release func()
			delta   int
			done    bool
		}
		var handles []*handle
		modelActive := 0

		steps := rapid.IntRange(1, 30).Draw(rt, "steps")
		for range steps {
			op := rapid.IntRange(0, 3).Draw(rt, "op")
			switch op {
			case 0: // Restore
				rel, ok := s.Restore("x")
				wantOK := modelActive >= 0
				if ok != wantOK {
					rt.Fatalf("Restore()=%v, want %v (modelActive=%d)", ok, wantOK, modelActive)
				}
				if ok {
					modelActive++
					handles = append(handles, &handle{release: rel, delta: 1})
				}
			case 1: // Retire
				rel, ok := s.Retire("x")
				wantOK := modelActive == 0
				if ok != wantOK {
					rt.Fatalf("Retire()=%v, want %v (modelActive=%d)", ok, wantOK, modelActive)
				}
				if ok {
					modelActive = -1
					handles = append(handles, &handle{release: rel, delta: -1})
				}
			case 2, 3: // Release (possibly duplicate)
				if len(handles) == 0 {
					continue
				}
				h := handles[rapid.IntRange(0, len(handles)-1).Draw(rt, "hidx")]
				h.release()
				if !h.done {
					h.done = true
					modelActive -= h.delta
				}
			}
		}
		for _, h := range handles {
			h.release()
			if !h.done {
				h.done = true
				modelActive -= h.delta
			}
		}
		if modelActive != 0 {
			rt.Fatalf("modelActive = %d, want 0", modelActive)
		}
		if rel, ok := s.Retire("x"); !ok {
			rt.Fatal("Retire failed after all handles released")
		} else {
			rel()
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		printToks := [][]string{
			{"-p"}, {"--print"}, {"--print=true"}, {"--verbose"}, {"--verbose=true"},
			{"--include-partial-messages"}, {"--input-format", "stream-json"},
			{"--input-format=stream-json"}, {"--output-format", "stream-json"},
			{"--output-format=stream-json"},
		}
		keepToks := [][]string{
			{"--model", "opus"}, {"--permission-mode=plan"}, {"--effort=high"}, {"--settings", "{}"},
		}
		var args []string
		n := rapid.IntRange(0, 8).Draw(rt, "n")
		for range n {
			if rapid.Bool().Draw(rt, "isPrint") {
				args = append(args, rapid.SampledFrom(printToks).Draw(rt, "pt")...)
			} else {
				args = append(args, rapid.SampledFrom(keepToks).Draw(rt, "kt")...)
			}
		}
		var tail []string
		if rapid.Bool().Draw(rt, "hasSep") {
			tail = []string{"--", "-p", "--output-format=stream-json"}
			args = append(args, tail...)
		}

		got := TUIArgs(WithStartModes(args, "acceptEdits", "medium"))
		sepIdx := slices.Index(got, "--")
		head := got
		if sepIdx >= 0 {
			head = got[:sepIdx]
			if !slices.Equal(got[sepIdx:], tail) {
				rt.Fatalf("tail after -- corrupted: got %v, want %v", got[sepIdx:], tail)
			}
		}
		for _, tok := range head {
			name, _, _ := strings.Cut(tok, "=")
			if _, isPrint := PrintOnlyFlags[name]; isPrint {
				rt.Fatalf("print-only flag %q leaked before -- in %v", tok, got)
			}
		}
	})
}
