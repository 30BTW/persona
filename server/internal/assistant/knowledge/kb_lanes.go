package knowledge

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/heavydisk"
)

// The knowledge base's background work runs in lanes (#4247), each in its own goroutine, so one lane's slow step (a
// meeting's minutes, a slow model) no longer holds back the others. The lanes are split by what they write, so no two
// write the same thing at once, but for topics and organize, which both write topics/ (see organize):
//
//   - archive: the sources, recordings' summaries and retention, item tagging and pruning;
//   - source-events: copies committed source receipts into the replay outbox independently of archive and compression;
//   - memory-retain: the explicitly granted primary writer's independent checkpoint and bounded delivery retries;
//   - chat-compression: the selected chat compressor and project upkeep. Project rewrites, closing, deduplication
//     and Moments links follow compression in the same lane because they work on its project output. The compressor
//     can be disabled independently. Compression and project scans run at most every kbScanEvery when caught up;
//   - topics: knowledge points' distill and merge (topics and their sources' marks, under the store's topicMu); not at
//     every kick either (kbScanEvery): finding what to distill lists all chats and projects and checks file stamps;
//   - organize: the daily tidy of the topics' subtopics and tree (kb_organize.go; Labs, off until kb.organizing is on).
//     It writes topics/ too, so it is not apart from topics by what it writes. What keeps them apart is the topic
//     organizing interface (kb.Engine.OrganizeTopic): a call holds applyMu and then topicMu from its read to its write,
//     the topics lane's writes hold topicMu, and a call carries the fingerprint of the topic as the lane read it and is
//     refused whole when the topic is not that any more, so a write of the topics lane in between costs the lane
//     the topic for the day, never a point or a path. Its own progress (kbOrganizeRuns, kb.organizing_daily) only this
//     lane touches; it reads only whether the topics lane has work left (kbScans.settled);
//   - minutes: meeting minutes from recordings (the recordings' minutes, under recMu);
//   - titles: the live titles of recordings still recording (their meta.json, under recMu), so one never waits for a
//     long meeting's minutes;
//   - recap: the daily recap of all-day recordings (their notes and recaps, under recMu; kb_day.go), so a long day
//     never holds back a meeting's minutes;
//   - index: the search index (kb/search_index.go; .search/ in the data dir, which only this lane writes). It reads
//     the files changed since its last run; its first run on an existing archive reads them all, which is why it
//     has a lane of its own: search answers meanwhile by reading the files the index has not reached. Not at every
//     kick (kbIndexEvery): a run looks at every file. A run that failed waits longer each time (kbIndexRetry).
//
// The loop (kbLoop) starts a lane when it is due (a round's time, a wake, a kick) and not still running; one still
// running when it became due starts again as soon as it ends, as a round used to after a long one.

// Lane is one lane: its name (for the log) and one run of its work.
type Lane struct {
	name string
	run  func(ctx context.Context, e *kb.Engine)

	running   bool // only the loop's goroutine reads and writes these three
	due       bool
	lastStart uint64 // the round that last started it; fairness among deferred heavy lanes

	// heavy marks one of the model/IO lanes the global background limit covers. The index lane has its own
	// cooperative yield, and the test lanes leave it false.
	heavy bool

	// unconfigured: the model uses (kb, kb.topics, ...) the lane's runs found no model set up for, each said
	// once in the log; only the lane's own runs, one at a time, read and write it.
	unconfigured map[string]bool
}

// kbLanes are the loop's lanes and where they say they ended.
type kbLanes struct {
	lanes []*Lane
	done  chan *Lane
	round uint64
}

func newKBLanes(lanes ...*Lane) *kbLanes {
	for _, l := range lanes {
		l.due = true // the first round runs every lane
	}
	return &kbLanes{lanes: lanes, done: make(chan *Lane, len(lanes))} // one run a lane at a time: never blocks
}

// tick makes every lane due.
func (k *kbLanes) tick() {
	for _, l := range k.lanes {
		l.due = true
	}
}

// A maintenance resume leaves the other lanes on their own schedules. As
// with tick, a busy lane keeps the request until its current run finishes.
func (k *kbLanes) resumeArchive() {
	for _, l := range k.lanes {
		if l.name == "archive" || l.name == "chat-compression" {
			l.due = true
		}
	}
}

// busy: some lane is still running (it holds the engine it started with).
func (k *kbLanes) busy() bool {
	for _, l := range k.lanes {
		if l.running {
			return true
		}
	}
	return false
}

// ended takes a lane's end (from done).
func (k *kbLanes) ended(l *Lane) { l.running = false }

// startDue starts every due lane that is not running, each in its own goroutine through run. prepare runs first, once,
// and only when a lane would start; false: none starts and they stay due.
func (k *kbLanes) startDue(prepare func() bool, run func(l *Lane)) {
	k.startDueAdmitted(prepare, nil, run)
}

// startDueAdmitted is startDue with the global heavy-lane admission decision. admit is called for each due heavy
// lane in least-recently-started order with the number already selected or running; false leaves that lane due for
// a later round. A denied lane is never dropped. With nil admit every due lane starts, as the unit tests' lanes do.
func (k *kbLanes) startDueAdmitted(prepare func() bool, admit func(l *Lane, heavyRunning int) bool, run func(l *Lane)) {
	var candidates []*Lane
	heavyRunning := 0
	for _, l := range k.lanes {
		if l.running && l.heavy {
			heavyRunning++
		}
		if l.due && !l.running {
			candidates = append(candidates, l)
		}
	}
	// Older starts go first, so a lane deferred behind the same cap does not starve behind the declaration order.
	sort.SliceStable(candidates, func(i, j int) bool {
		return candidates[i].lastStart < candidates[j].lastStart
	})
	var start []*Lane
	for _, l := range candidates {
		if l.heavy && admit != nil && !admit(l, heavyRunning) {
			continue
		}
		start = append(start, l)
		if l.heavy {
			heavyRunning++
		}
	}
	if len(start) == 0 || !prepare() {
		return
	}
	k.round++
	for _, l := range start {
		l.due, l.running, l.lastStart = false, true, k.round
		go func() {
			defer func() { k.done <- l }()
			run(l)
		}()
	}
}

// LaneSet is the knowledge base's lanes; r is the archive lane's own bookkeeping (only that lane touches it).
func (c *Component) LaneSet(r *Rounds) *kbLanes {
	indexed := &kbIndexRuns{}                    // the index lane's bookkeeping (only that lane touches it)
	topics := &kbScans{}                         // the topics lane's (only that lane touches it; the organize lane reads settled)
	organized := &kbOrganizeRuns{topics: topics} // the organize lane's (only that lane touches it)
	maintenance := &kbScanMaintenance{}
	lanes := []*Lane{
		&Lane{name: "archive", heavy: true, run: func(ctx context.Context, e *kb.Engine) { c.kbArchiveLane(ctx, e, r) }},
		&Lane{name: "chat-compression", heavy: true, run: func(ctx context.Context, e *kb.Engine) {
			c.kbMaintainScans(ctx, e, maintenance)
		}},
		&Lane{name: "topics", heavy: true, run: func(ctx context.Context, e *kb.Engine) { c.kbTopicsLane(ctx, e, topics) }},
		// The daily tidy of the topics' subtopics and tree, a Labs trial (kb_organize.go): beside topics, as both write topics/.
		&Lane{name: "organize", heavy: true, run: func(ctx context.Context, e *kb.Engine) { c.kbOrganizeLane(ctx, e, organized) }},
		// The three recording lanes below are the recording module's (kb.Engine.RecordingProvider): without it they
		// run and do nothing, and what is stored stays as it is.
		// Meetings' minutes (modules/recording/writers/minutes.go): a recording's can take many calls, so they have their own lane.
		&Lane{name: "minutes", heavy: true, run: func(ctx context.Context, e *kb.Engine) { e.RecordingProvider().WriteMinutes(ctx, 2) }},
		// Live titles of recordings still recording (kb/recording_title.go, #8873): a short call each, never behind a
		// long meeting's minutes.
		&Lane{name: "titles", heavy: true, run: func(ctx context.Context, e *kb.Engine) { e.RecordingProvider().TitleRecordings(ctx, 2) }},
		// All-day recordings' recaps (modules/recording/writers/day_recap_write.go): one recording's notes or recap a run, and the day's push
		// at its recap time; appends that finished an hour wake it.
		&Lane{name: "recap", heavy: true, run: func(ctx context.Context, e *kb.Engine) { e.RecordingProvider().WriteDayRecaps(ctx, 1) }},
		&Lane{name: "index", run: func(ctx context.Context, e *kb.Engine) { c.kbIndexLane(ctx, e, indexed) }},
	}
	if c.memoryRetainer != nil && c.memoryRetainer.MemoryRetainConfigured() {
		lanes = append(lanes, c.sourceEventsLane(), c.memoryRetainLane(), c.memoryReceiptsLane())
	}
	return newKBLanes(lanes...)
}

// The scan lane owns its throttle clock. Sharing the archive clock would let
// one lane consume the other lane's maintenance interval.
type kbScanMaintenance struct {
	last        time.Time
	summaries   time.Time
	compression kbCompressionScans
	projects    kbProjectScans
}

func (c *Component) kbMaintainScans(ctx context.Context, e *kb.Engine, scans *kbScanMaintenance) {
	policy, _ := parseKBArchiveMaintenance(os.Getenv(kbArchiveMaintenanceEnv)) // archive lane logs invalid settings
	now := time.Now()
	if c.archiveControl.paused() || policy.paused || (policy.interval > 0 && now.Sub(scans.last) < policy.interval) {
		return
	}
	scans.last = now
	// A deferred full scan stays due on every kick. Check summary stamps on their own
	// cadence, before either pressure gate, while still yielding to backups and snapshots.
	if scans.summaries.IsZero() || now.Sub(scans.summaries) >= kbScanEvery {
		c.guarded(ctx, func() {
			scan, done := c.archiveControl.scan(ctx)
			defer done()
			if c.heavyDiskStep(scan, e, kbSummaryReceipts, false, e.ReconcileProjectSummaries) && scan.Err() == nil {
				scans.summaries = now
			}
		})
	}
	if !c.archiveControl.paused() {
		c.guarded(ctx, func() { c.kbCompressionLane(ctx, e, &scans.compression) })
	}
	if !c.archiveControl.paused() {
		c.kbProjectUpkeep(ctx, e, &scans.projects)
	}
}

type kbCompressionScans struct {
	kbScans
	writer      *chatCompressionWriter
	startupStep int
}

func (c *Component) chatCompressionEnabled(ctx context.Context) bool {
	set := c.Settings(ctx)
	return set != nil && !set.Off && !set.ReadOnly && !set.ChatCompressionOff
}

func (c *Component) kbCompressionLane(ctx context.Context, e *kb.Engine, scans *kbCompressionScans) {
	slot := &c.kb.chatCompression
	writer := slot.selected()
	if writer == nil || !c.chatCompressionEnabled(ctx) {
		scans.writer = nil
		return
	}
	now := time.Now()
	if scans.writer == writer && !scans.due(now) {
		return
	}
	// The full chat scan takes the same heavy-disk lock the archive scan held upstream (kb_heavy_disk.go): a host
	// tool (backup/snapshot) holding it defers this pass, and because ran is not called the scan stays due.
	session, ok := c.beginHeavyDisk(ctx, e, kbHeavyScan, true)
	if !ok {
		return
	}
	defer session.End()
	ctx = heavydisk.WithSession(ctx, session)
	scans.writer = writer
	scans.ran(now, c.compressChats(ctx, e, writer, scans))
}

func (c *Component) compressChats(ctx context.Context, e *kb.Engine, writer *chatCompressionWriter, scans *kbCompressionScans) bool {
	slot := &c.kb.chatCompression
	compressor := writer.compressor
	if writer.builtin {
		for scans.startupStep < 2 {
			if c.archiveControl.paused() || ctx.Err() != nil || memorypurge.CheckWork(ctx) != nil {
				return true
			}
			if e.SearchActive() || c.kbPolicy(e).yieldIndex {
				break
			}
			release, ok := slot.begin(writer)
			if !ok {
				return true
			}
			func() {
				defer release()
				if scans.startupStep == 0 {
					if n := e.RetagMail(); n > 0 {
						c.host.Logf("kb: %d mail chat(s) queued to be tagged again under the current rules", n)
					}
				} else if n := e.ClearStaleCompressBackoff(); n > 0 {
					c.host.Logf("kb: cleared stale compression backoff on %d chat(s) for re-run", n)
				}
			}()
			scans.startupStep++
		}
		compressor = e.ModelChatCompressor()
	}
	if c.archiveControl.paused() {
		return true
	}
	if compressor == nil {
		return false
	}
	for i, chat := range e.DueForCompression(time.Now()) {
		if c.archiveControl.paused() || i >= kbCompressMax {
			return true
		}
		if ctx.Err() != nil || !c.chatCompressionEnabled(ctx) {
			break
		}
		release, ok := slot.begin(writer)
		if !ok {
			return true
		}
		err := func() error {
			defer release()
			return e.CompressWith(ctx, chat, compressor)
		}()
		if ai.IsPaused(err) || ai.IsNotConfigured(err) {
			break // keep the work due until a model is available
		}
		if err != nil {
			c.host.Logf("kb: compress %s: %v", chat.ID, err)
		}
	}
	return false
}

type kbProjectScans struct {
	kbScans
	links time.Time
}

func (c *Component) kbProjectUpkeep(ctx context.Context, e *kb.Engine, scans *kbProjectScans) {
	// Project scans check their context between candidates. A cancelled
	// refresh leaves its project dirty and an admitted commit finishes.
	ctx, done := c.archiveControl.scan(ctx)
	defer done()
	now := time.Now()
	if scans.due(now) {
		// Share the disk lock with compression, but keep independent pressure deadlines.
		session, ok := c.beginHeavyDisk(ctx, e, kbHeavyProjects, true)
		if !ok {
			return
		}
		defer session.End()
		ctx = heavydisk.WithSession(ctx, session)
		more := false
		c.guarded(ctx, func() { more = e.RefreshProjects(ctx, kbRefreshProjectsMax) >= kbRefreshProjectsMax })
		if ctx.Err() != nil {
			return
		}
		// A finished source can close a quiet project, unless an unfinished to-do keeps it open (#9427).
		c.guarded(ctx, func() {
			if done := e.FinishProjects(now, c.ProjectBusy(ctx, e)); len(done) > 0 {
				c.host.Logf("kb: finished %d project(s) whose chats have all ended: %s", len(done), strings.Join(done, ", "))
			}
		})
		scans.ran(now, more)
	}
	if ctx.Err() == nil && now.Sub(scans.links) >= kbItemsPoll {
		c.guarded(ctx, func() {
			if n := e.DedupeProjects(ctx, 4); n > 0 {
				c.host.Logf("kb: merged %d duplicate project(s)", n)
			}
			if ctx.Err() != nil {
				return
			}
			if n := e.LinkMoments(ctx, 3); n > 0 {
				c.host.Logf("kb: linked %d Moments post(s) to projects", n)
			}
			if ctx.Err() == nil {
				scans.links = now
			}
		})
	}
}

const (
	// kbIndexEvery is the least time between two index runs that only follow the files: a run stats every file of
	// the archive (half a second at four million lines), and live messages kick a round every few seconds. A file
	// the index has not read yet costs a search one read, so nothing waits for it. A first build, an index that
	// failed a check and text deleted on purpose (kb.Store.SearchIndexWanted) do not wait.
	kbIndexEvery = 5 * time.Minute
	// A run that failed (a full disk, a directory it may not write) is not tried again at the next kick: each try
	// looks at every file and reads a batch before it fails. The next waits kbIndexRetry, twice as long after every
	// failure in a row, up to kbIndexRetryMax, whatever is asked of it meanwhile. Nothing starts a run when the wait
	// is over: it starts at the first round after that (a kick, or the loop's next tick, kbPoll at the latest). The
	// first wait is short because one kind of failure mends itself: an index that fails a check while it is merged
	// is built again by the run after, and search reads every file until then.
	kbIndexRetry    = 15 * time.Second
	kbIndexRetryMax = 5 * time.Minute
	// An index run that read this many files, or took this long, is worth a log line (a first build, the catch-up
	// after an import); the few files of an ordinary round are not.
	kbIndexSayFiles = 1000
	kbIndexSayTook  = 5 * time.Second
)

// kbTopicCallsMax is how many distill calls, then merges, one run of the topics lane makes at most.
const kbTopicCallsMax = 2

// kbTopicsLane is one run of the topics lane: knowledge points by topic (kb/topics.go; assistant.kb_topics), a couple
// of distill calls, then a couple of merges, topic workers at a time. Finding what to distill lists all chats and
// projects and checks file stamps, so it runs at most every kbScanEvery, or at the next round when either step used
// all its calls (the sources and topics past them wait for it). It reports whether it ran.
func (c *Component) kbTopicsLane(ctx context.Context, e *kb.Engine, r *kbScans) bool {
	now := time.Now()
	if !r.due(now) {
		return false
	}
	distilled := e.DistillTopics(ctx, kbTopicCallsMax)
	merged := e.RefreshTopics(ctx, kbTopicCallsMax)
	r.ran(now, distilled >= kbTopicCallsMax || merged >= kbTopicCallsMax)
	return true
}

// kbIndexRuns is what the index lane keeps between its runs.
type kbIndexRuns struct {
	last time.Time // when it last ran
	// After a run that failed: how long the next one waits, how many failed in a row, and the failure the log has
	// last (kbIndexCause): not said again while the runs fail the same way, said when they fail another way.
	wait   time.Duration
	failed int
	said   string
}

// kbIndexLane is one run of the index lane: the search index brought up to date with the files, unless the last
// run was within kbIndexEvery and nothing is asked of this one, or it failed and its wait is not over; it reports
// whether it ran. A run cut short (the manager stops) keeps what it read. The log says counts and times, and an
// error names at most a file of the index: never a file of the archive, never a word.
func (c *Component) kbIndexLane(ctx context.Context, e *kb.Engine, r *kbIndexRuns) bool {
	since := time.Since(r.last)
	if since < r.wait {
		return false
	}
	wanted := e.Store.SearchIndexWanted()
	if !wanted && since < kbIndexEvery {
		return false // before the least ordinary interval; no host sample needed on every kick
	}
	policy := c.kbPolicy(e)
	// A search already in flight, recent foreground reads or current host pressure stop a run before it stats the
	// archive. A first build/purge also waits for the stable-quiet window: it is the heaviest scan of all. The run
	// stays due and no failure backoff is recorded for this deferral.
	if policy.yieldIndex || wanted && policy.restricted {
		return false
	}
	if !wanted && since < policy.indexEvery {
		return false
	}
	// The run holds the heavy-disk lock (kb_heavy_disk.go): a host tool holding it defers the run, which stays due. The
	// run gives the lock back while it waits out pressure; a host tool that took it meanwhile ends the run early, as
	// a deferral that keeps the batches it published and records no failure backoff.
	session, ok := c.beginHeavyDisk(ctx, e, kbHeavyIndex, false)
	if !ok && ctx.Err() == nil {
		return false
	}
	defer session.End() // a panic in the update, recovered by RunLane, must not leak this process's share
	// A stopped manager still goes through the update, which returns at its first check without touching the disk:
	// the run is neither done nor failed, as before the lock.
	stats, err := e.UpdateSearchIndex(heavydisk.WithSession(ctx, session))
	session.End()
	if errors.Is(err, heavydisk.ErrBusy) {
		c.heavyDisk.yield(c.kbLogf(), kbHeavyIndex, "lock_held")
		return true
	}
	r.last = time.Now()
	switch {
	case err != nil && (ctx.Err() != nil || errors.Is(err, memorypurge.ErrRevoked)): // shutdown or a purge stopped the run
	case err != nil:
		r.wait = min(max(2*r.wait, kbIndexRetry), kbIndexRetryMax)
		r.failed++
		if cause := kbIndexCause(err); cause != r.said {
			r.said = cause
			longer := ""
			if r.wait < kbIndexRetryMax {
				longer = fmt.Sprintf("; twice as long after each further failure in a row, up to %s", kbIndexRetryMax)
			}
			c.host.Logf("kb: search index: %v (search reads the files it does not have; the next run is no sooner than %s from now, at the first round after that%s; not logged again while it fails the same way)", err, r.wait, longer)
		}
	default:
		if r.failed > 0 {
			c.host.Logf("INFO kb: search index: updating again after %d failed run(s)", r.failed)
		}
		r.wait, r.failed, r.said = 0, 0, ""
		if stats.Rebuilt || stats.Read >= kbIndexSayFiles || stats.Took >= kbIndexSayTook {
			c.host.Logf("kb: search index: read %d of %d file(s) in %s (waiting %d, dropped %d, merged %v, started again %v, yielded %s)",
				stats.Read, stats.Files, stats.Took.Round(time.Millisecond), stats.Waiting, stats.Dropped, stats.Merged, stats.Rebuilt, stats.Yielded.Round(time.Millisecond))
		}
	}
	return true
}

// kbIndexCause is what tells one failure of the index from another: what was being done, to which kind of file
// of the index, and what the system said. The operation and the file count: "permission denied" when the index's
// directory is made and "permission denied" when its manifest is written are two failures, and the second is worth
// a line after the first was put right. The file is its kind (kb.SearchIndexFileKind), not its name: a new segment,
// log or temporary file has another name at every try, and the same failure would be another one each time. An
// error that names no file is told by its innermost text.
func kbIndexCause(err error) string {
	// the text of the error err wraps last
	innermost := func(err error) string {
		for {
			next := errors.Unwrap(err)
			if next == nil {
				return err.Error()
			}
			err = next
		}
	}
	var at *fs.PathError
	var link *os.LinkError
	var call *os.SyscallError
	switch {
	case errors.As(err, &at):
		return at.Op + " " + kb.SearchIndexFileKind(at.Path) + ": " + innermost(at.Err)
	case errors.As(err, &link):
		return link.Op + " " + kb.SearchIndexFileKind(link.New) + ": " + innermost(link.Err)
	case errors.As(err, &call):
		return call.Syscall + ": " + innermost(call.Err)
	}
	return innermost(err)
}

// RunLane runs one go of l with e, under kbRun, and logs what it did when it called the model or took longer than a
// round: how long, how many calls, how many failed and how many were put off (a paused connection). A call with no
// model set up for it is none of these: the lane says once for each model use that it has no model, and once that one
// answered it again.
func (c *Component) RunLane(ctx context.Context, e *kb.Engine, l *Lane) {
	c.kb.purgeWork.RLock()
	defer c.kb.purgeWork.RUnlock()
	if st := memorypurge.StoreOf(c.host.Store()); st != nil {
		ledger, err := memorypurge.Load(ctx, st)
		if err != nil || memorypurge.ArchiveBlocked(ledger) {
			return
		}
		ctx = memorypurge.WithEpoch(ctx, st, ledger.Epoch)
	}
	st := &kbLaneStats{observe: func(use, failure string) { c.observeKBModel(ctx, use, failure) }}
	start := time.Now()
	c.guarded(ctx, func() { l.run(context.WithValue(ctx, kbLaneStatsKey{}, st), e) })
	took := time.Since(start)
	calls := st.calls.Load()
	for _, use := range st.uses(st.unset) {
		if !l.unconfigured[use] {
			if l.unconfigured == nil {
				l.unconfigured = map[string]bool{}
			}
			l.unconfigured[use] = true
			c.host.Logf("kb: %s lane: no model is set up for %s (Settings › Model configuration); not logged again until one answers", l.name, use)
		}
	}
	for _, use := range st.uses(st.answered) {
		if l.unconfigured[use] && !st.unset[use] {
			delete(l.unconfigured, use)
			c.host.Logf("kb: %s lane: a model answers %s again", l.name, use)
		}
	}
	if calls > 0 || took >= kbPoll {
		c.host.Logf("INFO kb: %s lane: %s, %d model call(s), %d failed, %d put off", l.name, took.Round(time.Second), calls, st.failed.Load(), st.putOff.Load())
	}
	c.finishKBOutageRun(ctx, len(st.failures) > 0)
}

// kbLaneStats counts a lane run's model calls (kbCountedModel, through the run's context); unset holds the model uses
// that had no model to go to, answered those a model answered, and failures the latest reason by use.
type kbLaneStats struct {
	calls, failed, putOff atomic.Int32

	mu              sync.Mutex
	unset, answered map[string]bool
	failures        map[string]string
	observe         func(use, failure string)
}

func (st *kbLaneStats) mark(set *map[string]bool, use string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if *set == nil {
		*set = map[string]bool{}
	}
	(*set)[use] = true
}

func (st *kbLaneStats) failedCall(use string, err error) {
	reason := ai.NoticeReason(err)
	st.mu.Lock()
	if st.failures == nil {
		st.failures = make(map[string]string)
	}
	st.failures[use] = reason
	st.mu.Unlock()
	if st.observe != nil {
		st.observe(use, reason)
	}
}

// uses lists set, sorted; for the run's end, when no call is left.
func (st *kbLaneStats) uses(set map[string]bool) []string {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make([]string, 0, len(set))
	for use := range set {
		out = append(out, use)
	}
	sort.Strings(out)
	return out
}

type kbLaneStatsKey struct{}

// kbCountedModel counts each call in the lane run its context belongs to; calls from elsewhere (tools, the history
// import) carry none and are not counted. A call cancelled with its run counts as nothing; one that ran out of its own
// time (DeadlineExceeded) failed.
type kbCountedModel struct {
	use string
	m   kb.Model
}

func kbCounted(use string, m kb.Model) kb.Model {
	if m == nil {
		return nil
	}
	return kbCountedModel{use, m}
}

func (c kbCountedModel) JSONMax(ctx context.Context, system, user string, maxTokens int, out any) error {
	return c.record(ctx, c.m.JSONMax(ctx, system, user, maxTokens, out))
}

func (c kbCountedModel) JSONMaxNoThinking(ctx context.Context, system, user string, maxTokens int, out any) error {
	type noThinkingModel interface {
		JSONMaxNoThinking(ctx context.Context, system, user string, maxTokens int, out any) error
	}
	var err error
	if nt, ok := c.m.(noThinkingModel); ok {
		err = nt.JSONMaxNoThinking(ctx, system, user, maxTokens, out)
	} else {
		err = c.m.JSONMax(ctx, system, user, maxTokens, out)
	}
	return c.record(ctx, err)
}

func (c kbCountedModel) record(ctx context.Context, err error) error {
	if st, ok := ctx.Value(kbLaneStatsKey{}).(*kbLaneStats); ok {
		switch {
		case errors.Is(err, context.Canceled): // the run was stopped (shutdown): neither answered nor failed
		case ai.IsPaused(err):
			st.putOff.Add(1)
		case ai.IsNotConfigured(err): // no model set up: no call was made
			st.mark(&st.unset, c.use)
		case err != nil:
			st.calls.Add(1)
			st.failed.Add(1)
			st.failedCall(c.use, err)
		default:
			st.calls.Add(1)
			st.mark(&st.answered, c.use)
			if st.observe != nil {
				st.observe(c.use, "")
			}
		}
	}
	return err
}
