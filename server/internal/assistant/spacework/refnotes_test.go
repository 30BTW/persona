package spacework

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

type fakeRefReader struct {
	got  [][2]string
	rows map[[2]string]string
	err  error
}

func (f *fakeRefReader) ConversationSpacesByRefs(_ context.Context, refs [][2]string) (map[[2]string]string, error) {
	f.got = append(f.got[:0], refs...)
	if f.err != nil {
		return nil, f.err
	}
	out := map[[2]string]string{}
	for _, r := range refs {
		if sp, ok := f.rows[r]; ok {
			out[r] = sp
		}
	}
	return out, nil
}

func TestRefNotesCacheHitAndBatchLoad(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	cache := map[[2]string]string{{"server", "a"}: "health", {"box", "empty"}: ""}
	reader := &fakeRefReader{rows: map[[2]string]string{{"server", "b"}: "app"}}

	refs := [][2]string{{"server", "a"}, {"box", "empty"}, {"server", "b"}}
	got, err := RefNotes(ctx, refs, &cache, &mu, reader)
	if err != nil {
		t.Fatal(err)
	}
	if got[[2]string{"server", "a"}] != "health" || got[[2]string{"box", "empty"}] != "" || got[[2]string{"server", "b"}] != "app" {
		t.Fatalf("notes = %v", got)
	}
	// The two cached pairs must not be re-read; only the miss is batched.
	if len(reader.got) != 1 || reader.got[0] != [2]string{"server", "b"} {
		t.Fatalf("reader refs = %v, want only the miss", reader.got)
	}
	if cache[[2]string{"server", "b"}] != "app" {
		t.Fatalf("loaded row not merged into cache: %v", cache)
	}

	// A second call serves every pair from the cache and does not touch the reader again.
	got2, err := RefNotes(ctx, refs, &cache, &mu, reader)
	if err != nil || len(got2) != 3 {
		t.Fatalf("cached second read: %v %v", got2, err)
	}
	if len(reader.got) != 1 {
		t.Fatalf("reader called again on a warm cache: %v", reader.got)
	}
}

func TestRefNotesNilReaderAndEmpty(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var cache map[[2]string]string // lazy init must work
	got, err := RefNotes(ctx, [][2]string{{"server", "a"}}, &cache, &mu, nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("nil reader: %v %v", got, err)
	}
	got, err = RefNotes(ctx, nil, &cache, &mu, &fakeRefReader{})
	if err != nil || len(got) != 0 {
		t.Fatalf("empty refs: %v %v", got, err)
	}
}

func TestRefNotesReaderErrorKeepsCachedHits(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	cache := map[[2]string]string{{"server", "a"}: "health"}
	wantErr := errors.New("db down")
	reader := &fakeRefReader{err: wantErr}
	got, err := RefNotes(ctx, [][2]string{{"server", "a"}, {"server", "b"}}, &cache, &mu, reader)
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
	if got[[2]string{"server", "a"}] != "health" {
		t.Fatalf("cached hit lost on reader error: %v", got)
	}
}

func TestResolveHandoffsExactPairIsolationAndHiddenWins(t *testing.T) {
	ctx := context.Background()
	notes := func(_ context.Context, pairs [][2]string) map[[2]string]string {
		return map[[2]string]string{
			{"server", "a"}: "health", // persisted hidden note
			{"box", "b"}:    "health",
		}
	}
	leaders := func(_ context.Context, machine, sid string) ([]string, bool) {
		// Every leader link reads as an empty/out-of-track directory: the fail-open reproducer.
		return []string{""}, true
	}
	refs := map[string][2]string{
		"server/a": {"server", "a"},
		"box/b":    {"box", "b"},
		"server/b": {"server", "b"},
	}
	got := ResolveHandoffs(ctx, refs, notes, leaders)

	if !containsSpace(got["server/a"].Spaces(), "health") || !got["server/a"].Known() {
		t.Fatalf("server/a must keep the hidden note: %+v", got["server/a"])
	}
	if !containsSpace(got["box/b"].Spaces(), "health") {
		t.Fatalf("box/b must carry its own hidden note: %+v", got["box/b"])
	}
	// server/b has no note and its leader is the out-of-track empty dir: known but visible.
	if !got["server/b"].Known() || containsSpace(got["server/b"].Spaces(), "health") {
		t.Fatalf("server/b must not inherit box/b's note: %+v", got["server/b"])
	}
}

func TestResolveHandoffsNoEvidenceUnknown(t *testing.T) {
	ctx := context.Background()
	notes := func(context.Context, [][2]string) map[[2]string]string { return map[[2]string]string{} }
	leaders := func(context.Context, string, string) ([]string, bool) { return []string{""}, false }
	got := ResolveHandoffs(ctx, map[string][2]string{"server/x": {"server", "x"}}, notes, leaders)
	if got["server/x"].Known() {
		t.Fatalf("a ref with no note and no leader evidence must stay unknown: %+v", got["server/x"])
	}
}

func containsSpace(spaces []string, want string) bool {
	for _, sp := range spaces {
		if sp == want {
			return true
		}
	}
	return false
}

func TestLeaderSpaces(t *testing.T) {
	runCalled := false
	run := func() (string, bool, error) {
		runCalled = true
		return "app", true, nil
	}
	if spaces, known := LeaderSpaces([]string{"health", "app"}, false, run); !known || len(spaces) != 2 {
		t.Fatalf("cwd spaces: %v %v", spaces, known)
	}
	if runCalled {
		t.Fatal("the run fallback must not run when cwd spaces exist")
	}
	if spaces, known := LeaderSpaces(nil, true, run); !known || len(spaces) != 1 || spaces[0] != "" {
		t.Fatalf("kept out-of-track cwd: %v %v", spaces, known)
	}
	if spaces, known := LeaderSpaces(nil, false, run); !known || spaces[0] != "app" {
		t.Fatalf("run found: %v %v", spaces, known)
	}
	if spaces, known := LeaderSpaces(nil, false, func() (string, bool, error) { return "", false, nil }); known || spaces[0] != "" {
		t.Fatalf("run missing must be unknown: %v %v", spaces, known)
	}
	if spaces, known := LeaderSpaces(nil, false, func() (string, bool, error) { return "", false, errors.New("boom") }); known || spaces[0] != "" {
		t.Fatalf("run error must be unknown: %v %v", spaces, known)
	}
}

func TestRunSessionSpace(t *testing.T) {
	list := []proto.Session{
		{SessionID: "a", Space: "health"},
		{SessionID: "b", Cwd: "/home/u/code/app"},
	}
	if sp, ok := RunSessionSpace(list, "a"); !ok || sp != "health" {
		t.Fatalf("explicit space: %q %v", sp, ok)
	}
	if _, ok := RunSessionSpace(list, "missing"); ok {
		t.Fatal("a missing session must report not found")
	}
}
