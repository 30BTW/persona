package claude

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"
)

// pendingTitle is a custom-title line whose transcript has not appeared yet.
type pendingTitle struct {
	title  string
	exited <-chan struct{}
}

// PendingTitles orders the custom-title lines written into Claude transcripts. It is shared by the Node
// generations of one resident process, so a rename before the transcript exists still reaches the conversation
// once it is written. The lock is the single write order for the map and the file append; it is never held while
// waiting for the transcript or a process.
type PendingTitles struct {
	mu     sync.Mutex
	titles map[string]pendingTitle
}

// titleRetry is how often a kept title looks for its transcript, titleWait how long it looks (a conversation
// that has not written its first turn by then is not going to). Tests shorten both.
var (
	titleRetry = 500 * time.Millisecond
	titleWait  = 5 * time.Minute
)

// Rename records title for id, writing it at once when path names its transcript, and otherwise waiting for the
// transcript of the current assistant process. A title already waiting for the same exit signal only changes to
// the newest one and returns that signal without starting another waiter. It returns the exit signal of a newly
// registered wait (queued true); the caller starts Watch for it. current is the assistant process carrying id
// now; the waiter writes only for the process the title was registered for.
func (p *PendingTitles) Rename(id, title string, path func() string, current func() (<-chan struct{}, bool)) (exited <-chan struct{}, queued bool, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if wait, ok := p.titles[id]; ok {
		wait.title = title
		p.titles[id] = wait
		return wait.exited, false, nil
	}
	// The path check and append stay in the write order so a rename that finds the transcript never races the
	// watcher of an earlier kept title.
	if found := path(); found != "" {
		if err := AppendCustomTitle(found, id, title); err != nil {
			return nil, false, err
		}
		return nil, false, nil
	}
	sig, ok := current()
	if !ok {
		return nil, false, fmt.Errorf("transcript for session %s not found", id)
	}
	if p.titles == nil {
		p.titles = map[string]pendingTitle{}
	}
	p.titles[id] = pendingTitle{title: title, exited: sig}
	return sig, true, nil
}

// Watch waits for the transcript of the process whose exit signal exited was registered with id and writes the
// newest title once it appears. When the process exits first, it looks once more and then drops the title. A
// title a newer rename replaced, or a process the conversation no longer runs, is never written to the file.
func (p *PendingTitles) Watch(id string, path func() string, exited <-chan struct{}, current func() (<-chan struct{}, bool), logf func(string, ...any)) {
	tick := time.NewTicker(titleRetry)
	defer tick.Stop()
	giveUp := time.NewTimer(titleWait)
	defer giveUp.Stop()
	for last := false; ; {
		if found := path(); found != "" {
			p.writeIfOwned(id, exited, found, current, logf)
			return
		}
		if last {
			p.mu.Lock()
			if wait, ok := p.titles[id]; ok && wait.exited == exited {
				delete(p.titles, id)
			}
			p.mu.Unlock()
			if logf != nil {
				logf("rename %s: no transcript appeared, the title is dropped", id)
			}
			return
		}
		select {
		case <-tick.C:
		case <-exited:
			last = true
		case <-giveUp.C:
			last = true
		}
	}
}

// writeIfOwned appends the kept title to path when it still belongs to the registered process.
func (p *PendingTitles) writeIfOwned(id string, exited <-chan struct{}, path string, current func() (<-chan struct{}, bool), logf func(string, ...any)) {
	// The file write is ordered with Rename's direct append.
	p.mu.Lock()
	defer p.mu.Unlock()
	wait, ok := p.titles[id]
	if !ok || wait.exited != exited {
		return // a newer rename owns the wait
	}
	// The conversation may already run another process: never give its transcript this old process's title.
	if sig, isCurrent := current(); isCurrent && sig != exited {
		delete(p.titles, id)
		return
	}
	title := wait.title
	delete(p.titles, id)
	if err := AppendCustomTitle(path, id, title); err != nil && logf != nil {
		logf("rename %s: %v", id, err)
	}
}

// AppendCustomTitle appends the custom-title line Claude Code writes for /rename. It only appends; it never
// creates the file.
func AppendCustomTitle(path, id, title string) error {
	line, _ := json.Marshal(map[string]string{"type": "custom-title", "customTitle": title, "sessionId": id})
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(line, '\n'))
	return err
}
