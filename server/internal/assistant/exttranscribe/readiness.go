package exttranscribe

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
)

// InfoTimeout is how long a contribution may take to answer its info.
const InfoTimeout = 3 * time.Second

const (
	// readinessFresh is how old an answer may be before a page's read asks again.
	readinessFresh = 30 * time.Second
	// readinessIdle is how long an answer stands at most while nobody reads it.
	readinessIdle = 10 * time.Minute
	// readinessRetry is how soon the loop asks again after a first answer that the contribution cannot: an extension
	// whose settings were saved or that was upgraded needs a moment to start.
	readinessRetry = time.Second
	// readinessWait is how long a page's read waits for the ask it started, which goes to a process on the same computer.
	readinessWait = 200 * time.Millisecond
)

// Choice is a contribution the owner chose.
type Choice struct {
	key    string
	ref    string
	chosen bool
}

// NewChoice is contribution ref, as Transcribers takes it. key tells it from another choice: the contribution, with the
// installation it is pinned to. chosen is whether it may transcribe: it is still the installation the owner named.
func NewChoice(key, ref string, chosen bool) Choice {
	return Choice{key: key, ref: ref, chosen: chosen}
}

// Choices are the owner's two.
type Choices struct{ meetings, dictation Choice }

// NewChoices are the choices for meetings and for dictation. Dictation that names no contribution of its own has the
// meetings' choice.
func NewChoices(meetings, dictation Choice) Choices {
	return Choices{meetings: meetings, dictation: dictation}
}

func (c Choices) dictationFollows() bool { return c.dictation.key == c.meetings.key }

// dictationAlone is dictation's contribution, or while it follows the meetings' choice none, with a key no choice has: when
// the two part, what was cached meanwhile is of another choice.
func (c Choices) dictationAlone() Choice {
	if c.dictationFollows() {
		return Choice{key: "follows"}
	}
	return c.dictation
}

// Source is what Ready takes from the assistant.
type Source struct {
	transcribers func() Transcribers
	choices      func(ctx context.Context) (Choices, bool)
	recording    func() bool
	tell         func()
}

// NewSource takes the transcribers, the owner's choices (false while the settings cannot be read), whether the recording
// extension runs, and what has the open pages read the assistant again. Each is called at each use.
func NewSource(transcribers func() Transcribers, choices func(ctx context.Context) (Choices, bool), recording func() bool, tell func()) Source {
	return Source{transcribers: transcribers, choices: choices, recording: recording, tell: tell}
}

// Ready is whether hub transcription can be used now: for a meeting (Meeting: the contribution chosen for meetings can
// transcribe live, and the recording extension runs to use it) and for dictation (Dictation: its contribution can,
// whatever the recording extension does). The zero value is ready to use.
//
// The contributions' answers are cached. The question is a contribution's info, which the bundled extensions answer from
// their own settings, without a call to the paid service behind them. It is asked:
//   - when the extensions, the owner's choice or the recording extension change;
//   - when a page reads and the answer is older than readinessFresh. Any number of reads make one ask;
//   - else every readinessIdle, or sooner after an answer that it cannot: after readinessRetry, then after as long as it
//     has been unable, up to readinessIdle, so that one that comes back is noticed on a page left open.
//
// A page that read an answer is told when it is no longer so (shown).
type Ready struct {
	meetings  readiness // of the contribution chosen for meetings
	dictation readiness // of the one chosen for dictation alone

	shownMeeting, shownDictation shown
}

// Changed: the extensions' registry or the recording extension changed. The answers are asked again and stand meanwhile.
func (r *Ready) Changed() {
	r.meetings.changed()
	r.dictation.changed()
}

// TranscribersChanged is Changed for the transcribers there are, nil for none, which also end the live jobs of a
// contribution no longer chosen: no more of a meeting's audio goes to it.
func (r *Ready) TranscribersChanged(now Transcribers) {
	r.Changed()
	if now != nil {
		now.TranscriptionChoiceChanged()
	}
}

// Reset: the transcribers changed. No answer stands until one is asked.
func (r *Ready) Reset() {
	r.meetings.reset()
	r.dictation.reset()
}

// Choose: the owner's choices are now. Another one than an answer's drops the answer.
func (r *Ready) Choose(now Choices) {
	r.meetings.choose(now.meetings.key)
	r.dictation.choose(now.dictationAlone().key)
}

// Loop asks when something changed and when an answer has stood long enough, until ctx ends.
func (r *Ready) Loop(ctx context.Context, src Source) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.dictation.loop(ctx, r.dictationAsker(src))
	}()
	r.meetings.loop(ctx, r.meetingAsker(src))
	<-done
}

// ReadMeeting is the meeting answer for a page. The page is told when it is no longer so.
func (r *Ready) ReadMeeting(ctx context.Context, src Source) bool {
	if src.recording() {
		waitFor(r.meetings.look(ctx, r.meetingAsker(src)))
	}
	return r.shownMeeting.read(func() bool { return r.CachedMeeting(src) })
}

// Read is both answers for a page whose settings hold the choices now. The page is told when one is no longer so.
func (r *Ready) Read(ctx context.Context, src Source, now Choices) (meeting, dictation bool) {
	var asks []<-chan struct{}
	if src.recording() || now.dictationFollows() {
		asks = append(asks, r.meetings.look(ctx, r.meetingAsker(src)))
	}
	if !now.dictationFollows() {
		asks = append(asks, r.dictation.look(ctx, r.dictationAsker(src)))
	}
	waitFor(asks...)
	return r.shownMeeting.read(func() bool { return r.CachedMeeting(src) }),
		r.shownDictation.read(func() bool { return r.cachedDictation(now) })
}

// CachedMeeting is the meeting answer as it stands. Nothing is asked.
func (r *Ready) CachedMeeting(src Source) bool { return src.recording() && r.meetings.ready.Load() }

func (r *Ready) cachedDictation(now Choices) bool {
	if now.dictationFollows() {
		return now.dictation.chosen && r.meetings.ready.Load()
	}
	return now.dictation.chosen && r.dictation.ready.Load()
}

// RefreshMeeting is the meeting answer, asked first when it is not fresh and no ask is in flight.
func (r *Ready) RefreshMeeting(ctx context.Context, src Source) bool {
	if src.recording() {
		r.meetings.ask(ctx, r.meetingAsker(src), readinessFresh)
	}
	return r.CachedMeeting(src)
}

// AwaitMeeting is RefreshMeeting for something decided now: while no answer stands (none yet, or the choice just
// changed) it waits for the ask in flight, or its own, until ctx ends.
func (r *Ready) AwaitMeeting(ctx context.Context, src Source) bool {
	if src.recording() {
		r.meetings.await(ctx, r.meetingAsker(src))
	}
	return r.CachedMeeting(src)
}

func (r *Ready) meetingAsker(src Source) asker {
	return r.asker(src, func(now Choices) Choice { return now.meetings })
}

// dictationAsker asks nothing while dictation follows the meetings' choice.
func (r *Ready) dictationAsker(src Source) asker {
	return r.asker(src, Choices.dictationAlone)
}

func (r *Ready) asker(src Source, pick func(Choices) Choice) asker {
	return asker{
		transcribers: src.transcribers,
		choice: func(ctx context.Context) Choice {
			now, _ := src.choices(ctx) // none is chosen while they cannot be read
			return pick(now)
		},
		answered: func() { r.tell(src) },
	}
}

// tell has the pages read again when one of them read an answer that is no longer so. It runs after every answer: also
// one that is as before, because recording may have started or stopped since.
func (r *Ready) tell(src Source) {
	ctx, cancel := context.WithTimeout(context.Background(), InfoTimeout)
	defer cancel()
	now, ok := src.choices(ctx)
	if !ok {
		return // the next ask, soon after one that could not read them, looks again
	}
	meeting := r.shownMeeting.over(func() bool { return r.CachedMeeting(src) })
	dictation := r.shownDictation.over(func() bool { return r.cachedDictation(now) })
	if meeting || dictation {
		src.tell()
	}
}

// shown remembers which of the two answers pages have read since they were last told to read again.
type shown struct {
	mu  sync.Mutex
	was [2]bool // false read, true read
}

// read is now's answer, read by a page. now runs under the lock, so that an answer that changes meanwhile is seen here or
// finds the read in over.
func (s *shown) read(now func() bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := now()
	if v {
		s.was[1] = true
	} else {
		s.was[0] = true
	}
	return v
}

// over is whether a page read another answer than now's. All pages are to be told then, so what they read is forgotten.
func (s *shown) over(now func() bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	other := s.was[1]
	if now() {
		other = s.was[0]
	}
	if other {
		s.was = [2]bool{}
	}
	return other
}

// asker is what a readiness asks with.
type asker struct {
	transcribers func() Transcribers
	choice       func(ctx context.Context) Choice
	answered     func() // an answer was published
}

// readiness caches whether one contribution can transcribe live.
//
// An answer is for one choice: another one, or other transcribers, drops it before an ask in flight can publish an old
// result. A change of the registry only has it asked again, and the answer stands meanwhile, so an unrelated change never
// makes a ready hub look unavailable. A slow ask does not hold up readers of the cache.
type readiness struct {
	ready     atomic.Bool
	probe     sync.Mutex // held by the one ask in flight
	mu        sync.Mutex
	at        time.Time // when the answer was published (zero: none stands)
	unable    time.Time // when the first of the present answers that it cannot was published (zero: it can)
	stale     bool      // asked again at the next look or turn of the loop; the answer stands meanwhile
	choice    string    // the choice the answer is for (or will be, once at is set)
	gen       uint64    // counts the answers dropped
	changes   uint64    // counts the changes
	wake      chan struct{}
	published chan struct{} // closed when an answer is published
}

func (c *readiness) changed() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.changes++
	c.stale, c.unable = true, time.Time{}
	c.wakeLocked()
}

func (c *readiness) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropLocked(c.choice)
}

func (c *readiness) choose(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if key != c.choice {
		c.dropLocked(key)
	}
}

// dropLocked drops the answer: none stands for choice until an ask publishes one (an older ask never does).
func (c *readiness) dropLocked(choice string) {
	c.gen++
	c.at, c.unable, c.stale, c.choice = time.Time{}, time.Time{}, false, choice
	c.ready.Store(false)
	c.wakeLocked()
}

// wakeLocked has the loop look at once.
func (c *readiness) wakeLocked() {
	select {
	case c.wakeChanLocked() <- struct{}{}:
	default:
	}
}

func (c *readiness) wakeChanLocked() chan struct{} {
	if c.wake == nil {
		c.wake = make(chan struct{}, 1)
	}
	return c.wake
}

// look begins an ask for a page when the answer is not fresh; the channel closes when it is over (nil: none was begun).
func (c *readiness) look(ctx context.Context, by asker) <-chan struct{} {
	c.mu.Lock()
	due := c.stale || c.at.IsZero() || time.Since(c.at) >= readinessFresh
	c.mu.Unlock()
	if !due || by.transcribers() == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.ask(ctx, by, readinessFresh)
	}()
	return done
}

// waitFor waits for the asks, readinessWait at most for all of them. They go on behind it.
func waitFor(asks ...<-chan struct{}) {
	timer := time.NewTimer(readinessWait)
	defer timer.Stop()
	for _, done := range asks {
		if done == nil {
			continue
		}
		select {
		case <-done:
		case <-timer.C:
			return
		}
	}
}

func (c *readiness) await(ctx context.Context, by asker) {
	for {
		c.ask(ctx, by, readinessFresh)
		c.mu.Lock()
		stands := !c.at.IsZero()
		if c.published == nil {
			c.published = make(chan struct{})
		}
		published := c.published
		c.mu.Unlock()
		if stands || ctx.Err() != nil {
			return
		}
		select {
		case <-published:
		case <-ctx.Done():
		}
	}
}

func (c *readiness) loop(ctx context.Context, by asker) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		c.ask(ctx, by, 0)
		c.mu.Lock()
		// readinessRetry also while somebody else's ask is in flight.
		wait, wake := readinessRetry, c.wakeChanLocked()
		if !c.at.IsZero() && !c.stale {
			wait = max(wait, time.Until(c.at.Add(c.standsForLocked())))
		}
		c.mu.Unlock()
		timer.Reset(wait)
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-wake:
		}
	}
}

// standsForLocked is how long the answer stands while nobody reads it and nothing changes.
func (c *readiness) standsForLocked() time.Duration {
	if c.unable.IsZero() {
		return readinessIdle
	}
	return min(max(c.at.Sub(c.unable), readinessRetry), readinessIdle)
}

// ask publishes an answer unless the one that stands is younger than fresh (0: than standsForLocked says) or another ask
// is in flight.
func (c *readiness) ask(ctx context.Context, by asker, fresh time.Duration) {
	if !c.probe.TryLock() {
		return
	}
	defer c.probe.Unlock()
	for ctx.Err() == nil {
		c.mu.Lock()
		most := fresh
		if most == 0 {
			most = c.standsForLocked()
		}
		at, stale, gen, changes := c.at, c.stale, c.gen, c.changes
		c.mu.Unlock()
		if !at.IsZero() && !stale && time.Since(at) < most {
			return
		}
		ready, choice := by.ask(ctx)
		if ctx.Err() != nil {
			return // the ask was given up, not answered
		}
		c.mu.Lock()
		if c.gen != gen {
			c.mu.Unlock()
			continue // the choice changed during the ask: never publish its old answer
		}
		c.at, c.choice = time.Now(), choice
		c.stale = c.changes != changes // what changed during the ask may not be in its answer: ask again
		if ready {
			c.unable = time.Time{}
		} else if c.unable.IsZero() {
			c.unable = c.at
		}
		if c.ready.Swap(ready) != ready {
			c.wakeLocked() // how long the loop waits depends on the answer, and a page may have asked
		}
		if c.published != nil {
			close(c.published)
			c.published = nil
		}
		c.mu.Unlock()
		by.answered()
	}
}

// ask asks the owner's choice whether it can transcribe live (docs/assistant/meeting-minutes.md "Which one transcribes":
// protocol 1 with live and no setup), and says which choice that was.
func (by asker) ask(ctx context.Context) (ready bool, choice string) {
	trans := by.transcribers()
	if trans == nil {
		return false, ""
	}
	ctx, cancel := context.WithTimeout(ctx, InfoTimeout)
	defer cancel()
	now := by.choice(ctx)
	if !now.chosen {
		return false, now.key
	}
	info, err := trans.TranscriptionInfo(ctx, now.ref)
	return err == nil && info.Protocol == extwire.TranscriptionProtocol && info.Setup == "" &&
		slices.Contains(info.Features, extwire.TranscriptionLive), now.key
}
