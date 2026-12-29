package codexapptest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

// Registry connects the checks to a fresh node's actual registry. All competing
// writes, including policy updates, go through the same entry points as a scan.
type Registry struct {
	Register  func(string, string, string, bool, func(string) (os.FileInfo, error)) string
	Start     func(string, string, string) string
	Block     func([]string)
	Configure func(proto.CodexConfig)
	Inventory func() proto.CodexConfig
	Lookup    func(string) (string, bool)
}

const historyThread = "50923456-1000-4000-8000-000000000001"

// CheckRegistrationModel generates a schedule across the two file reads of
// each comparison, including retries. File numbers are independent version
// ranks. The model never calls the production path chooser or identity hash.
func CheckRegistrationModel(t *testing.T, newRegistry func(string) Registry) {
	t.Helper()
	t.Setenv("CODEX_HOME", "")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "work")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var paths [16]string
	for i := range paths {
		// Reverse lexical order so accidentally ordering by filename is visible.
		paths[i] = filepath.Join(dir, fmt.Sprintf("%02d.jsonl", len(paths)-i))
		if err := os.WriteFile(paths[i], nil, 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Unix(1700000000+60*int64(i), 0)
		if err := os.Chtimes(paths[i], at, at); err != nil {
			t.Fatal(err)
		}
	}
	rapid.Check(t, func(rt *rapid.T) {
		r := newRegistry(root)
		write := func(rank int) string { return r.Register(dir, historyThread, paths[rank], false, os.Stat) }
		id := write(0)
		if id == "" || id == historyThread {
			rt.Fatal("expected a scoped initial source")
		}
		// Odd candidates never equal an even competing write, so each changed
		// snapshot has to be compared again. Intervene at either stat.
		candidate := 2*rapid.IntRange(0, 7).Draw(rt, "candidate") + 1
		// A fresh key has no incumbent to stat. Exercise that path independently,
		// before using controlled file reads for the known-key schedule.
		checkFirstWriters(rt, newRegistry(root), root, dir, id, paths[:], candidate)
		assistant := rapid.Bool().Draw(rt, "assistant")
		rounds := rapid.IntRange(0, 4).Draw(rt, "retries")
		end := rapid.SampledFrom([]string{"keep", "block", "prune", "rebind", "replace"}).Draw(rt, "end")
		rank, steps := 0, 0
		apply := func() {
			if steps < rounds {
				switch rapid.IntRange(0, 2).Draw(rt, "update") {
				case 0: // a strictly newer writer
					rank += 2
					if write(rank) != id {
						rt.Fatal("competing registration changed identity")
					}
				case 1: // policy changed, home remains eligible
					r.Block([]string{filepath.Join(root, fmt.Sprintf("other-%d", steps))})
				case 2: // remove and re-admit the same key with different history
					r.Block([]string{dir})
					r.Block(nil)
					replacement := 2 * rapid.IntRange(0, 3).Draw(rt, "replacement")
					if replacement == rank {
						replacement ^= 2
					}
					rank = replacement
					if write(rank) != id {
						rt.Fatal("lost re-admitted source")
					}
				}
				return
			}
			if end == "keep" {
				return
			}
			r.Block([]string{dir})
			if end != "block" {
				r.Block(nil)
			}
			if end == "rebind" {
				// LegacyHome may change only after all threads have been removed.
				r.Configure(proto.CodexConfig{LegacyHome: dir})
				if write(0) != historyThread {
					rt.Fatal("new legacy home did not own the raw ID")
				}
			}
			if end == "replace" {
				// Re-admitting an identical version is allowed. The model checks the
				// winning path and identity, not the number of retries in that case.
				rank = 2 * rapid.IntRange(0, 7).Draw(rt, "final writer")
				if write(rank) != id {
					rt.Fatal("replacement did not register")
				}
			}
		}
		// Run the pending registration on a separate goroutine. The test
		// chooses a boundary and completes the competing operation there.
		positions := rapid.SliceOfN(rapid.Bool(), rounds+1, rounds+1).Draw(rt, "pause on candidate")
		paused, resume := make(chan struct{}), make(chan struct{})
		done := make(chan string, 1)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		abort := ctx.Done()
		go func() {
			comparison := 0
			done <- r.Register(dir, historyThread, paths[candidate], assistant, func(p string) (os.FileInfo, error) {
				onCandidate := p == paths[candidate]
				if comparison < len(positions) && onCandidate == positions[comparison] {
					select {
					case paused <- struct{}{}:
					case <-abort:
					}
					select {
					case <-resume:
					case <-abort:
					}
				}
				if onCandidate {
					comparison++
				}
				return os.Stat(p)
			})
		}()
		var got string
	run:
		for {
			select {
			case <-paused:
				apply()
				steps++
				select {
				case resume <- struct{}{}:
				case <-abort:
					rt.Fatal("registration held the lock across stat")
				}
			case got = <-done:
				break run
			case <-abort:
				rt.Fatal("registration did not finish")
			}
		}
		if steps != len(positions) {
			rt.Fatalf("completed %d of %d scheduled interventions", steps, len(positions))
		}
		path, present := r.Lookup(id)
		if end == "keep" || end == "replace" {
			if got != id || !present || path != paths[max(rank, candidate)] {
				rt.Fatalf("writer=%d candidate=%d got %q %q", rank, candidate, got, path)
			}
		} else if got != "" || present {
			rt.Fatalf("late registration restored a pruned key: %q %q", got, path)
		}
		if end == "rebind" {
			if raw, ok := r.Lookup(historyThread); !ok || raw != paths[0] {
				rt.Fatal("late registration overwrote the new legacy thread")
			}
		}
		if slices.Contains(r.Inventory().Homes, dir) != (end == "rebind" || assistant && got != "") {
			rt.Fatal("published a home separately from its source")
		}
	})
}

// checkFirstWriters starts two registrations of an absent key and a directory
// change together. The oracle holds for every order: a block removes both, or
// both must agree on the single home identity and the newer version must win.
func checkFirstWriters(rt *rapid.T, r Registry, root, dir, scoped string, paths []string, candidate int) {
	r.Block([]string{filepath.Join(root, "unrelated")})
	change := rapid.SampledFrom([]string{"writer", "block", "legacy"}).Draw(rt, "first writer race")
	other := 2 * rapid.IntRange(0, 7).Draw(rt, "other first writer")
	start, ids := make(chan struct{}), make(chan string, 2)
	for i, rank := range []int{candidate, other} {
		go func() {
			<-start
			ids <- r.Register(dir, historyThread, paths[rank], i == 0, os.Stat)
		}()
	}
	close(start)
	switch change {
	case "block":
		r.Block([]string{dir})
	case "legacy":
		r.Configure(proto.CodexConfig{LegacyHome: dir})
	}
	first, second := <-ids, <-ids
	cfg := r.Inventory()
	hasHome := slices.Contains(cfg.Homes, dir)
	if change == "block" {
		if _, ok := r.Lookup(scoped); ok || hasHome {
			rt.Fatal("a fresh writer restored a blocked source or home")
		}
		return
	}
	want, absent := scoped, historyThread
	if cfg.LegacyHome == dir {
		want, absent = historyThread, scoped
	}
	path, present := r.Lookup(want)
	_, duplicate := r.Lookup(absent)
	if first != want || second != want || !present || duplicate || !hasHome || path != paths[max(candidate, other)] {
		rt.Fatalf("first writer race: ids=%q/%q want=%q path=%q present=%t duplicate=%t home=%t",
			first, second, want, path, present, duplicate, hasHome)
	}
}
