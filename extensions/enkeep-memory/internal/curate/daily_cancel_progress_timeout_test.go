package curate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/pressure"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestDailyCancelProgress_HeartbeatProgressVsStall verifies two invariants:
//  1. When checkpoint-persisted counters advance (e.g. during S3 replay with
//     zero model calls), HeartbeatOnce persists updated_at and logs progress.
//  2. When nothing advances (a genuine stall), HeartbeatOnce emits a heartbeat
//     log with increasing since_progress seconds WITHOUT touching meta.json's
//     updated_at, and preserves the existing meta.json JSON schema (0.7.62
//     compatibility).
func TestDailyCancelProgress_HeartbeatProgressVsStall(t *testing.T) {
	dir := t.TempDir()
	nowMu := sync.Mutex{}
	cur := time.Date(2026, 12, 20, 4, 0, 0, 0, time.UTC)
	now := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return cur
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		cur = cur.Add(d)
		nowMu.Unlock()
	}

	var logMu sync.Mutex
	var logs []string
	logf := func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}

	cp, err := openDailyCheckpoint(dir, "2026-12-20", false, now, logf)
	if err != nil {
		t.Fatalf("openDailyCheckpoint: %v", err)
	}
	defer cp.stop(true, "test-done")

	prog := newPassProgress("2026-12-20", cp, time.Hour, now, logf)
	cp.setProgress(prog)
	cp.begin(DailyStageS3)

	// Record one reply so meta has a known key, then simulate a replay lookup.
	req := model.Request{Step: "consolidate", User: "synthetic consolidate batch 1"}
	key := cp.replyKey(req)
	cp.recordReply(key, "consolidate", model.Response{Text: `{"decisions":[]}`, Model: "synth"})
	cp.flushMetaIfDirty()

	metaBeforeStall, err := readDailyMeta(cp.dir)
	if err != nil {
		t.Fatalf("readDailyMeta before stall: %v", err)
	}
	updatedBeforeStall := metaBeforeStall.UpdatedAt
	if updatedBeforeStall == "" {
		t.Fatal("expected non-empty updated_at after initial record")
	}

	// Verify meta.json schema contains only expected legacy keys (no new fields).
	rawMeta, err := os.ReadFile(filepath.Join(cp.dir, dailyMetaFile))
	if err != nil {
		t.Fatalf("read raw meta.json: %v", err)
	}
	var rawObj map[string]any
	if err := json.Unmarshal(rawMeta, &rawObj); err != nil {
		t.Fatalf("unmarshal raw meta.json: %v", err)
	}
	for _, forbidden := range []string{"heartbeat_at", "since_progress", "replay_misses", "items"} {
		if _, exists := rawObj[forbidden]; exists {
			t.Fatalf("meta.json schema added unexpected key %q", forbidden)
		}
	}

	// Stall for 60s and 120s with zero progress: updated_at MUST NOT move,
	// while heartbeat logs report increasing since_progress.
	advance(60 * time.Second)
	prog.HeartbeatOnce()
	metaAfterStall1, err := readDailyMeta(cp.dir)
	if err != nil {
		t.Fatalf("readDailyMeta after 60s stall: %v", err)
	}
	if metaAfterStall1.UpdatedAt != updatedBeforeStall {
		t.Fatalf("stall heartbeat mutated updated_at: got %q want %q", metaAfterStall1.UpdatedAt, updatedBeforeStall)
	}

	advance(60 * time.Second)
	prog.HeartbeatOnce()
	metaAfterStall2, err := readDailyMeta(cp.dir)
	if err != nil {
		t.Fatalf("readDailyMeta after 120s stall: %v", err)
	}
	if metaAfterStall2.UpdatedAt != updatedBeforeStall {
		t.Fatalf("second stall heartbeat mutated updated_at: got %q want %q", metaAfterStall2.UpdatedAt, updatedBeforeStall)
	}

	// Real progress via replay hit (zero model calls): metaDirty becomes true
	// and the next heartbeat flushes meta.json with an advanced updated_at.
	advance(30 * time.Second)
	if _, ok := cp.lookupForStep(key, "consolidate"); !ok {
		t.Fatal("expected replay hit for recorded consolidate key")
	}
	prog.HeartbeatOnce()
	metaAfterReplay, err := readDailyMeta(cp.dir)
	if err != nil {
		t.Fatalf("readDailyMeta after replay: %v", err)
	}
	if metaAfterReplay.UpdatedAt == updatedBeforeStall {
		t.Fatalf("heartbeat did not flush updated_at after genuine replay progress (%q)", metaAfterReplay.UpdatedAt)
	}
	if metaAfterReplay.Replayed != 1 {
		t.Fatalf("replayed = %d, want 1", metaAfterReplay.Replayed)
	}

	logMu.Lock()
	joined := strings.Join(logs, "\n")
	logMu.Unlock()
	if !strings.Contains(joined, "since_progress=60s") {
		t.Fatalf("expected 60s stall heartbeat in logs, got:\n%s", joined)
	}
	if !strings.Contains(joined, "since_progress=120s") {
		t.Fatalf("expected 120s stall heartbeat in logs, got:\n%s", joined)
	}
	if !strings.Contains(joined, "stage=S3_consolidate") || !strings.Contains(joined, "replayed=1") {
		t.Fatalf("expected stage and replayed counters in heartbeat logs, got:\n%s", joined)
	}
}

// TestDailyCancelProgress_StageLogsAndReplayKeyMiss checks that an uninterrupted
// pass emits structured, content-free stage start/done logs for S1..S4c and
// that a resumed pass with a drifted request key logs a replay key miss.
func TestDailyCancelProgress_StageLogsAndReplayKeyMiss(t *testing.T) {
	dir := t.TempDir()
	mdl := newCkptStepModel(ckptClock())
	c := openCkptCurator(t, dir, mdl, ckptClock(), true)
	var logMu sync.Mutex
	var logs []string
	c.Logf = func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}
	c.DailyHeartbeatInterval = 20 * time.Millisecond

	if _, err := c.RunDaily(context.Background(), ckptDay, false); err != nil {
		t.Fatalf("RunDaily: %v", err)
	}

	logMu.Lock()
	allLogs := strings.Join(logs, "\n")
	logMu.Unlock()

	for _, want := range []string{
		"stage S1 start",
		"stage read+triage done:",
		"stage S2 start:",
		"stage S2 done:",
		"stage S3 start:",
		"stage S3 sub=clean_relations start",
		"stage S3 sub=learn_types start",
		"stage S3 sub=settle start",
		"stage S3 done:",
		"stage S4a start",
		"stage S4a done:",
		"stage S4c start",
		"stage S4c done:",
	} {
		if !strings.Contains(allLogs, want) {
			t.Errorf("missing expected stage log %q in:\n%s", want, allLogs)
		}
	}
	for _, sensitive := range []string{"Before servicing the", "placeholder"} {
		if strings.Contains(allLogs, sensitive) {
			t.Fatalf("stage/heartbeat logs leaked sensitive text %q", sensitive)
		}
	}

	// Replay key miss detection on a resumed checkpoint.
	cpDir := t.TempDir()
	now := func() time.Time { return time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC) }
	var missLogs []string
	missLogf := func(format string, args ...any) {
		missLogs = append(missLogs, fmt.Sprintf(format, args...))
	}
	cp1, err := openDailyCheckpoint(cpDir, "2026-12-20", false, now, missLogf)
	if err != nil {
		t.Fatalf("openDailyCheckpoint 1: %v", err)
	}
	cp1.begin(DailyStageS3)
	origKey := cp1.replyKey(model.Request{Step: "consolidate", User: "original-batch-payload"})
	cp1.recordReply(origKey, "consolidate", model.Response{Text: `{"decisions":[]}`, Model: "synth"})
	cp1.stop(true, "interrupted")

	cp2, err := openDailyCheckpoint(cpDir, "2026-12-20", false, now, missLogf)
	if err != nil {
		t.Fatalf("openDailyCheckpoint 2: %v", err)
	}
	defer cp2.stop(true, "test-done")
	cp2.begin(DailyStageS3)
	driftedKey := cp2.replyKey(model.Request{Step: "consolidate", User: "drifted-batch-payload"})
	if _, ok := cp2.lookupForStep(driftedKey, "consolidate"); ok {
		t.Fatal("expected drifted key to miss stored checkpoint reply")
	}
	_, _, misses := cp2.replayStats()
	if misses != 1 {
		t.Fatalf("replay misses = %d, want 1", misses)
	}
	joinedMiss := strings.Join(missLogs, "\n")
	if !strings.Contains(joinedMiss, "replay key miss: stage=S3_consolidate step=consolidate misses=1") {
		t.Fatalf("expected replay key miss log, got:\n%s", joinedMiss)
	}
}

// seedColdTailEntries seeds > dailyYieldStride*2 cold-tiered entries (mixing
// relations, typed actions, and settle-eligible entries) into dir so that
// every S3 init & tail streaming loop crosses multiple 256-item check strides.
func seedColdTailEntries(t *testing.T, dir string) {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	const nCold = dailyYieldStride*2 + 64
	for i := 0; i < nCold; i++ {
		id := fmt.Sprintf("synth-cold-tail-%04d", i)
		e := &entry.Entry{
			ID:     id,
			Facet:  entry.Workflow,
			Grain:  entry.Action,
			Status: entry.Candidate,
			Origin: entry.Behavior,
			Type:   fmt.Sprintf("synth_type_%02d", i%5),
			Text:   fmt.Sprintf("Synthetic cold tail entry %04d for traversal", i),
			First:  "2026-01-01",
			Last:   "2026-01-02",
			Count:  1,
			Evidence: []entry.Evidence{{
				Source: entry.SrcChat,
				Ref:    fmt.Sprintf("chats/cold-tail-%04d", i),
				Day:    "2026-01-02",
				N:      1,
			}},
		}
		if i%4 == 0 {
			e.Facet = entry.World
			e.Predicate = "owns"
			e.Subject = "Owner"
			e.Object = fmt.Sprintf("item-%04d", i)
		}
		st.S.Entries[id] = e
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if err := st.Retier(ckptDay); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestDailyCancelProgress_PerStageAndSubstageMidLoopCancelResume is Traversal
// Suite #1: cancels a real cold-tier-enabled RunDaily once inside every stage
// and mid-loop inside every S3 tail sub-stage (clean_relations, learn_types,
// settle) as well as S3 init cold scans, verifies zero partial disk writes on
// the aborted pass, resumes, and asserts exact full-state equivalence against
// an uninterrupted reference run.
func TestDailyCancelProgress_PerStageAndSubstageMidLoopCancelResume(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")

	refDir := t.TempDir()
	seedColdTailEntries(t, refDir)
	refModel := newCkptStepModel(ckptClock())
	ref := openCkptCurator(t, refDir, refModel, ckptClock(), false)
	if !ref.St.S.HasColdStore() {
		t.Fatal("expected cold store in reference curator")
	}
	if _, err := ref.RunDaily(context.Background(), ckptDay, false); err != nil {
		t.Fatalf("reference RunDaily: %v", err)
	}
	wantPrint := ckptFingerprint(t, refDir)
	wantUsage := ckptUsageRows(t, ref.St)

	type cancelPoint struct {
		name      string
		stageHook string // cancel when DailyStageHook hits this stage
		logCancel string // cancel immediately when this stage start log is emitted
		logArm    string // arm ColdStreamHook to cancel mid-loop after this log appears
		pauseBG   bool   // if true, trigger pause_background instead of ctx.Cancel
	}
	points := []cancelPoint{
		{name: "S1_stage_boundary", stageHook: DailyStageS1},
		{name: "S2_stage_boundary", stageHook: DailyStageS2},
		{name: "S3_stage_boundary", stageHook: DailyStageS3},
		{name: "S3_init_cold_midloop_cancel", logArm: "stage S2 done:"},
		{name: "S3_init_cold_midloop_pause", logArm: "stage S2 done:", pauseBG: true},
		{name: "S3_sub_clean_relations_midloop", logArm: "stage S3 sub=clean_relations start"},
		{name: "S3_sub_clean_relations_pause", logArm: "stage S3 sub=clean_relations start", pauseBG: true},
		{name: "S3_sub_learn_types_midloop", logArm: "stage S3 sub=learn_types start"},
		{name: "S3_sub_settle_midloop", logArm: "stage S3 sub=settle start"},
		{name: "S4a_stage_start", logCancel: "stage S4a start"},
		{name: "S4c_stage_boundary", stageHook: DailyStageS4c},
	}

	for _, pt := range points {
		t.Run(pt.name, func(t *testing.T) {
			dir := t.TempDir()
			seedColdTailEntries(t, dir)
			firstModel := newCkptStepModel(ckptClock())
			c1 := openCkptCurator(t, dir, firstModel, ckptClock(), false)
			preRunPrint := ckptFingerprint(t, dir)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			var armed atomic.Bool
			var triggered atomic.Bool
			var paused atomic.Bool
			if pt.pauseBG {
				c1.IsPaused = func() bool { return paused.Load() }
			}
			if pt.stageHook != "" {
				c1.DailyStageHook = func(stage string) {
					if stage == pt.stageHook && triggered.CompareAndSwap(false, true) {
						cancel()
					}
				}
			}
			if pt.logCancel != "" || pt.logArm != "" {
				c1.Logf = func(format string, args ...any) {
					msg := fmt.Sprintf(format, args...)
					if pt.logCancel != "" && strings.Contains(msg, pt.logCancel) && triggered.CompareAndSwap(false, true) {
						cancel()
					}
					if pt.logArm != "" && strings.Contains(msg, pt.logArm) {
						armed.Store(true)
					}
				}
			}
			if pt.logArm != "" {
				c1.St.S.ColdStreamHook = func() {
					if armed.Load() && triggered.CompareAndSwap(false, true) {
						if pt.pauseBG {
							paused.Store(true)
						} else {
							cancel()
						}
					}
				}
			}

			savesBefore := c1.St.StateSaveCount()
			_, err := c1.RunDaily(ctx, ckptDay, false)
			if !triggered.Load() {
				t.Fatalf("cancel point %s was never reached during RunDaily (err=%v)", pt.name, err)
			}
			if pt.pauseBG {
				if !errors.Is(err, ErrBackgroundPaused) {
					t.Fatalf("paused RunDaily err = %v, want ErrBackgroundPaused", err)
				}
			} else {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("cancelled RunDaily err = %v, want context.Canceled", err)
				}
				if got := c1.St.StateSaveCount() - savesBefore; got != 0 {
					t.Fatalf("aborted pass saved state.json %d time(s), want 0", got)
				}
			}
			if midPrint := ckptFingerprint(t, dir); midPrint != preRunPrint {
				t.Fatalf("aborted pass mutated state on disk:\n--- got\n%s\n--- want\n%s", midPrint, preRunPrint)
			}

			// Resume on the same directory and verify exact state equivalence.
			secondModel := newCkptStepModel(ckptClock())
			c2 := openCkptCurator(t, dir, secondModel, ckptClock(), false)
			if _, err := c2.RunDaily(context.Background(), ckptDay, false); err != nil {
				t.Fatalf("resumed RunDaily after %s: %v", pt.name, err)
			}
			assertCkptEqual(t, ckptFingerprint(t, dir), wantPrint, "resumed pass after "+pt.name)
			assertCkptUsageEqual(t, ckptUsageRows(t, c2.St), wantUsage, "resumed pass after "+pt.name)
		})
	}
}

// ---- Traversal Suite #2: Per-RPC Stage-1 Timeout Traversal --------------------------------------------------------

type s1CallRecord struct {
	seq      int
	kind     string
	isCommon bool
}

// countingTimeoutPlatform implements both kbsrc.Source and hubapi.LedgerReader,
// records every Stage-1 RPC in deterministic order, verifies St.Lock is never
// held during any network wait, and can inject a genuine timeout (blocking
// until ctx.Done()) on any exact 1-based RPC index.
type countingTimeoutPlatform struct {
	hubapi.None
	mu           sync.Mutex
	st           *store.Store
	s1Done       *atomic.Bool
	lockHeldErr  string
	timeoutAtSeq int // 1-based RPC index to block until ctx.Done(); 0 = none
	seq          int
	calls        []s1CallRecord
	timedOutHits int

	owner    wire.KBOwner
	recent   []wire.KBEntry
	lists    map[string][]wire.KBEntry
	details  map[string]wire.KBDetail
	days     map[string]wire.KBDayResult
	ledger   []hubapi.LedgerEntry
	ledgerFn func(ctx context.Context) ([]hubapi.LedgerEntry, error)
}

func (p *countingTimeoutPlatform) checkCall(ctx context.Context, kind string, isCommon bool) error {
	if p.s1Done != nil && p.s1Done.Load() {
		return ctx.Err()
	}
	// Requirement #7: never hold St.Lock while waiting on a network RPC.
	if p.st != nil {
		if p.st.TryLock() {
			p.st.Unlock()
		} else {
			p.mu.Lock()
			if p.lockHeldErr == "" {
				p.lockHeldErr = fmt.Sprintf("St.Lock was held during network RPC %s", kind)
			}
			p.mu.Unlock()
		}
	}
	p.mu.Lock()
	p.seq++
	seq := p.seq
	p.calls = append(p.calls, s1CallRecord{seq: seq, kind: kind, isCommon: isCommon})
	shouldTimeout := p.timeoutAtSeq > 0 && seq == p.timeoutAtSeq
	p.mu.Unlock()

	if shouldTimeout {
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			p.mu.Lock()
			if p.lockHeldErr == "" {
				p.lockHeldErr = fmt.Sprintf("RPC #%d (%s) called without Stage-1 timeout deadline", seq, kind)
			}
			p.mu.Unlock()
			return fmt.Errorf("missing timeout deadline on %s", kind)
		}
		<-ctx.Done()
		p.mu.Lock()
		p.timedOutHits++
		p.mu.Unlock()
		return ctx.Err()
	}
	return ctx.Err()
}

func (p *countingTimeoutPlatform) Owner(ctx context.Context) (wire.KBOwner, error) {
	if err := p.checkCall(ctx, "kb.owner", true); err != nil {
		return wire.KBOwner{}, err
	}
	return p.owner, nil
}

func (p *countingTimeoutPlatform) Recent(ctx context.Context, _, _ time.Time) ([]wire.KBEntry, error) {
	if err := p.checkCall(ctx, "kb.recent", true); err != nil {
		return nil, err
	}
	return slices.Clone(p.recent), nil
}

func (p *countingTimeoutPlatform) List(ctx context.Context, kind string) ([]wire.KBEntry, error) {
	if err := p.checkCall(ctx, "kb.list:"+kind, true); err != nil {
		return nil, err
	}
	return slices.Clone(p.lists[kind]), nil
}

func (p *countingTimeoutPlatform) Get(ctx context.Context, kind, id string) (wire.KBDetail, error) {
	isCommon := kind == "projects"
	if err := p.checkCall(ctx, "kb.get:"+kind+"/"+id, isCommon); err != nil {
		return wire.KBDetail{}, err
	}
	d, ok := p.details[kind+"/"+id]
	if !ok {
		return wire.KBDetail{}, fmt.Errorf("missing fixture %s/%s", kind, id)
	}
	return d, nil
}

func (p *countingTimeoutPlatform) Day(ctx context.Context, chat, day string) (wire.KBDayResult, error) {
	if err := p.checkCall(ctx, "kb.day:"+chat+"/"+day, false); err != nil {
		return wire.KBDayResult{}, err
	}
	return p.days[chat+"/"+day], nil
}

func (p *countingTimeoutPlatform) Update(context.Context, wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	return nil, nil
}

func (p *countingTimeoutPlatform) Ledger(ctx context.Context, _ hubapi.LedgerQuery) ([]hubapi.LedgerEntry, error) {
	if p.ledgerFn != nil {
		if err := p.checkCall(ctx, "hub.ledger", true); err != nil {
			return nil, err
		}
		return p.ledgerFn(ctx)
	}
	if err := p.checkCall(ctx, "hub.ledger", true); err != nil {
		return nil, err
	}
	return slices.Clone(p.ledger), nil
}

func buildFullS1Platform(day string) *countingTimeoutPlatform {
	ts := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	prevDay := "2026-12-19"
	return &countingTimeoutPlatform{
		owner: wire.KBOwner{Name: "Synthetic Owner", Aliases: []string{"OwnerAlias"}},
		recent: []wire.KBEntry{
			// 1) DM chat with person member (triggers Get:chats, Day, Get:people, speakerOwner)
			{Kind: "chats", ID: "dm1", Name: "DM One", Updated: ts},
			// 2) Group chat where owner did not speak on day (triggers ownerLast Day(prevDay) + Get:people)
			{Kind: "chats", ID: "grp1", Name: "Group One", Updated: ts},
			// 3) Doc pickup (observed today, written earlier)
			{Kind: "docs", ID: "doc1", Name: "Doc One", Updated: ts.Add(-48 * time.Hour), Seen: ts},
		},
		lists: map[string][]wire.KBEntry{
			"people": {
				{Kind: "people", ID: "p1", Name: "Person One", Updated: ts},
				{Kind: "people", ID: "p2", Name: "Person Two", Updated: ts},
			},
			"projects": {
				{Kind: "projects", ID: "proj1", Name: "Project Alpha", Updated: ts},
			},
			"recordings": {
				// Extra recording discovered via List("recordings") -> triggers scanRecordingUnits + resolveAttendeePeople + Get:recordings
				{Kind: "recordings", ID: "rec1", Name: "Rec One", Updated: ts},
			},
		},
		details: map[string]wire.KBDetail{
			"chats/dm1": {
				Kind: "chats", ID: "dm1",
				Meta: json.RawMessage(`{"id":"dm1","name":"DM One","kind":"dm","people":["p1"]}`),
			},
			"chats/grp1": {
				Kind: "chats", ID: "grp1",
				Meta: json.RawMessage(`{"id":"grp1","name":"Group One","kind":"group","people":["p1","p2"]}`),
			},
			"docs/doc1": {
				Kind: "docs", ID: "doc1",
				Meta: json.RawMessage(`{"id":"doc1","name":"Doc One","kind":"doc","author":"Synthetic Owner","people":["p1"],"content":"Synthetic project alpha milestone plan."}`),
			},
			"people/p1": {
				Kind: "people", ID: "p1",
				Meta: json.RawMessage(`{"id":"p1","name":"Person One","aliases":["P1"]}`),
			},
			"people/p2": {
				Kind: "people", ID: "p2",
				Meta: json.RawMessage(`{"id":"p2","name":"Person Two","aliases":["P2"]}`),
			},
			"projects/proj1": {
				Kind: "projects", ID: "proj1",
				Meta: json.RawMessage(`{"id":"proj1","name":"Project Alpha","aliases":["Alpha"]}`),
			},
			"recordings/rec1": {
				Kind:    "recordings",
				ID:      "rec1",
				Meta:    json.RawMessage(`{"id":"rec1","name":"Rec One","kind":"recording","started_at":"2026-12-20T09:00:00Z","source_rev":"1|1|rev1","minutes_version":1}`),
				Minutes: json.RawMessage(`{"title":"Rec One","attendees":["Person One"],"start":"2026-12-20T09:00:00Z","summary":"Synthetic recording discussion on Project Alpha."}`),
			},
		},
		days: map[string]wire.KBDayResult{
			"dm1/" + day: {
				Day: day,
				Messages: []wire.KBDayMessage{
					{N: 1, Text: "10:00 Me: Working on Project Alpha release checklist."},
					{N: 2, Text: "10:01 " + srcs.SpeakerRelayCand + ": we should keep Project Alpha milestones tight"},
				},
			},
			"grp1/" + day: {
				Day:  day,
				Prev: prevDay,
				Messages: []wire.KBDayMessage{
					{N: 1, Text: "11:00 Person One: Syncing on Project Alpha."},
					{N: 2, Text: "11:01 Person Two: Sounds good."},
				},
			},
			"grp1/" + prevDay: {
				Day: prevDay,
				Messages: []wire.KBDayMessage{
					{N: 1, Text: "09:00 Me: Checking in on Group One."},
				},
			},
		},
		ledger: []hubapi.LedgerEntry{
			{By: "user", Quote: "we should keep Project Alpha milestones tight"},
		},
	}
}

func newFullS1Curator(t *testing.T, dir string, plat *countingTimeoutPlatform) (*Curator, *store.Store) {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	// Enable onboarding focus + active backfill so focusFirst also runs its List("projects") call in S1.
	// Pre-seed contacts cursor so this pass exercises day-of S1 reads (without 28-day warmup fan-out).
	st.Lock()
	st.S.Backfill = &store.Backfill{From: "2026-12-19", To: "2026-12-20"}
	st.S.Onboarding = &entry.Onboarding{Focus: []string{"Project Alpha"}}
	if st.S.Cursors == nil {
		st.S.Cursors = map[string]string{}
	}
	st.S.Cursors[contactsCursor] = "2026-12-19"
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	plat.st = st

	cfg := Defaults()
	cfg.Language = "en"
	cfg.ModelPrimary = []string{"synth-primary"}
	m := &funcModel{answer: func(step string, _ map[string]any) any {
		switch step {
		case "daily":
			return map[string]any{"observations": []any{}}
		default:
			return map[string]any{}
		}
	}}
	return &Curator{
		Src:               plat,
		Hub:               plat,
		St:                st,
		Model:             m,
		Cfg:               cfg,
		Loc:               time.UTC,
		Now:               func() time.Time { return time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC) },
		Logf:              func(string, ...any) {},
		Stage1ReadTimeout: 25 * time.Millisecond,
	}, st
}

// TestDailyStage1ReadTimeouts_PerRPCTimeoutTraversal is Traversal Suite #2:
// counts every single Stage-1 RPC N made by a clean RunDaily pass (including
// Owner, Recent, List:recordings/people/projects, Get:chats/docs/recordings/
// people/projects, Day, ownerLast Day, Ledger, and focusFirst List:projects),
// verifies St.Lock is never held during any network RPC, and then times out
// RPC #1, #2, ..., #N one by one. Every single k must yield one of ONLY two
// legal outcomes:
//   - recovered on end-of-S1 retry with exact baseline state equivalence; OR
//   - failed day with ErrDailyStage1ReadTimeout (NOT context.DeadlineExceeded),
//     DoneCount == 0, zero poisoned cache, and a clean retry on the SAME Curator
//     matching baseline state.
func TestDailyStage1ReadTimeouts_PerRPCTimeoutTraversal(t *testing.T) {
	const day = "2026-12-20"

	// Baseline pass: record exact RPC sequence and baseline state fingerprint.
	baseDir := t.TempDir()
	basePlat := buildFullS1Platform(day)
	baseCur, _ := newFullS1Curator(t, baseDir, basePlat)
	// Capture ONLY Stage-1 RPCs (stop recording once S1 finishes, before S4a/S4c).
	var s1Done atomic.Bool
	basePlat.s1Done = &s1Done
	baseCur.DailyStageHook = func(stage string) {
		if stage == DailyStageS1 {
			s1Done.Store(true)
		}
	}
	if _, err := baseCur.RunDaily(context.Background(), day, false); err != nil {
		t.Fatalf("baseline RunDaily: %v", err)
	}
	if basePlat.lockHeldErr != "" {
		t.Fatalf("baseline lock violation: %s", basePlat.lockHeldErr)
	}
	baseCalls := slices.Clone(basePlat.calls)
	if len(baseCalls) < 12 {
		t.Fatalf("expected >= 12 Stage-1 RPCs in baseline, got %d: %+v", len(baseCalls), baseCalls)
	}
	// Verify every required platform read kind was exercised in the baseline.
	seenKind := func(prefix string) bool {
		for _, c := range baseCalls {
			if strings.HasPrefix(c.kind, prefix) {
				return true
			}
		}
		return false
	}
	for _, req := range []string{
		"kb.owner", "kb.recent", "kb.list:recordings", "kb.list:people", "kb.list:projects",
		"kb.get:chats/", "kb.get:docs/", "kb.get:recordings/", "kb.get:people/", "kb.get:projects/",
		"kb.day:dm1/", "kb.day:grp1/2026-12-19", "hub.ledger",
	} {
		if !seenKind(req) {
			t.Fatalf("baseline did not exercise required RPC %q; calls=%+v", req, baseCalls)
		}
	}
	wantPrint := ckptFingerprint(t, baseDir)

	for _, rec := range baseCalls {
		t.Run(fmt.Sprintf("rpc_%02d_%s", rec.seq, rec.kind), func(t *testing.T) {
			dir := t.TempDir()
			plat := buildFullS1Platform(day)
			plat.timeoutAtSeq = rec.seq
			var subS1Done atomic.Bool
			plat.s1Done = &subS1Done
			c, st := newFullS1Curator(t, dir, plat)
			c.DailyStageHook = func(stage string) {
				if stage == DailyStageS1 {
					subS1Done.Store(true)
				}
			}

			_, err := c.RunDaily(context.Background(), day, false)
			if plat.lockHeldErr != "" {
				t.Fatalf("St.Lock violation during timeout traversal: %s", plat.lockHeldErr)
			}
			if plat.timedOutHits != 1 {
				t.Fatalf("RPC #%d (%s) was not genuinely timed out (hits=%d, err=%v)", rec.seq, rec.kind, plat.timedOutHits, err)
			}

			if err == nil {
				// kb.list:people is optional-degraded on timeout: the pass completes cleanly
				// without failing the day and without retrying the people list that day.
				if rec.kind == "kb.list:people" {
					return
				}
				// Outcome A: unit-scoped read recovered on end-of-S1 retry.
				if rec.isCommon {
					t.Fatalf("common read #%d (%s) timed out but RunDaily succeeded instead of failing the day", rec.seq, rec.kind)
				}
				assertCkptEqual(t, ckptFingerprint(t, dir), wantPrint, fmt.Sprintf("recovered pass after timeout on #%d (%s)", rec.seq, rec.kind))
				return
			}

			// Outcome B: whole day failed cleanly.
			if !errors.Is(err, ErrDailyStage1ReadTimeout) {
				t.Fatalf("RPC #%d (%s) err = %v, want ErrDailyStage1ReadTimeout", rec.seq, rec.kind, err)
			}
			if errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("RPC #%d (%s): ErrDailyStage1ReadTimeout must NOT wrap context.DeadlineExceeded: %v", rec.seq, rec.kind, err)
			}
			if dc, derr := st.DoneCount(); derr != nil || dc != 0 {
				t.Fatalf("RPC #%d (%s): DoneCount = %d (err=%v), want 0", rec.seq, rec.kind, dc, derr)
			}
			// Verify no failed/timed-out read poisoned any cache.
			if c.who != nil {
				c.who.mu.Lock()
				for pid, person := range c.who.details {
					if person.Name == "" {
						c.who.mu.Unlock()
						t.Fatalf("RPC #%d (%s): poisoned empty person detail cached for %q", rec.seq, rec.kind, pid)
					}
				}
				c.who.mu.Unlock()
			}
			if rec.kind == "hub.ledger" && c.ledger != nil {
				c.ledger.mu.Lock()
				cached := !c.ledger.at.IsZero()
				c.ledger.mu.Unlock()
				if cached {
					t.Fatalf("RPC #%d (hub.ledger): timed-out ledger read poisoned ledgerCache.at", rec.seq)
				}
			}

			// Re-run on the SAME Curator with timeout disabled: if any cache was
			// poisoned, this retry will diverge from baseline or fail.
			plat.mu.Lock()
			plat.timeoutAtSeq = 0
			plat.mu.Unlock()
			if _, retryErr := c.RunDaily(context.Background(), day, false); retryErr != nil {
				t.Fatalf("clean retry on same Curator after RPC #%d (%s) failed: %v", rec.seq, rec.kind, retryErr)
			}
			assertCkptEqual(t, ckptFingerprint(t, dir), wantPrint, fmt.Sprintf("clean retry on same Curator after RPC #%d (%s)", rec.seq, rec.kind))
		})
	}
}

// TestDailyStage1ReadTimeouts_EdgeCases tests 3-consecutive abort, persistent
// single-unit retry failure, parent cancellation vs timeout separation,
// S2 recordingVersion timeout & cancel, 60-doc pickup quota preservation
// across retry, cold-tier I/O failure in S3, and ledger non-timeout errors.
func TestDailyStage1ReadTimeouts_EdgeCases(t *testing.T) {
	const day = "2026-12-20"

	t.Run("three_consecutive_unit_timeouts_abort_immediately", func(t *testing.T) {
		kb, _ := synthTimeoutKBEntries(day, "c1", "c2", "c3", "c4", "c5")
		kb.unitTimeouts["chats/c1"] = 5
		kb.unitTimeouts["chats/c2"] = 5
		kb.unitTimeouts["chats/c3"] = 5
		c, _ := newTimeoutTestCurator(t, kb)

		s1Ctx := withStage1ReadBudget(context.Background(), day, c.stage1ReadTimeout())
		_, refused, err := c.unitsWhereForKindsWithStatsAndResolutions(s1Ctx, day, nil, nil, nil, nil)
		if !errors.Is(err, ErrDailyStage1ReadTimeout) {
			t.Fatalf("err = %v, want ErrDailyStage1ReadTimeout", err)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("ErrDailyStage1ReadTimeout must not wrap context.DeadlineExceeded: %v", err)
		}
		if refused != 0 {
			t.Fatalf("refusedSkipped = %d, want 0", refused)
		}
		kb.mu.Lock()
		a4, a5, a1 := kb.unitAttempts["chats/c4"], kb.unitAttempts["chats/c5"], kb.unitAttempts["chats/c1"]
		kb.mu.Unlock()
		if a4 != 0 || a5 != 0 || a1 != 1 {
			t.Fatalf("expected immediate abort after 3 consecutive timeouts: c1=%d c4=%d c5=%d", a1, a4, a5)
		}
	})

	t.Run("persistent_unit_timeout_fails_retry_without_done_or_deadline_exceeded", func(t *testing.T) {
		kb, _ := synthTimeoutKBEntries(day, "c1", "c2")
		kb.unitTimeouts["chats/c1"] = 5
		c, st := newTimeoutTestCurator(t, kb)

		_, err := c.RunDaily(context.Background(), day, false)
		if !errors.Is(err, ErrDailyStage1ReadTimeout) {
			t.Fatalf("RunDaily err = %v, want ErrDailyStage1ReadTimeout", err)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("ErrDailyStage1ReadTimeout must not wrap context.DeadlineExceeded: %v", err)
		}
		if dc, derr := st.DoneCount(); derr != nil || dc != 0 {
			t.Fatalf("DoneCount = %d (err=%v), want 0", dc, derr)
		}
	})

	t.Run("parent_cancel_is_not_classified_as_timeout", func(t *testing.T) {
		kb, _ := synthTimeoutKBEntries(day, "c1", "c2")
		kb.unitTimeouts["chats/c1"] = 5
		c, _ := newTimeoutTestCurator(t, kb)
		c.Stage1ReadTimeout = 5 * time.Second

		ctx, cancel := context.WithCancel(context.Background())
		kb.onGet = func(_ context.Context, kind, id string) {
			if kind == "chats" && id == "c1" {
				go func() {
					time.Sleep(15 * time.Millisecond)
					cancel()
				}()
			}
		}

		_, err := c.RunDaily(ctx, day, false)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("parent cancel err = %v, want context.Canceled", err)
		}
		if errors.Is(err, ErrDailyStage1ReadTimeout) {
			t.Fatalf("parent cancel must NOT be classified as ErrDailyStage1ReadTimeout: %v", err)
		}
	})

	t.Run("s2_recording_version_timeout_and_cancel_fail_day", func(t *testing.T) {
		for _, mode := range []string{"timeout", "cancel"} {
			t.Run(mode, func(t *testing.T) {
				ts := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
				kb := &timeoutTestKB{
					owner:        wire.KBOwner{Name: "Synthetic Owner"},
					unitTimeouts: map[string]int{},
					listBlock:    map[string]bool{},
					details:      map[string]wire.KBDetail{},
					days:         map[string]wire.KBDayResult{},
				}
				// Recording without source_rev or minutes_version so S2 recordingVersion must call Get("recordings", "r1").
				kb.recent = []wire.KBEntry{{Kind: "recordings", ID: "r1", Name: "Rec One", Updated: ts}}
				kb.details["recordings/r1"] = wire.KBDetail{
					Kind:    "recordings",
					ID:      "r1",
					Meta:    json.RawMessage(`{"id":"r1","name":"Rec One","kind":"recording","started_at":"2026-12-20T09:00:00Z"}`),
					Minutes: json.RawMessage(`"Synthetic recording discussion line 1.\nSynthetic recording discussion line 2."`),
				}
				c, st := newTimeoutTestCurator(t, kb)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()

				var getCount atomic.Int32
				kb.onGet = func(_ context.Context, kind, id string) {
					if kind == "recordings" && id == "r1" {
						n := getCount.Add(1)
						if n == 2 { // 1st is S1 read; 2nd is S2 recordingVersion lookup
							if mode == "timeout" {
								kb.mu.Lock()
								kb.unitTimeouts["recordings/r1"] = 99
								kb.mu.Unlock()
							} else {
								cancel()
							}
						}
					}
				}
				if mode == "cancel" {
					c.Stage1ReadTimeout = 5 * time.Second
				}

				_, err := c.RunDaily(ctx, day, false)
				if mode == "timeout" {
					if !errors.Is(err, ErrDailyStage1ReadTimeout) {
						t.Fatalf("S2 recordingVersion timeout err = %v, want ErrDailyStage1ReadTimeout", err)
					}
					if errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("S2 recordingVersion timeout must not wrap context.DeadlineExceeded: %v", err)
					}
				} else if !errors.Is(err, context.Canceled) {
					t.Fatalf("S2 recordingVersion cancel err = %v, want context.Canceled", err)
				}
				if dc, derr := st.DoneCount(); derr != nil || dc != 0 {
					t.Fatalf("DoneCount = %d (err=%v), want 0", dc, derr)
				}
			})
		}
	})

	t.Run("doc_pickup_60_cap_preserved_across_s1_retry", func(t *testing.T) {
		ts := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
		buildKB := func(timeoutFirst bool) *timeoutTestKB {
			kb := &timeoutTestKB{
				owner:        wire.KBOwner{Name: "Synthetic Owner"},
				unitTimeouts: map[string]int{},
				listBlock:    map[string]bool{},
				details:      map[string]wire.KBDetail{},
				days:         map[string]wire.KBDayResult{},
			}
			for i := 1; i <= docObsPickupCap+3; i++ {
				id := fmt.Sprintf("doc-%03d", i)
				kb.recent = append(kb.recent, wire.KBEntry{
					Kind: "docs", ID: id, Name: "Doc " + id,
					Updated: ts.Add(-48 * time.Hour), Seen: ts,
				})
				kb.details["docs/"+id] = wire.KBDetail{
					Kind: "docs", ID: id,
					Meta: json.RawMessage(fmt.Sprintf(`{"id":%q,"name":"Doc %s","kind":"doc","author":"Synthetic Owner","content":"Body %s"}`, id, id, id)),
				}
			}
			if timeoutFirst {
				kb.unitTimeouts["docs/doc-001"] = 1
			}
			return kb
		}

		cClean, _ := newTimeoutTestCurator(t, buildKB(false))
		uClean, _, err := cClean.unitsWhereForKindsWithStatsAndResolutions(
			withStage1ReadBudget(context.Background(), day, cClean.stage1ReadTimeout()), day, nil, nil, nil, nil)
		if err != nil {
			t.Fatalf("clean doc pickup pass: %v", err)
		}

		cRetry, _ := newTimeoutTestCurator(t, buildKB(true))
		uRetry, _, err := cRetry.unitsWhereForKindsWithStatsAndResolutions(
			withStage1ReadBudget(context.Background(), day, cRetry.stage1ReadTimeout()), day, nil, nil, nil, nil)
		if err != nil {
			t.Fatalf("retry doc pickup pass: %v", err)
		}
		if len(uClean) != docObsPickupCap || len(uRetry) != docObsPickupCap {
			t.Fatalf("pickup counts clean=%d retry=%d, both want %d", len(uClean), len(uRetry), docObsPickupCap)
		}
		for i := range uClean {
			if uClean[i].Ref != uRetry[i].Ref {
				t.Fatalf("doc pickup[%d]: retry=%s clean=%s (must match identically)", i, uRetry[i].Ref, uClean[i].Ref)
			}
		}
	})

	t.Run("cold_tier_io_error_in_s3_fails_pass_instead_of_model_unavailable", func(t *testing.T) {
		t.Setenv("ENKEEP_COLD_TIER", "on")
		dir := t.TempDir()
		seedColdTailEntries(t, dir)
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		// Add one pending hot action so S3 actually runs buildStreamingRecallPlan against cold tier.
		st.Lock()
		st.S.Entries["hot-pending-1"] = &entry.Entry{
			ID: "hot-pending-1", Facet: entry.Workflow, Grain: entry.Action,
			Status: entry.Candidate, Origin: entry.Behavior,
			Type: "review", Text: "Pending action for cold I/O error test",
			First: ckptDay, Last: ckptDay, Count: 1,
		}
		st.Unlock()

		// Corrupt the cold segment directory/files right before buildStreamingRecallPlan runs.
		c := &Curator{
			St:    st,
			Model: &funcModel{answer: func(string, map[string]any) any { return map[string]any{"decisions": []any{}} }},
			Cfg:   Defaults(),
			Loc:   time.UTC,
			Now:   ckptClock().Now,
			Logf:  func(string, ...any) {},
		}
		// Remove cold segment files after init passes (3rd cold stream is buildStreamingRecallPlan).
		var streamCount atomic.Int32
		st.S.ColdStreamHook = func() {
			if streamCount.Add(1) == 2 {
				matches, _ := filepath.Glob(filepath.Join(dir, "cold", "*"))
				for _, p := range matches {
					_ = os.RemoveAll(p)
				}
			}
		}
		run := &store.Run{ID: "cold-io-err", Counts: map[string]int{}}
		err = c.consolidateStreamingExec(context.Background(), c.Model, ckptDay, run, nil, true, true)
		if err == nil {
			t.Fatalf("expected cold-tier I/O error to fail consolidateStreamingExec, got nil (notes=%v)", run.Notes)
		}
		for _, note := range run.Notes {
			if strings.Contains(note, "模型不可用") {
				t.Fatalf("cold-tier I/O error was misreported as model unavailable: %v", run.Notes)
			}
		}
	})

	t.Run("ledger_denied_and_waiting_hub_are_not_timeouts", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			err  error
		}{
			{name: "denied", err: &hubapi.LedgerDenied{Scope: "assistant.entries.list"}},
			{name: "waiting_hub", err: hubapi.ErrWaitingHub},
		} {
			t.Run(tc.name, func(t *testing.T) {
				plat := buildFullS1Platform(day)
				plat.ledgerFn = func(context.Context) ([]hubapi.LedgerEntry, error) { return nil, tc.err }
				c, _ := newFullS1Curator(t, t.TempDir(), plat)
				if _, err := c.RunDaily(context.Background(), day, false); err != nil {
					t.Fatalf("RunDaily with ledger %s failed: %v", tc.name, err)
				}
			})
		}
	})
}

// ---- Host-Pressure Lock-Preservation Test -------------------------------------------------------------------------

type staticPressureSource struct {
	reading pressure.Reading
}

func (s staticPressureSource) Read(context.Context) pressure.Reading { return s.reading }

// TestDailyCancelProgress_HostPressureNeverUnlocksMidLoop proves that while
// the host is under active pressure (L2 hold), none of the S2/S3/S3-tail long
// local loops ever release c.St.Lock() mid-loop, while pressure.Suspended(ctx)
// still aborts cleanly without releasing the lock.
func TestDailyCancelProgress_HostPressureNeverUnlocksMidLoop(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	dir := t.TempDir()
	seedColdTailEntries(t, dir)
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Seed hot entries (> dailyYieldStride) too so both hot and cold loops cross strides.
	st.Lock()
	hotIDs := make(map[string]bool)
	for i := 0; i < dailyYieldStride+32; i++ {
		id := fmt.Sprintf("synth-hot-pressure-%04d", i)
		hotIDs[id] = true
		st.S.Entries[id] = &entry.Entry{
			ID: id, Facet: entry.Workflow, Grain: entry.Action,
			Status: entry.Candidate, Origin: entry.Behavior,
			Type: "review", Text: fmt.Sprintf("Synthetic hot entry %04d", i),
			First: ckptDay, Last: ckptDay, Count: 1,
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/p1", Day: ckptDay, N: 1}},
		}
	}
	st.Unlock()

	c := &Curator{
		St:       st,
		Cfg:      Defaults(),
		Loc:      time.UTC,
		Now:      ckptClock().Now,
		Logf:     func(string, ...any) {},
		Pressure: staticPressureSource{reading: pressure.Reading{Tier: pressure.L2, Reasons: []string{"cpu"}}},
	}

	// Build a governed context under active L2 pressure (pressure.Quiet(ctx) == false).
	gov := pressure.NewGovernor(c.Pressure, 1, nil)
	// Seed L2 tier on the governor so pressure.Quiet(ctx) is false. Sleep a few
	// milliseconds so any unintended lock release inside a yield point is reliably
	// observed by the concurrent St.TryLock probe.
	gov.Sleep = func(ctx context.Context, _ time.Duration) error {
		timer := time.NewTimer(5 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}
	pCtx, stopGov := gov.Attach(context.Background())
	defer stopGov()
	// Also attach storeIO to prove that even if a caller accidentally had storeIO on ctx,
	// dailyLoopStep STILL never touches storeIO or unlocks c.St.Lock().
	pCtxWithIO := withStoreIO(pCtx, newStoreIO(st))

	runLockedAndProbe := func(name string, fn func(ctx context.Context) error) {
		t.Run(name, func(t *testing.T) {
			st.Lock()
			defer st.Unlock()

			stopProbe := make(chan struct{})
			var unlockedCount atomic.Int64
			var probeWG sync.WaitGroup
			probeWG.Add(1)
			go func() {
				defer probeWG.Done()
				for {
					select {
					case <-stopProbe:
						return
					default:
						if st.TryLock() {
							unlockedCount.Add(1)
							st.Unlock()
						}
						runtime.Gosched()
					}
				}
			}()

			err := fn(pCtxWithIO)
			close(stopProbe)
			probeWG.Wait()

			if err != nil {
				t.Fatalf("%s returned unexpected error under non-suspended L2 pressure: %v", name, err)
			}
			if got := unlockedCount.Load(); got != 0 {
				t.Fatalf("%s released St.Lock %d time(s) mid-loop under host pressure, want 0", name, got)
			}
		})
	}

	runLockedAndProbe("cleanRelationsCtx", func(ctx context.Context) error {
		return c.cleanRelationsCtx(ctx, true, &store.Run{ID: "p-clean", Counts: map[string]int{}})
	})
	runLockedAndProbe("learnTypesCtx", func(ctx context.Context) error {
		return c.learnTypesCtx(ctx, true, &store.Run{ID: "p-learn", Counts: map[string]int{}})
	})
	runLockedAndProbe("settleSubsetCtx", func(ctx context.Context) error {
		return c.settleSubsetCtx(ctx, true, ckptDay, &store.Run{ID: "p-settle", Counts: map[string]int{}}, nil)
	})
	runLockedAndProbe("cleanRelationsStreaming", func(ctx context.Context) error {
		return c.cleanRelationsStreaming(ctx, true, &store.Run{ID: "p-sclean", Counts: map[string]int{}})
	})
	runLockedAndProbe("learnTypesStreaming", func(ctx context.Context) error {
		return c.learnTypesStreaming(ctx, true, &store.Run{ID: "p-slearn", Counts: map[string]int{}})
	})
	runLockedAndProbe("expandTouchedWithAncestorsStreaming", func(ctx context.Context) error {
		_, err := c.expandTouchedWithAncestorsStreaming(ctx, true, hotIDs)
		return err
	})
	runLockedAndProbe("settleSubsetStreaming", func(ctx context.Context) error {
		return c.settleSubsetStreaming(ctx, true, ckptDay, &store.Run{ID: "p-ssettle", Counts: map[string]int{}}, nil)
	})
	runLockedAndProbe("noteActiveDaysStreamingChecked", func(ctx context.Context) error {
		return c.noteActiveDaysStreamingChecked(ctx, ckptDay, true)
	})
	runLockedAndProbe("pendingStubsStreaming", func(ctx context.Context) error {
		_, err := c.pendingStubsStreaming(ctx, ckptDay, true)
		return err
	})
	runLockedAndProbe("buildStreamingRecallPlanChecked", func(ctx context.Context) error {
		act := st.S.Entries["synth-hot-pressure-0000"]
		p, err := buildStreamingRecallPlanChecked(ctx, c, true, st.S, []*entry.Entry{act}, recallTop)
		if p != nil {
			p.Close()
		}
		return err
	})
	runLockedAndProbe("buildSoleRecordingIndex", func(ctx context.Context) error {
		_, err := c.buildSoleRecordingIndex(ctx, true, map[string]struct{}{"recordings/rec-x": {}})
		return err
	})

	// Verify pressure.Suspended(ctx) aborts immediately with pressure.ErrSuspended without unlocking.
	t.Run("pressure_suspended_aborts_without_unlocking", func(t *testing.T) {
		suspCtx, cancelCause := context.WithCancelCause(context.Background())
		cancelCause(pressure.ErrSuspended)
		st.Lock()
		defer st.Unlock()
		err := c.cleanRelationsStreaming(suspCtx, true, &store.Run{ID: "p-susp", Counts: map[string]int{}})
		if !errors.Is(err, pressure.ErrSuspended) {
			t.Fatalf("suspended loop err = %v, want pressure.ErrSuspended", err)
		}
	})
}

// TestDailyCancelProgress_SoleRecordingIndexAndNoRevisionGate verifies:
//   - No-revision early gate performs 0 cold scans.
//   - Multiple recordings in one pass reuse a single pass-scoped cold+hot scan.
//   - Index retains ONLY entries matching this pass's target recording refs
//     (never retaining unrelated corpus single-source candidates in memory).
//   - Context cancellation during scan aborts cleanly.
func TestDailyCancelProgress_SoleRecordingIndexAndNoRevisionGate(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	day := "2026-12-20"
	st.Lock()

	seedRec := func(id, ref, rev string, minVer int, status entry.Status, lastDay string, extraEv *entry.Evidence) {
		evs := []entry.Evidence{{
			Source: entry.SrcRecording, Ref: ref, Day: lastDay, N: 1,
			SourceRev: rev, MinutesVersion: minVer,
		}}
		if extraEv != nil {
			evs = append(evs, *extraEv)
		}
		st.S.Entries[id] = &entry.Entry{
			ID: id, Facet: entry.World, Grain: entry.Action,
			Status: status, Origin: entry.Behavior,
			Text:  "Synthetic recording entry " + id,
			First: lastDay, Last: lastDay, Count: 1,
			Evidence: evs,
		}
	}
	seedRec("cold-rec-a-1", "recordings/rec-a", "1|1|sum1", 1, entry.Candidate, "2026-01-01", nil)
	seedRec("cold-rec-a-2", "recordings/rec-a", "1|1|sum1", 1, entry.Candidate, "2026-01-01", nil)
	seedRec("cold-rec-a-stable", "recordings/rec-a", "1|1|sum1", 1, entry.Stable, "2026-01-01", nil)
	seedRec("cold-rec-b-mixed", "recordings/rec-b", "1|1|sum1", 1, entry.Candidate, "2026-01-01", &entry.Evidence{
		Source: entry.SrcChat, Ref: "chats/other", Day: "2026-01-02", N: 1,
	})
	seedRec("cold-rec-c-same", "recordings/rec-c", "2|2|sum2", 2, entry.Candidate, "2026-01-01", nil)
	seedRec("cold-unrelated-chat", "chats/unrelated", "", 0, entry.Candidate, "2026-01-01", nil)
	seedRec("cold-unrelated-rec", "recordings/rec-other", "1|1|sum1", 1, entry.Candidate, "2026-01-01", nil)
	seedRec("hot-rec-a-3", "recordings/rec-a", "1|1|sum1", 1, entry.Candidate, day, nil)
	seedRec("hot-rec-d-1", "recordings/rec-d", "1|1|sum1", 1, entry.Candidate, day, nil)

	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if err := st.Retier(day); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if !st2.S.HasColdStore() {
		t.Fatal("expected cold store after retier")
	}

	var scans atomic.Int64
	st2.S.ColdStreamHook = func() { scans.Add(1) }

	c := &Curator{St: st2, Cfg: Defaults(), Loc: time.UTC}
	var idx *soleRecordingIndex
	passTargets := map[string]struct{}{
		"recordings/rec-a": {},
		"recordings/rec-b": {},
		"recordings/rec-c": {},
		"recordings/rec-d": {},
	}

	// 1. No-revision early gate: 0 cold scans.
	st2.Lock()
	gotGate, err := c.soleRecordingCandidates(context.Background(), &idx, passTargets, false, "recordings/rec-new", recordingVersionInfo{}, false, false)
	st2.Unlock()
	if err != nil {
		t.Fatalf("no-revision gate err: %v", err)
	}
	if len(gotGate) != 0 || scans.Load() != 0 {
		t.Fatalf("no-revision gate returned %d entries / %d scans, want 0/0", len(gotGate), scans.Load())
	}

	// 2. Multiple recordings in one pass: only 1 cold scan total and ONLY passTargets retained in idx.
	st2.Lock()
	gotA, err := c.soleRecordingCandidates(context.Background(), &idx, passTargets, false, "recordings/rec-a", recordingVersionInfo{SourceRev: "2|2|sum2", MinutesVersion: 2}, true, true)
	if err != nil {
		st2.Unlock()
		t.Fatalf("rec-a: %v", err)
	}
	gotB, err := c.soleRecordingCandidates(context.Background(), &idx, passTargets, false, "recordings/rec-b", recordingVersionInfo{SourceRev: "2|2|sum2", MinutesVersion: 2}, true, true)
	if err != nil {
		st2.Unlock()
		t.Fatalf("rec-b: %v", err)
	}
	gotC, err := c.soleRecordingCandidates(context.Background(), &idx, passTargets, false, "recordings/rec-c", recordingVersionInfo{SourceRev: "2|2|sum2", MinutesVersion: 2}, false, true)
	if err != nil {
		st2.Unlock()
		t.Fatalf("rec-c: %v", err)
	}
	gotD, err := c.soleRecordingCandidates(context.Background(), &idx, passTargets, false, "recordings/rec-d", recordingVersionInfo{SourceRev: "2|2|sum2", MinutesVersion: 2}, true, true)
	st2.Unlock()
	if err != nil {
		t.Fatalf("rec-d: %v", err)
	}
	if scans.Load() != 1 {
		t.Fatalf("pass-scoped soleRecordingIndex ran %d cold scans for 4 recordings, want 1", scans.Load())
	}
	if idx == nil {
		t.Fatal("expected non-nil soleRecordingIndex")
	}
	for ref := range idx.byRef {
		if _, ok := passTargets[ref]; !ok {
			t.Fatalf("soleRecordingIndex retained unrelated corpus ref %q outside passTargets", ref)
		}
	}

	idsOf := func(xs []*entry.Entry) []string {
		out := make([]string, len(xs))
		for i, e := range xs {
			out[i] = e.ID
		}
		return out
	}
	wantA := []string{"cold-rec-a-1", "cold-rec-a-2", "hot-rec-a-3"}
	sort.Strings(wantA)
	if !slices.Equal(idsOf(gotA), wantA) {
		t.Fatalf("rec-a candidates = %v, want %v", idsOf(gotA), wantA)
	}
	if len(gotB) != 0 || len(gotC) != 0 {
		t.Fatalf("unexpected candidates: rec-b=%v rec-c=%v", idsOf(gotB), idsOf(gotC))
	}
	if !slices.Equal(idsOf(gotD), []string{"hot-rec-d-1"}) {
		t.Fatalf("rec-d candidates = %v, want [hot-rec-d-1]", idsOf(gotD))
	}

	// 3. Cancellation aborts index build cleanly.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	var cancelIdx *soleRecordingIndex
	st2.Lock()
	_, err = c.soleRecordingCandidates(canceled, &cancelIdx, passTargets, false, "recordings/rec-a", recordingVersionInfo{SourceRev: "2|2|sum2", MinutesVersion: 2}, true, true)
	st2.Unlock()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled soleRecordingCandidates err = %v, want context.Canceled", err)
	}
}

// ---- Synthetic timeout KB helper for edge-case tests --------------------------------------------------------------

type timeoutTestKB struct {
	mu           sync.Mutex
	owner        wire.KBOwner
	recent       []wire.KBEntry
	recentBlock  bool
	listBlock    map[string]bool
	unitAttempts map[string]int
	unitTimeouts map[string]int
	unitCtxDone  map[string]int
	details      map[string]wire.KBDetail
	days         map[string]wire.KBDayResult
	onGet        func(ctx context.Context, kind, id string)
}

func (k *timeoutTestKB) Owner(ctx context.Context) (wire.KBOwner, error) {
	if err := ctx.Err(); err != nil {
		return wire.KBOwner{}, err
	}
	return k.owner, nil
}

func (k *timeoutTestKB) Recent(ctx context.Context, _, _ time.Time) ([]wire.KBEntry, error) {
	k.mu.Lock()
	block := k.recentBlock
	out := slices.Clone(k.recent)
	k.mu.Unlock()
	if block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return out, nil
}

func (k *timeoutTestKB) List(ctx context.Context, kind string) ([]wire.KBEntry, error) {
	k.mu.Lock()
	block := k.listBlock[kind]
	k.mu.Unlock()
	if block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return nil, nil
}

func (k *timeoutTestKB) Get(ctx context.Context, kind, id string) (wire.KBDetail, error) {
	if k.onGet != nil {
		k.onGet(ctx, kind, id)
	}
	key := kind + "/" + id
	k.mu.Lock()
	if k.unitAttempts == nil {
		k.unitAttempts = map[string]int{}
	}
	if k.unitCtxDone == nil {
		k.unitCtxDone = map[string]int{}
	}
	k.unitAttempts[key]++
	attempt := k.unitAttempts[key]
	shouldTimeout := attempt <= k.unitTimeouts[key]
	d := k.details[key]
	k.mu.Unlock()

	if shouldTimeout {
		<-ctx.Done()
		k.mu.Lock()
		k.unitCtxDone[key]++
		k.mu.Unlock()
		return wire.KBDetail{}, ctx.Err()
	}
	return d, nil
}

func (k *timeoutTestKB) Day(ctx context.Context, chat, day string) (wire.KBDayResult, error) {
	if err := ctx.Err(); err != nil {
		return wire.KBDayResult{}, err
	}
	k.mu.Lock()
	d := k.days[chat+"/"+day]
	k.mu.Unlock()
	return d, nil
}

func (k *timeoutTestKB) Update(context.Context, wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	return nil, nil
}

func newTimeoutTestCurator(t *testing.T, kb *timeoutTestKB) (*Curator, *store.Store) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := Defaults()
	cfg.Language = "en"
	cfg.ModelPrimary = []string{"synth-primary"}
	m := &funcModel{answer: func(string, map[string]any) any { return map[string]any{} }}
	return &Curator{
		Src:               kb,
		St:                st,
		Model:             m,
		Cfg:               cfg,
		Loc:               time.UTC,
		Now:               func() time.Time { return time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC) },
		Logf:              func(string, ...any) {},
		Stage1ReadTimeout: 40 * time.Millisecond,
	}, st
}

func synthTimeoutKBEntries(day string, ids ...string) (*timeoutTestKB, time.Time) {
	ts := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	kb := &timeoutTestKB{
		owner:        wire.KBOwner{Name: "Synthetic Owner"},
		unitTimeouts: map[string]int{},
		listBlock:    map[string]bool{},
		details:      map[string]wire.KBDetail{},
		days:         map[string]wire.KBDayResult{},
	}
	for _, id := range ids {
		kb.recent = append(kb.recent, wire.KBEntry{
			Kind: "chats", ID: id, Name: "Synthetic " + id, Updated: ts,
		})
		kb.details["chats/"+id] = wire.KBDetail{
			Kind: "chats", ID: id,
			Meta: json.RawMessage(fmt.Sprintf(`{"id":%q,"name":"Synthetic %s","kind":"dm"}`, id, id)),
		}
		kb.days[id+"/"+day] = wire.KBDayResult{
			Day: day,
			Messages: []wire.KBDayMessage{
				{N: 1, Text: "10:00 Me: Synthetic note for " + id},
			},
		}
	}
	return kb, ts
}
