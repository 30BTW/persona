package briefing

import (
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

type book struct {
	mu                sync.Mutex
	byTask, bySession map[string]modapi.BriefRun
	mirrors           map[string]mirrorReceipt
}

type mirrorReceipt struct {
	turn      string
	claimedAt time.Time
}

func (book *book) lockAndPrune() time.Time {
	book.mu.Lock()
	if book.byTask == nil {
		book.byTask = make(map[string]modapi.BriefRun)
		book.bySession = make(map[string]modapi.BriefRun)
		book.mirrors = make(map[string]mirrorReceipt)
	}
	cutoff := time.Now().Add(-Keep)
	expired := func(_ string, run modapi.BriefRun) bool { return !run.Facts.At.After(cutoff) }
	maps.DeleteFunc(book.byTask, expired)
	maps.DeleteFunc(book.bySession, expired)
	maps.DeleteFunc(book.mirrors, func(_ string, receipt mirrorReceipt) bool { return !receipt.claimedAt.After(cutoff) })
	return cutoff
}

func storeRun(index map[string]modapi.BriefRun, key string, run *modapi.BriefRun, cutoff time.Time) {
	if run == nil || run.Facts == nil || !run.Facts.At.After(cutoff) {
		delete(index, key)
		return
	}
	index[key] = *run
}

func lookupRun(index map[string]modapi.BriefRun, key string) *modapi.BriefRun {
	run, ok := index[key]
	if !ok {
		return nil
	}
	return &run
}

func (r *runner) SetTaskRun(taskID string, run *modapi.BriefRun) {
	cutoff := r.book.lockAndPrune()
	defer r.book.mu.Unlock()
	storeRun(r.book.byTask, taskID, run, cutoff)
}

func (r *runner) SetSessionRun(session string, run *modapi.BriefRun) {
	cutoff := r.book.lockAndPrune()
	defer r.book.mu.Unlock()
	if run == nil || run.MirrorTurn != r.book.mirrors[session].turn {
		delete(r.book.mirrors, session)
	}
	storeRun(r.book.bySession, session, run, cutoff)
}

func (r *runner) ofTask(id string) *modapi.BriefRun {
	r.book.lockAndPrune()
	defer r.book.mu.Unlock()
	return lookupRun(r.book.byTask, id)
}

func (r *runner) of(session string) *modapi.BriefRun {
	r.book.lockAndPrune()
	defer r.book.mu.Unlock()
	return lookupRun(r.book.bySession, session)
}

func (r *runner) HasSession(session string) bool { return r.of(session) != nil }

func (r *runner) SessionRun(session string) *modapi.BriefRun { return r.of(session) }

func (r *runner) TaskRunCount() int {
	r.book.lockAndPrune()
	defer r.book.mu.Unlock()
	return len(r.book.byTask)
}

func (r *runner) attach(id, session string) *modapi.BriefRun {
	book := &r.book
	book.lockAndPrune()
	defer book.mu.Unlock()
	run, ok := book.byTask[id]
	if !ok || session == "" {
		return nil
	}
	delete(book.byTask, id)
	delete(book.mirrors, session)
	book.bySession[session] = run
	return &run
}

func (r *runner) Claim(session, asked, turn string, cut bool) (*modapi.BriefRun, bool) {
	scheduled := strings.HasPrefix(strings.TrimSpace(r.stripContext(asked)), "⏰")
	book := &r.book
	book.lockAndPrune()
	defer book.mu.Unlock()
	run, ok := book.bySession[session]
	if !ok {
		receipt, claimed := book.mirrors[session]
		return nil, claimed && receipt.turn == turn
	}
	if run.MirrorTurn != "" {
		return nil, run.MirrorTurn == turn
	}
	if run.FallbackOnly || cut || !scheduled {
		return nil, false
	}
	run.MirrorTurn = turn
	book.bySession[session] = run
	book.mirrors[session] = mirrorReceipt{turn: turn, claimedAt: time.Now()}
	return &run, false
}

func (book *book) takePush(session string) *modapi.BriefSnapshot {
	book.lockAndPrune()
	defer book.mu.Unlock()
	run, ok := book.bySession[session]
	if !ok || run.FallbackOnly || run.Pushed {
		return nil
	}
	run.Pushed = true
	book.bySession[session] = run
	return run.Facts
}
