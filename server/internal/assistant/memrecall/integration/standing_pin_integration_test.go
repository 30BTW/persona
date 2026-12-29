package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory/contextbudget"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type standingPinTestExt struct {
	assistant.ExtensionTools
	mu       sync.Mutex
	gen      uint64
	reads    []extmgr.MemorySourceRead
	onRead   func(ctx context.Context) []extmgr.MemorySourceRead
	onChange func(context.Context)
}

func (e *standingPinTestExt) MemorySourceReads(ctx context.Context, _ extmgr.MemoryReadBounds) []extmgr.MemorySourceRead {
	e.mu.Lock()
	hook := e.onRead
	reads := append([]extmgr.MemorySourceRead(nil), e.reads...)
	e.mu.Unlock()
	if hook != nil {
		return hook(ctx)
	}
	return reads
}

func (e *standingPinTestExt) MemorySourcesGeneration() uint64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.gen
}

func (e *standingPinTestExt) OnMemorySourcesChanged(fn func(context.Context)) {
	e.mu.Lock()
	e.onChange = fn
	e.mu.Unlock()
}

func (e *standingPinTestExt) setReads(reads []extmgr.MemorySourceRead, hook func(context.Context) []extmgr.MemorySourceRead) {
	e.mu.Lock()
	e.reads = reads
	e.onRead = hook
	e.mu.Unlock()
}

func (e *standingPinTestExt) notifyChanged(ctx context.Context) {
	e.mu.Lock()
	fn := e.onChange
	e.mu.Unlock()
	if fn != nil {
		fn(ctx)
	}
}

type standingPinTestStore struct {
	*platformtest.MemStore
	mu       sync.Mutex
	spaces   map[string]string
	onSpaces func(ctx context.Context, ids []string) map[string]string
}

func standingKindCfg(domain string) json.RawMessage {
	raw, _ := json.Marshal(assistantwire.TrackKindConfig{
		Schema:            assistantwire.TrackKindSchema,
		Template:          "space",
		Context:           "track",
		Domain:            domain,
		Assembly:          "track",
		Supervision:       "none",
		DefaultCategories: []string{},
		TagFocus:          []string{},
		Rhythms:           []assistantwire.TrackRhythm{},
		Attention:         assistantwire.TrackAttention{PushCap: assistantwire.LevelP0, DeepDefault: "quick", EnterMode: "none"},
		Usage:             []assistantwire.TrackUsageRule{},
		Channels:          []string{},
	})
	return raw
}

func (s *standingPinTestStore) TrackKinds(context.Context) ([]db.TrackKind, error) {
	return []db.TrackKind{
		{Slug: "work-kind", Title: "Work", Config: standingKindCfg("work"), Revision: 1},
	}, nil
}

func (s *standingPinTestStore) Tracks(context.Context) ([]db.Track, error) {
	return []db.Track{
		{Slug: "work", Kind: "work-kind", Title: "Work", Template: "space"},
	}, nil
}

func (s *standingPinTestStore) ConversationSpaces(ctx context.Context, ids []string) (map[string]string, error) {
	s.mu.Lock()
	hook := s.onSpaces
	spaces := make(map[string]string, len(ids))
	for _, id := range ids {
		if sp, ok := s.spaces[id]; ok {
			spaces[id] = sp
		}
	}
	s.mu.Unlock()
	if hook != nil {
		return hook(ctx, ids), nil
	}
	return spaces, nil
}

func (s *standingPinTestStore) AppendAssistantEntry(_ context.Context, e proto.AssistantEntry) (proto.AssistantEntry, error) {
	return e, nil
}

func (s *standingPinTestStore) ListAssistantEntries(context.Context, proto.AssistantEntriesParams, bool) (proto.AssistantEntriesResult, error) {
	return proto.AssistantEntriesResult{}, nil
}

func (s *standingPinTestStore) AssistantEntry(context.Context, string) (proto.AssistantEntry, error) {
	return proto.AssistantEntry{}, nil
}

func (s *standingPinTestStore) setSpacesHook(fn func(ctx context.Context, ids []string) map[string]string) {
	s.mu.Lock()
	s.onSpaces = fn
	s.mu.Unlock()
}

func newStandingPinFixture(t *testing.T, ctx context.Context) (*assistant.Service, *standingPinTestExt, *standingPinTestStore) {
	t.Helper()
	t.Setenv(memrecall.EnvMemoryRecall, "0")
	st := &standingPinTestStore{
		MemStore: &platformtest.MemStore{},
		spaces: map[string]string{
			"qa-main": "",
		},
	}
	if err := st.PutSetting(ctx, settings.ProfileKey, map[string]any{
		"main":                   "qa-main",
		"memory_entity_non_main": true,
		"memory_applicability":   true,
	}); err != nil {
		t.Fatal(err)
	}
	hub := &recallTestHub{
		sessions: []proto.Session{
			{MachineID: "qa-machine", SessionID: "qa-main", Assistant: true, Status: proto.StatusIdle},
			{MachineID: "qa-machine", SessionID: "qa-chat", Assistant: true, Status: proto.StatusIdle},
		},
	}
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	ext := &standingPinTestExt{gen: 1}
	svc.SetExtensions(ext)
	return svc, ext, st
}

// healthyTwoStandingReads returns two standing entries:
//   - rule-anchor (Rank: 10): always delivered to qa-chat.
//   - rule-main-high (Rank: 90, Who: limited to main): filtered out until qa-chat is promoted to main.
//
// Before promotion, only rule-anchor is delivered and pinned. After promotion (same standing fingerprint),
// Select places unpinned rule-main-high BEFORE pinned rule-anchor when rule-anchor is pinned, whereas
// unpinned rank order places rule-anchor (10) BEFORE rule-main-high (90).
func healthyTwoStandingReads() []extmgr.MemorySourceRead {
	return []extmgr.MemorySourceRead{{
		Extension: "ext-primary",
		Pages: []wire.MemoryEntriesResult{{
			Tagged: true,
			Entries: []wire.MemoryEntry{
				{ID: "rule-anchor", Domain: "general", Rank: 10, Standing: true, Status: "active", Text: "qa-standing-anchor"},
				{
					ID: "rule-main-high", Domain: "general", Rank: 90, Standing: true, Status: "active", Text: "qa-standing-main-high",
					Who: &wire.MemoryWho{Mode: "limited", Executors: []string{"main"}},
				},
			},
		}},
	}}
}

func promoteChatToMain(t *testing.T, ctx context.Context, svc *assistant.Service, st *standingPinTestStore) {
	t.Helper()
	if err := st.PutSetting(ctx, settings.ProfileKey, map[string]any{
		"main":                   "qa-chat",
		"memory_entity_non_main": true,
		"memory_applicability":   true,
	}); err != nil {
		t.Fatal(err)
	}
	svc.ProfileChanged(ctx)
}

// syncCache waits deterministically (without sleep) until BatchCache has committed
// the current generation/invalidation read by invoking decisions_query (BatchCache.Get),
// which does not touch standing pins.
func syncCache(t *testing.T, ctx context.Context, svc *assistant.Service) {
	t.Helper()
	res := svc.Tool(ctx, assistant.ToolCall{
		Name:      "decisions_query",
		Arguments: json.RawMessage(`{"tag":"sync-cache"}`),
		MachineID: "qa-machine",
		SessionID: "qa-main",
	})
	if res.IsError {
		t.Fatalf("syncCache decisions_query failed: %+v", res.Content)
	}
}

func TestStandingPartialFailureNonStandingDoesNotBlockHealthyTurn(t *testing.T) {
	ctx := t.Context()
	svc, ext, st := newStandingPinFixture(t, ctx)

	ext.setReads(healthyTwoStandingReads(), nil)
	syncCache(t, ctx, svc)

	// Service.Context calls ConversationSpaces twice for a turn:
	//   #1 inside contextSpace (before standingMemorySectionWith)
	//   #2 inside standingMemorySectionWith -> assembleForConversation (AFTER turn.Select, BEFORE Remember).
	// Pause Turn 1 on call #2 so Turn 1 has already selected the healthy standing batch.
	turn1Entered := make(chan struct{})
	turn1Release := make(chan struct{})
	var turn1Calls atomic.Int32
	st.setSpacesHook(func(_ context.Context, ids []string) map[string]string {
		for _, id := range ids {
			if id == "qa-chat" {
				if turn1Calls.Add(1) == 2 {
					close(turn1Entered)
					<-turn1Release
				}
			}
		}
		return map[string]string{}
	})

	turn1Done := make(chan string, 1)
	go func() {
		res := svc.Context(ctx, assistant.ContextParams{MachineID: "qa-machine", SessionID: "qa-chat"})
		turn1Done <- res.Text
	}()
	<-turn1Entered

	// While Turn 1 is paused after Select, switch cache to partial failure:
	// source 1 fails, source 2 succeeds with ONLY a non-standing entry.
	ext.setReads([]extmgr.MemorySourceRead{
		{
			Extension: "ext-primary",
			Err:       errors.New("primary source failed"),
		},
		{
			Extension: "ext-secondary",
			Pages: []wire.MemoryEntriesResult{{
				Tagged: true,
				Entries: []wire.MemoryEntry{
					{ID: "note-only", Domain: "general", Rank: 50, Standing: false, Status: "active", Text: "qa-non-standing-note"},
				},
			}},
		},
	}, nil)
	ext.notifyChanged(ctx)
	syncCache(t, ctx, svc)

	// Turn 2 runs to completion against the partial-failure non-standing batch.
	// It renders empty standing and must NOT advance the turn watermark or block Turn 1.
	turn2Text := svc.Context(ctx, assistant.ContextParams{MachineID: "qa-machine", SessionID: "qa-chat"}).Text
	if strings.Contains(turn2Text, "qa-standing-anchor") || strings.Contains(turn2Text, "qa-standing-main-high") {
		t.Fatalf("turn 2 unexpectedly rendered standing entries during partial failure:\n%s", turn2Text)
	}

	// Release Turn 1 so it commits its healthy pin for rule-anchor.
	close(turn1Release)
	turn1Text := <-turn1Done
	if !strings.Contains(turn1Text, "qa-standing-anchor") || strings.Contains(turn1Text, "qa-standing-main-high") {
		t.Fatalf("turn 1 expected only rule-anchor, got:\n%s", turn1Text)
	}

	// Restore healthy standing batch and promote qa-chat to main so both entries are visible.
	// If Turn 1's pin for rule-anchor succeeded, Select orders unpinned rule-main-high BEFORE pinned rule-anchor.
	ext.setReads(healthyTwoStandingReads(), nil)
	ext.notifyChanged(ctx)
	syncCache(t, ctx, svc)
	st.setSpacesHook(nil)
	promoteChatToMain(t, ctx, svc, st)

	turn3Text := svc.Context(ctx, assistant.ContextParams{MachineID: "qa-machine", SessionID: "qa-chat"}).Text
	idxMainHigh := strings.Index(turn3Text, "qa-standing-main-high")
	idxAnchor := strings.Index(turn3Text, "qa-standing-anchor")
	if idxMainHigh < 0 || idxAnchor < 0 {
		t.Fatalf("turn 3 missing standing entries:\n%s", turn3Text)
	}
	if idxMainHigh > idxAnchor {
		t.Fatalf("partial-failure non-standing turn blocked healthy turn 1 pin (mainHigh=%d > anchor=%d):\n%s", idxMainHigh, idxAnchor, turn3Text)
	}
}

func TestStandingInvalidatedEmptyCacheRefreshInFlightDoesNotBlockHealthyTurn(t *testing.T) {
	ctx := t.Context()
	svc, ext, st := newStandingPinFixture(t, ctx)

	ext.setReads(healthyTwoStandingReads(), nil)
	syncCache(t, ctx, svc)

	// Pause Turn 1 on call #2 (inside standingMemorySectionWith, after turn.Select and before Remember).
	turn1Entered := make(chan struct{})
	turn1Release := make(chan struct{})
	var turn1Calls atomic.Int32
	st.setSpacesHook(func(_ context.Context, ids []string) map[string]string {
		for _, id := range ids {
			if id == "qa-chat" {
				if turn1Calls.Add(1) == 2 {
					close(turn1Entered)
					<-turn1Release
				}
			}
		}
		return map[string]string{}
	})

	turn1Done := make(chan string, 1)
	go func() {
		res := svc.Context(ctx, assistant.ContextParams{MachineID: "qa-machine", SessionID: "qa-chat"})
		turn1Done <- res.Text
	}()
	<-turn1Entered

	// Cache first commits a healthy empty read on generation 1.
	ext.setReads([]extmgr.MemorySourceRead{{
		Extension: "ext-primary",
		Pages:     []wire.MemoryEntriesResult{{Tagged: true}},
	}}, nil)
	ext.notifyChanged(ctx)
	syncCache(t, ctx, svc)

	// Now trigger a same-generation memory.changed invalidation whose refresh pauses in-flight.
	refreshStarted := make(chan struct{})
	refreshRelease := make(chan struct{})
	var refreshBlocked atomic.Bool
	ext.setReads(nil, func(context.Context) []extmgr.MemorySourceRead {
		if refreshBlocked.CompareAndSwap(false, true) {
			close(refreshStarted)
			<-refreshRelease
		}
		return healthyTwoStandingReads()
	})
	ext.notifyChanged(ctx)
	<-refreshStarted

	// Turn 2 reads Cached() while the same-generation invalidation refresh is still in-flight.
	// It receives the stale pre-invalidation empty cache and must NOT advance the turn watermark.
	turn2Text := svc.Context(ctx, assistant.ContextParams{MachineID: "qa-machine", SessionID: "qa-chat"}).Text
	if strings.Contains(turn2Text, "qa-standing-anchor") {
		t.Fatalf("turn 2 unexpectedly saw standing entries during empty stale-while-revalidate:\n%s", turn2Text)
	}

	// Release Turn 1 so it commits its healthy pin for rule-anchor.
	close(turn1Release)
	turn1Text := <-turn1Done
	if !strings.Contains(turn1Text, "qa-standing-anchor") || strings.Contains(turn1Text, "qa-standing-main-high") {
		t.Fatalf("turn 1 expected only rule-anchor, got:\n%s", turn1Text)
	}

	// Release the in-flight invalidation refresh and wait for it to commit.
	close(refreshRelease)
	syncCache(t, ctx, svc)

	// Verify Turn 1's pin was preserved (unpinned rule-main-high appears before pinned rule-anchor).
	st.setSpacesHook(nil)
	promoteChatToMain(t, ctx, svc, st)
	turn3Text := svc.Context(ctx, assistant.ContextParams{MachineID: "qa-machine", SessionID: "qa-chat"}).Text
	idxMainHigh := strings.Index(turn3Text, "qa-standing-main-high")
	idxAnchor := strings.Index(turn3Text, "qa-standing-anchor")
	if idxMainHigh < 0 || idxAnchor < 0 {
		t.Fatalf("turn 3 missing standing entries:\n%s", turn3Text)
	}
	if idxMainHigh > idxAnchor {
		t.Fatalf("stale pre-invalidation empty cache blocked healthy turn 1 pin (mainHigh=%d > anchor=%d):\n%s", idxMainHigh, idxAnchor, turn3Text)
	}
}

func TestStandingDiscardedStandInResolverDoesNotMutatePinOrWatermark(t *testing.T) {
	t.Run("preserves existing pin after timed-out stand-in resolver completes", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx := t.Context()
			svc, ext, st := newStandingPinFixture(t, ctx)
			var book contextbudget.Book

			// Turn 0 via contextbudget.Book + NodeAnswer: warms Book.last and pins rule-anchor.
			ext.setReads(healthyTwoStandingReads(), nil)
			syncCache(t, ctx, svc)

			rawReq := json.RawMessage(`{"session_id":"qa-chat","prepare_recovery":true}`)
			out0, handled0, err0 := book.Answer(ctx, "qa-machine", rawReq, t.Logf, func(c context.Context) (any, bool, error) {
				return svc.NodeAnswer(c, "qa-machine", "assistant.context", rawReq)
			})
			if !handled0 || err0 != nil {
				t.Fatalf("turn 0 Book.Answer = %v, %v", handled0, err0)
			}
			res0, ok := out0.(assistantwire.ContextResult)
			if !ok || !strings.Contains(res0.Text, "qa-standing-anchor") || strings.Contains(res0.Text, "qa-standing-main-high") {
				t.Fatalf("turn 0 expected only pinned rule-anchor, got %T: %+v", out0, out0)
			}

			// Switch cache to healthy empty so the stand-in resolver sees a healthy empty batch.
			ext.setReads([]extmgr.MemorySourceRead{{
				Extension: "ext-primary",
				Pages:     []wire.MemoryEntriesResult{{Tagged: true}},
			}}, nil)
			ext.notifyChanged(ctx)
			syncCache(t, ctx, svc)

			// Next Book.Answer:
			//   Call #1 (primary Context -> contextSpace) blocks until primaryRelease (past 3.3s waitStandIn).
			//   Call #2 (stand-in standing resolver -> standingMemorySection -> assembleForConversation)
			//   blocks until resolverRelease (past 200ms standingResolveWait).
			primaryEntered := make(chan struct{})
			primaryRelease := make(chan struct{})
			resolverEntered := make(chan struct{})
			resolverRelease := make(chan struct{})
			var releasePrimaryOnce, releaseResolverOnce sync.Once
			releasePrimary := func() { releasePrimaryOnce.Do(func() { close(primaryRelease) }) }
			releaseResolver := func() { releaseResolverOnce.Do(func() { close(resolverRelease) }) }
			defer func() {
				releaseResolver()
				releasePrimary()
				synctest.Wait()
			}()

			var qaChatCalls atomic.Int32
			st.setSpacesHook(func(_ context.Context, ids []string) map[string]string {
				for _, id := range ids {
					if id == "qa-chat" {
						switch qaChatCalls.Add(1) {
						case 1:
							close(primaryEntered)
							<-primaryRelease
						case 2:
							close(resolverEntered)
							<-resolverRelease
						}
					}
				}
				return map[string]string{}
			})

			out1, handled1, err1 := book.Answer(ctx, "qa-machine", rawReq, t.Logf, func(c context.Context) (any, bool, error) {
				return svc.NodeAnswer(c, "qa-machine", "assistant.context", rawReq)
			})
			if !handled1 || err1 != nil {
				t.Fatalf("turn 1 Book.Answer = %v, %v", handled1, err1)
			}
			res1, ok := out1.(assistantwire.ContextResult)
			if !ok || strings.Contains(res1.Text, "qa-standing-anchor") {
				t.Fatalf("turn 1 stand-in should strip timed-out standing, got: %q", res1.Text)
			}

			// Release the discarded resolver first; it must NOT clear Turn 0's pin.
			<-primaryEntered
			<-resolverEntered
			releaseResolver()
			synctest.Wait()

			ext.setReads(healthyTwoStandingReads(), nil)
			ext.notifyChanged(ctx)
			syncCache(t, ctx, svc)
			st.setSpacesHook(nil)
			promoteChatToMain(t, ctx, svc, st)

			probeText := svc.Context(ctx, assistant.ContextParams{MachineID: "qa-machine", SessionID: "qa-chat"}).Text
			idxMainHigh := strings.Index(probeText, "qa-standing-main-high")
			idxAnchor := strings.Index(probeText, "qa-standing-anchor")
			if idxMainHigh < 0 || idxAnchor < 0 {
				t.Fatalf("probe turn missing standing entries:\n%s", probeText)
			}
			if idxMainHigh > idxAnchor {
				t.Fatalf("discarded stand-in resolver cleared existing pin (mainHigh=%d > anchor=%d):\n%s", idxMainHigh, idxAnchor, probeText)
			}

			releasePrimary()
			synctest.Wait()
		})
	})

	t.Run("does not raise turn watermark to block an earlier healthy turn", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx := t.Context()
			svc, ext, st := newStandingPinFixture(t, ctx)
			var book contextbudget.Book

			// Seed Book.last with an empty standing snapshot (no prior pin established).
			ext.setReads([]extmgr.MemorySourceRead{{
				Extension: "ext-primary",
				Pages:     []wire.MemoryEntriesResult{{Tagged: true}},
			}}, nil)
			syncCache(t, ctx, svc)

			rawReq := json.RawMessage(`{"session_id":"qa-chat","prepare_recovery":true}`)
			if _, handled, err := book.Answer(ctx, "qa-machine", rawReq, t.Logf, func(c context.Context) (any, bool, error) {
				return svc.NodeAnswer(c, "qa-machine", "assistant.context", rawReq)
			}); !handled || err != nil {
				t.Fatalf("seed Book.Answer = %v, %v", handled, err)
			}

			// Load healthy two-entry batch and start an earlier healthy turn that pauses AFTER Select
			// and BEFORE Remember (ConversationSpaces call #2 of that Context pass).
			ext.setReads(healthyTwoStandingReads(), nil)
			ext.notifyChanged(ctx)
			syncCache(t, ctx, svc)

			earlierEntered := make(chan struct{})
			earlierRelease := make(chan struct{})
			primaryEntered := make(chan struct{})
			primaryRelease := make(chan struct{})
			resolverEntered := make(chan struct{})
			resolverRelease := make(chan struct{})
			var relEarlierOnce, relPrimaryOnce, relResolverOnce sync.Once
			relEarlier := func() { relEarlierOnce.Do(func() { close(earlierRelease) }) }
			relPrimary := func() { relPrimaryOnce.Do(func() { close(primaryRelease) }) }
			relResolver := func() { relResolverOnce.Do(func() { close(resolverRelease) }) }
			defer func() {
				relResolver()
				relEarlier()
				relPrimary()
				synctest.Wait()
			}()

			var calls atomic.Int32
			st.setSpacesHook(func(_ context.Context, ids []string) map[string]string {
				for _, id := range ids {
					if id == "qa-chat" {
						switch calls.Add(1) {
						case 2:
							close(earlierEntered)
							<-earlierRelease
						case 3:
							close(primaryEntered)
							<-primaryRelease
						case 4:
							close(resolverEntered)
							<-resolverRelease
						}
					}
				}
				return map[string]string{}
			})

			earlierDone := make(chan string, 1)
			go func() {
				earlierDone <- svc.Context(ctx, assistant.ContextParams{MachineID: "qa-machine", SessionID: "qa-chat"}).Text
			}()
			<-earlierEntered

			// Switch cache to healthy empty, then run a slow Book.Answer whose stand-in resolver
			// reads the healthy empty batch and times out past 200ms.
			ext.setReads([]extmgr.MemorySourceRead{{
				Extension: "ext-primary",
				Pages:     []wire.MemoryEntriesResult{{Tagged: true}},
			}}, nil)
			ext.notifyChanged(ctx)
			syncCache(t, ctx, svc)

			if _, handled, err := book.Answer(ctx, "qa-machine", rawReq, t.Logf, func(c context.Context) (any, bool, error) {
				return svc.NodeAnswer(c, "qa-machine", "assistant.context", rawReq)
			}); !handled || err != nil {
				t.Fatalf("stand-in Book.Answer = %v, %v", handled, err)
			}

			// Release the discarded stand-in resolver FIRST, then release the earlier healthy turn.
			<-primaryEntered
			<-resolverEntered
			relResolver()
			synctest.Wait()

			relEarlier()
			earlierText := <-earlierDone
			if !strings.Contains(earlierText, "qa-standing-anchor") {
				t.Fatalf("earlier healthy turn missing rule-anchor:\n%s", earlierText)
			}

			// Verify the earlier healthy turn's pin for rule-anchor was NOT blocked by the discarded resolver.
			ext.setReads(healthyTwoStandingReads(), nil)
			ext.notifyChanged(ctx)
			syncCache(t, ctx, svc)
			st.setSpacesHook(nil)
			promoteChatToMain(t, ctx, svc, st)

			probeText := svc.Context(ctx, assistant.ContextParams{MachineID: "qa-machine", SessionID: "qa-chat"}).Text
			idxMainHigh := strings.Index(probeText, "qa-standing-main-high")
			idxAnchor := strings.Index(probeText, "qa-standing-anchor")
			if idxMainHigh < 0 || idxAnchor < 0 {
				t.Fatalf("probe turn missing standing entries:\n%s", probeText)
			}
			if idxMainHigh > idxAnchor {
				t.Fatalf("discarded stand-in resolver raised turn watermark and blocked earlier turn (mainHigh=%d > anchor=%d):\n%s", idxMainHigh, idxAnchor, probeText)
			}

			relPrimary()
			synctest.Wait()
		})
	})
}
