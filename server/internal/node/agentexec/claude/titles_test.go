package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func shortenTitleWait(t *testing.T) {
	t.Helper()
	retry, wait := titleRetry, titleWait
	titleRetry, titleWait = 5*time.Millisecond, time.Second
	t.Cleanup(func() { titleRetry, titleWait = retry, wait })
}

// writeTitleTranscript writes the transcript Claude starts with its first turn.
func writeTitleTranscript(t *testing.T, home, id string) string {
	t.Helper()
	p := filepath.Join(home, ".claude", "projects", "-home-me--persona-assistant", id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"type":"user","sessionId":"`+id+`"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func customTitleLines(t *testing.T, p string) []string {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(string(raw), "\n") {
		var l struct {
			Type        string `json:"type"`
			CustomTitle string `json:"customTitle"`
		}
		if json.Unmarshal([]byte(line), &l) == nil && l.Type == "custom-title" {
			out = append(out, l.CustomTitle)
		}
	}
	return out
}

func waitForTitle(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		select {
		case <-ticker.C:
		}
	}
}

func newTitleHarness(t *testing.T) (*PendingTitles, string, func() string, func() (<-chan struct{}, bool), chan struct{}) {
	t.Helper()
	shortenTitleWait(t)
	home := t.TempDir()
	id := "0e000000-0000-4000-8000-0000000000c1"
	p := &PendingTitles{}
	exited := make(chan struct{})
	path := func() string {
		candidate := filepath.Join(home, ".claude", "projects", "-home-me--persona-assistant", id+".jsonl")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
		return ""
	}
	current := func() (<-chan struct{}, bool) { return exited, true }
	return p, home, path, current, exited
}

// The Feishu /agent names its conversation right after starting it, before Claude has written the transcript: the
// title waits for it, the newest of two renames wins, and a rename once the transcript is there is written at once.
func TestRenameRightAfterAnAssistantStart(t *testing.T) {
	p, home, path, current, _ := newTitleHarness(t)
	id := "0e000000-0000-4000-8000-0000000000c1"
	first, second, third := "first title", "second title", "third title"

	sig, queued, err := p.Rename(id, first, path, current)
	if err != nil || !queued {
		t.Fatalf("first rename: queued=%v err=%v", queued, err)
	}
	go p.Watch(id, path, sig, current, nil)
	if _, queued, err := p.Rename(id, second, path, current); err != nil || queued {
		t.Fatalf("second rename: queued=%v err=%v", queued, err)
	}

	file := writeTitleTranscript(t, home, id)
	waitForTitle(t, "the kept title", func() bool { return len(customTitleLines(t, file)) > 0 })

	if _, _, err := p.Rename(id, third, path, current); err != nil {
		t.Fatalf("rename once the transcript is there: %v", err)
	}
	if got, want := customTitleLines(t, file), []string{second, third}; len(got) != len(want) {
		t.Fatalf("custom titles %q, want %q", got, want)
	} else {
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("custom titles %q, want %q", got, want)
			}
		}
	}
	p.mu.Lock()
	_, kept := p.titles[id]
	p.mu.Unlock()
	if kept {
		t.Fatal("title still kept after being written")
	}
}

// A conversation whose process ends before it wrote a transcript drops the title: nothing is written into a
// transcript that appears later. The title book is shared by the Node generations of one resident process.
func TestRenameBeforeATranscriptThatNeverComes(t *testing.T) {
	p, home, path, current, exited := newTitleHarness(t)
	id := "0e000000-0000-4000-8000-0000000000c2"

	sig, queued, err := p.Rename(id, "never written", path, current)
	if err != nil || !queued {
		t.Fatalf("rename: queued=%v err=%v", queued, err)
	}
	go p.Watch(id, path, sig, current, nil)

	// A second Node generation shares the same book and sees the kept title.
	p2 := p
	p2.mu.Lock()
	_, seen := p2.titles[id]
	p2.mu.Unlock()
	if !seen {
		t.Fatal("the next connection does not see the kept title")
	}

	close(exited)
	waitForTitle(t, "the kept title to be dropped", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		_, ok := p.titles[id]
		return !ok
	})

	file := writeTitleTranscript(t, home, id)
	if got := customTitleLines(t, file); len(got) != 0 {
		t.Fatalf("custom titles %q written after the process ended", got)
	}
}

// A session with no current assistant process and no transcript is not found and keeps nothing.
func TestRenameUnknownSession(t *testing.T) {
	shortenTitleWait(t)
	p := &PendingTitles{}
	id := "0e000000-0000-4000-8000-0000000000c3"
	_, queued, err := p.Rename(id, "anything", func() string { return "" }, func() (<-chan struct{}, bool) { return nil, false })
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("err = %v, want not found", err)
	}
	if queued {
		t.Fatal("a title for an unknown session was queued")
	}
	p.mu.Lock()
	_, kept := p.titles[id]
	p.mu.Unlock()
	if kept {
		t.Fatal("title kept for an unknown session")
	}
}

// A title registered for one process is never appended to the transcript of a process that replaced it, even when
// the old waiter is still finishing; the newest rename owns the file.
func TestRapidPendingTitleOwnership(t *testing.T) {
	p := &PendingTitles{}
	shortenTitleWait(t)
	home := t.TempDir()
	id := "0e000000-0000-4000-8000-0000000000c4"
	file := filepath.Join(home, id+".jsonl")
	path := func() string {
		if _, err := os.Stat(file); err == nil {
			return file
		}
		return ""
	}
	oldSig := make(chan struct{})
	newSig := make(chan struct{})
	currentSig := oldSig
	current := func() (<-chan struct{}, bool) { return currentSig, true }

	sig1, queued, err := p.Rename(id, "old", path, current)
	if err != nil || !queued || sig1 != oldSig {
		t.Fatalf("first rename: %v %v %v", sig1, queued, err)
	}

	// The conversation is replaced by a new process before the transcript appears.
	currentSig = newSig
	sig2, queued, err := p.Rename(id, "new", path, current)
	if err != nil || queued || sig2 != oldSig {
		t.Fatalf("second rename should update the wait without a new watcher: %v %v %v", sig2, queued, err)
	}

	// The transcript appears while the old waiter polls: it must abandon, not write the old title.
	if err := os.WriteFile(file, []byte(`{"type":"user"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p.Watch(id, path, oldSig, current, nil)

	if got := customTitleLines(t, file); len(got) != 0 {
		t.Fatalf("old process title written to the replacement transcript: %q", got)
	}
	// The new process's own rename writes once its watcher runs.
	sig3, queued, err := p.Rename(id, "new", path, current)
	if err != nil {
		t.Fatal(err)
	}
	if queued {
		go p.Watch(id, path, sig3, current, nil)
	}
	if got := customTitleLines(t, file); len(got) != 1 || got[0] != "new" {
		t.Fatalf("want only the new title, got %q", got)
	}
}
