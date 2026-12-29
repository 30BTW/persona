package summarywriter

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// The longest wait before a recording is tried again: what the model already wrote is only saved, which costs nothing.
// A call that failed without a reason may be paid for up to the point where it fails, and may fail for ever (more text
// than the model reads). The waits double, so such a try never comes later than the trouble has lasted.
const (
	laterMostToSave = 15 * time.Minute
	laterMostToAsk  = 6 * time.Hour
)

// madeMinutes are minutes the model wrote, with the record they were made from and its transcript's checksum.
type madeMinutes struct {
	doc   *minutesDoc
	from  *Meta
	text  string
	title string
	quiet bool
}

// laterTry is one recording that failed for a reason that is not its own: when it is tried again, each wait twice the
// one before, and the minutes that only wait to be saved, if the model wrote them.
type laterTry struct {
	revision int64  // the recording's when it was tried (textRev)
	text     string // its transcript's checksum then ("": not known)
	asks     int    // and the requests it answered
	made     *madeMinutes
	tries    int
	next     time.Time
	parts    int  // the answers held for it: a try that brought new ones starts the waits over
	forModel bool // it waits for a model, not for the store
	sooner   bool // the model answered somebody else since, so it was let try once out of turn
}

// textRev is the number a recording's tries go by. An all-day one gets new text all the time, which ends no trouble.
func textRev(m *Meta) int64 {
	if m.Kind == KindDay {
		return m.Base
	}
	return m.Revision
}

// fits reports whether t is still about m with that text: no newer request, and the same revision or, under another
// number, the same words (the phone renamed the meeting and sent it again).
func (t *laterTry) fits(m *Meta, text string) bool {
	return t != nil && t.asks == asksOf(m) && (t.revision == textRev(m) || text != "" && t.text == text)
}

// laterTries holds them, one per recording. The model is slow and costs: minutes the store did not take (a full disk)
// are kept here and never written twice. A call that failed on the way to the model says nothing about the recording, so
// it is not counted against it, and the others go first meanwhile. It lives in memory: a new process starts afresh.
// The zero value is ready to use.
type laterTries struct {
	mu    sync.Mutex
	tries map[kbdoc.DomainID]*laterTry
}

func asksOf(m *Meta) int { return m.MinutesAsks + m.RecapAsks }

// made returns a copy of the cached minutes for recording id that only wait to
// be saved, bound to m, or nil. The stored entry is kept immutable so concurrent
// or repeated save attempts cannot race on it.
func (l *laterTries) made(id kbdoc.DomainID, m *Meta, text string) *madeMinutes {
	l.mu.Lock()
	defer l.mu.Unlock()
	t := l.tries[id]
	if !t.fits(m, text) || t.made == nil {
		return nil
	}
	cp := *t.made
	cp.from = m
	return &cp
}

// waiting reports whether recording id is not to be tried yet.
func (l *laterTries) waiting(id kbdoc.DomainID, m *Meta, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	t := l.tries[id]
	return t.fits(m, "") && now.Before(t.next)
}

// put has recording id, as m with that text, tried again after err; made are its minutes when only the save failed. Not
// when the recording is gone, and without a wait when the caller gave up.
func (l *laterTries) put(id kbdoc.DomainID, m *Meta, text string, made *madeMinutes, err error, now time.Time, parts int) {
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrTranscriptExpired) || isRecordingDeleted(err) {
		l.drop(id)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	t := l.tries[id]
	if !t.fits(m, text) {
		t = &laterTry{}
		if l.tries == nil {
			l.tries = map[kbdoc.DomainID]*laterTry{}
		}
		l.tries[id] = t
	}
	t.revision, t.text, t.asks, t.made = textRev(m), text, asksOf(m), made
	if parts > t.parts {
		t.tries, t.sooner = 0, false
	}
	t.parts = parts
	if !errors.Is(err, context.Canceled) {
		most := laterMostToSave
		if t.forModel = errors.Is(err, ErrModelFailed); t.forModel {
			most = laterMostToAsk
		}
		t.tries++
		t.next = now.Add(min(minutesRetryBackoff(t.tries), most))
	}
}

// answered: the model answered somebody. A recording that waits for it is tried at the next round, once: an outage that
// is over costs no hours, and an input that fails every time gets no more tries than one.
func (l *laterTries) answered() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, t := range l.tries {
		if t.forModel && !t.sooner {
			t.sooner, t.next = true, time.Time{}
		}
	}
}

// only forgets the recordings that are not there any more.
func (l *laterTries) only(there []kbdoc.DomainID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for id := range l.tries {
		if !slices.Contains(there, id) {
			delete(l.tries, id)
		}
	}
}

// drop forgets recording id: it went well, or there is nothing left to try.
func (l *laterTries) drop(id kbdoc.DomainID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.tries, id)
}
