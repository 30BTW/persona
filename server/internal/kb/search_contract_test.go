package kb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestSearchBurstAdmission(t *testing.T) {
	t.Setenv("PERSONA_KB_SEARCH_SLOTS", "2")
	t.Setenv("PERSONA_KB_SEARCH_QUEUE", "16")
	synctest.Test(t, func(t *testing.T) {
		e, dir := tierTestEngine(t)
		tierWrite(t, dir, "docs/first.md", "needle first")
		tierWrite(t, dir, "docs/second.md", "needle second")
		gate := e.searchGateState()
		start := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(start) })
		defer unblock()
		entered := make(chan struct{}, 2)
		results := make(chan error, 18)
		for range 18 {
			go func() {
				// Announce each search once, independent of how many candidate
				// filters run concurrently within that search.
				var once sync.Once
				hits, err := e.SearchFilteredContext(t.Context(), "needle", false, 10, func(string) bool {
					once.Do(func() {
						select {
						case entered <- struct{}{}:
						case <-start:
						}
					})
					<-start
					return false
				})
				if err == nil && len(hits) != 2 {
					err = fmt.Errorf("queued request returned %d hits", len(hits))
				}
				results <- err
			}()
		}
		for range 2 {
			select {
			case <-entered:
			case err := <-results:
				t.Fatalf("scan exited before reaching the barrier: %v", err)
			}
		}
		synctest.Wait()
		if gate.running != 2 || gate.waiting != 16 {
			t.Fatalf("running=%d waiting=%d", gate.running, gate.waiting)
		}
		for range 64 {
			hits, reason, _, err := e.SearchFilteredContextOutcome(WithBackgroundSearch(t.Context()), "needle", false, 10, nil)
			if hits != nil || !errors.Is(err, ErrSearchBusy) || reason != kbwire.SearchStopQueueFull {
				t.Fatalf("overload: %v %s %v", hits, reason, err)
			}
		}
		unblock()
		for range 18 {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
		if e.SearchActive() || gate.outstanding.Load() != 0 {
			t.Fatal("slot leak or concurrency exceeded")
		}
		hits, err := e.SearchFilteredContext(t.Context(), "needle", false, 10, nil)
		if err != nil || len(hits) != 2 {
			t.Fatalf("retry: %v %v", hits, err)
		}
	})
}

func TestSearchQueueBoundaries(t *testing.T) {
	t.Setenv("PERSONA_KB_SEARCH_SLOTS", "1")
	t.Setenv("PERSONA_KB_SEARCH_QUEUE", "1")
	t.Setenv("PERSONA_KB_SEARCH_WAIT_MS", "50")
	synctest.Test(t, func(t *testing.T) {
		e := &Engine{Store: &Store{Dir: t.TempDir()}}
		release, err := e.beginSearch(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { _, err := e.beginSearch(ctx); done <- err }()
		synctest.Wait()
		if _, err := e.beginSearch(t.Context()); !errors.Is(err, ErrSearchBusy) {
			t.Fatalf("full queue: %v", err)
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		stats := newSearchRunStats()
		_, err = e.beginSearch(contextWithSearchStats(t.Context(), stats))
		if !errors.Is(err, context.DeadlineExceeded) || searchMillis(&stats.waitSlotNS) != 50 || stats.scanNS.Load() != 0 {
			t.Fatalf("wait error=%v stats=%s", err, stats.slowLine(0, 0, "", ""))
		}
		release()
		if e.SearchActive() || e.searchGateState().outstanding.Load() != 0 {
			t.Fatal("canceled wait leaked capacity")
		}
	})
}

func TestSearchRequiredFolderFailures(t *testing.T) {
	for _, mode := range []string{"probe", "walk", "read"} {
		for _, query := range []string{"quartz", "absent"} {
			t.Run(mode+"/"+query, func(t *testing.T) {
				e, _, second := extraDirSearchFixture(t)
				tierWrite(t, e.Store.Dir, "docs/local.md", "quartz local")
				switch mode {
				case "probe":
					stubExtraDirProbe(t, func(dir string) error {
						if dir == second {
							return os.ErrPermission
						}
						return nil
					})
				case "walk":
					stubExtraDirProbe(t, func(dir string) error {
						if dir == second {
							return os.RemoveAll(dir)
						}
						return nil
					})
				case "read":
					old := extraDirWalkHook
					extraDirWalkHook = func(path string) {
						if path == filepath.Join(second, "second.md") {
							if err := os.Remove(path); err != nil {
								t.Fatal(err)
							}
						}
					}
					t.Cleanup(func() { extraDirWalkHook = old })
				}
				evidence := kbwire.ToolSearchEvidence{Hits: []kbwire.SearchCitation{{Path: "stale"}}}
				text, total, count, ids, limited, alias, partial, reason, _, err := e.SearchToolCoverage(t.Context(), query, "", false, 10, ToolSearchOptions{evidence: &evidence})
				if !errors.Is(err, ErrSearchIncomplete) || reason != kbwire.SearchStopIncomplete || text != "" || total != 0 || count != 0 || ids != nil || limited || alias || partial || len(evidence.Hits) != 0 {
					t.Fatalf("incomplete response %q %+v %s %v", text, evidence, reason, err)
				}
			})
		}
	}
}

func TestSearchProbeDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := &Engine{Store: &Store{Dir: t.TempDir()}, ExtraDirs: []string{"required"}}
		done := make(chan struct{})
		old := probeExtraDir
		probeExtraDir = func(string) error { <-done; return nil }
		defer func() { close(done); probeExtraDir = old }()
		start := time.Now()
		hits, err := e.SearchFilteredContext(t.Context(), "needle", false, 5, nil)
		if time.Since(start) != 2*time.Second || hits != nil || !errors.Is(err, ErrSearchIncomplete) {
			t.Fatalf("probe waited %v: %v %v", time.Since(start), hits, err)
		}
	})
}

func TestSearchCancellationAfterMatch(t *testing.T) {
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, "docs/local.md", "needle first\nneedle second\n")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	hits, reason, _, err := e.SearchFilteredContextOutcome(ctx, "needle", false, 10, nil, func(line string) bool {
		if strings.Contains(line, "second") {
			cancel()
		}
		return false
	})
	if !errors.Is(err, context.Canceled) || hits != nil || reason != kbwire.SearchStopCanceled {
		t.Fatalf("hits=%v stop=%s err=%v", hits, reason, err)
	}
}

func TestAgentSearchWorkLimitVersusPage(t *testing.T) {
	archive := t.TempDir()
	for i := range agentNoteMatches + 1 {
		slug := fmt.Sprintf("note-%02d", i)
		writeAgentBackgroundFixture(t, archive, KindProject, slug, fmt.Sprintf(`{"slug":%q}`, slug), "needle")
		tierWrite(t, archive, filepath.Join(KindProject, slug, agentNoteFile), "needle")
	}
	notes, limited, err := SearchAgentNotes(t.Context(), archive, "", "needle")
	if err != nil || !limited || len(notes) != agentNoteMatches {
		t.Fatalf("note cap: %d %v %v", len(notes), limited, err)
	}
	bg, limited, err := SearchAgentBackground(t.Context(), archive, "", "needle")
	if err != nil || !limited || len(bg) != agentNoteMatches {
		t.Fatalf("background cap: %d %v %v", len(bg), limited, err)
	}
	for i := range agentNoteEntries + 1 {
		tierWrite(t, archive, fmt.Sprintf("topics/row-%04d", i), "")
	}
	notes, limited, err = SearchAgentNotes(t.Context(), archive, "", "needle")
	if !errors.Is(err, ErrSearchIncomplete) || limited || notes != nil {
		t.Fatalf("note scan: %v %v %v", notes, limited, err)
	}
	bg, limited, err = SearchAgentBackground(t.Context(), archive, "", "needle")
	if !errors.Is(err, ErrSearchIncomplete) || limited || bg != nil {
		t.Fatalf("background scan: %v %v %v", bg, limited, err)
	}
}

func TestSearchMissingArchiveFails(t *testing.T) {
	e, dir := tierTestEngine(t)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if hits, err := e.SearchFilteredContext(t.Context(), "needle", false, 10, nil); hits != nil || !errors.Is(err, ErrSearchIncomplete) {
		t.Fatalf("line search %v %v", hits, err)
	}
	if hits, reason, _ := e.FindContextOutcome(t.Context(), "needle", 10); hits != nil || reason != kbwire.SearchStopIncomplete {
		t.Fatalf("ranked search %v %s", hits, reason)
	}
	if text, _, _, _, _, partial, err := e.SearchCoverageContext(t.Context(), "needle", "", false, 10, nil); text != "" || partial || !errors.Is(err, ErrSearchIncomplete) {
		t.Fatalf("tool search %q %v", text, err)
	}
}

func TestSearchInitiallyAbsentReadOnlyRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "archive")
	st, err := OpenReadOnly(root)
	if err != nil {
		t.Fatal(err)
	}
	extra := t.TempDir()
	tierWrite(t, extra, "one.md", "needle")
	e := &Engine{Store: st, ExtraDirs: []string{extra}}
	search := func() (string, error) {
		text, _, _, _, _, _, err := e.SearchCoverageContext(t.Context(), "needle", "", false, 10, nil)
		return text, err
	}
	if text, err := search(); err != nil || !strings.Contains(text, "one.md") {
		t.Fatalf("initially absent archive: %q %v", text, err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("search created the archive")
	}
	tierWrite(t, root, "docs/two.md", "needle")
	if text, err := search(); err != nil || !strings.Contains(text, "one.md") || !strings.Contains(text, "two.md") {
		t.Fatalf("available archive: %q %v", text, err)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if text, err := search(); !errors.Is(err, ErrSearchIncomplete) || text != "" {
		t.Fatalf("lost archive: %q %v", text, err)
	}
}
