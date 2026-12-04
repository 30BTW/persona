//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"errors"
	"fmt"
	"html"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type fakeTopicContextStore struct {
	Store
	logicals   map[[2]string]*db.LogicalConversation
	boards     map[db.AssistantConversationTopicKey]*db.AssistantConversationTopicSnapshot
	logicalErr error
	topicsErr  error
}

func (f *fakeTopicContextStore) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	if f.logicalErr != nil {
		return nil, f.logicalErr
	}
	return f.logicals[[2]string{machine, session}], nil
}

func (f *fakeTopicContextStore) AssistantConversationTopics(_ context.Context, key db.AssistantConversationTopicKey) (*db.AssistantConversationTopicSnapshot, error) {
	if f.topicsErr != nil {
		return nil, f.topicsErr
	}
	return f.boards[key], nil
}

func topicContextFixture(t *testing.T, locale string) (*Service, *fakeHub, *fakeTopicContextStore) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.hello.Locale = locale
	f.settings = &Settings{
		MachineID:                     "server",
		Main:                          "main-chat",
		Leaders:                       []string{"lead-chat"},
		BackgroundSupervisor:          "bg-chat",
		BackgroundSupervisorMachineID: "server",
	}
	f.setSessions("server",
		proto.Session{MachineID: "server", SessionID: "main-chat", Assistant: true, Cwd: "/home/u/.persona/assistant"},
		proto.Session{MachineID: "server", SessionID: "lead-chat", Assistant: true, Cwd: "/home/u/.persona/assistant"},
		proto.Session{MachineID: "server", SessionID: "side-chat", Assistant: true, Cwd: "/home/u/.persona/assistant"},
		proto.Session{MachineID: "server", SessionID: "bg-chat", Assistant: true, Cwd: "/home/u/.persona/assistant"},
		proto.Session{MachineID: "server", SessionID: "health-chat", Assistant: true, Space: SpaceHealth, Cwd: "/home/u/.persona/health"},
		proto.Session{MachineID: "server", SessionID: "quiet-chat", Assistant: true, Space: "quiet", Cwd: "/home/u/.persona/tracks/quiet"},
	)
	st := &fakeTopicContextStore{
		Store:    &memStore{},
		logicals: map[[2]string]*db.LogicalConversation{},
		boards:   map[db.AssistantConversationTopicKey]*db.AssistantConversationTopicSnapshot{},
	}
	s := newServiceOn(t, f, st)
	s.live.mu.Lock()
	s.live.snap = &prompts.Snapshot{Now: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC), Zone: "UTC"}
	s.live.at = time.Now()
	s.live.mu.Unlock()
	return s, f, st
}

func addLogicalTopicBoard(st *fakeTopicContextStore, machine, space, logicalID string, aliasSession string, topics []db.AssistantConversationTopicRow) {
	lc := &db.LogicalConversation{MachineID: machine, SessionID: logicalID}
	st.logicals[[2]string{machine, logicalID}] = lc
	if aliasSession != "" {
		st.logicals[[2]string{machine, aliasSession}] = lc
	}
	key := db.AssistantConversationTopicKey{MachineID: machine, Space: space, LogicalConversationID: logicalID}
	st.boards[key] = &db.AssistantConversationTopicSnapshot{
		Board: db.AssistantConversationTopicBoardRow{
			LogicalConversationID: logicalID,
			MachineID:             machine,
			Space:                 space,
			Version:               1,
			Freshness:             "fresh",
			UpdatedAt:             time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC),
		},
		Topics: topics,
	}
}

func TestConversationTopicsContextEmptyAndDeletedZeroCost(t *testing.T) {
	ctx := context.Background()

	// 1. Store without conversationTopicContextStore emits nothing.
	fPlain := newFakeHub().withMachine()
	fPlain.settings = &Settings{MachineID: "server", Main: "main-chat"}
	sPlain := newServiceOn(t, fPlain, &memStore{})
	sPlain.live.mu.Lock()
	sPlain.live.snap, sPlain.live.at = &prompts.Snapshot{Now: time.Now(), Zone: "UTC"}, time.Now()
	sPlain.live.mu.Unlock()
	if sec := sPlain.conversationTopicsSection(ctx, "server", "main-chat", ""); sec != "" {
		t.Fatalf("incapable store must emit empty section, got %q", sec)
	}

	// 2. Capable store with no board emits nothing.
	s, _, st := topicContextFixture(t, "zh-Hans")
	baseline := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "main-chat"}).Text
	if strings.Contains(baseline, "当前对话议题") {
		t.Fatalf("chat without board must emit 0 bytes of topics, got:\n%s", baseline)
	}

	// 3. Board with only tombstoned (deleted) topics emits nothing (0 bytes).
	delAt := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	addLogicalTopicBoard(st, "server", "", "main-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "main-chat", ID: "t1", Title: "Deleted pending", Status: "needs_action", DeletedAt: &delAt, UpdatedAt: delAt},
		{LogicalConversationID: "main-chat", ID: "t2", Title: "Deleted resolved", Status: "resolved", Resolution: "Done", DeletedAt: &delAt, UpdatedAt: delAt},
	})
	withDeleted := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "main-chat"}).Text
	if strings.Contains(withDeleted, "当前对话议题") || strings.Contains(withDeleted, "Deleted pending") {
		t.Fatalf("all-deleted board must emit 0 bytes, got:\n%s", withDeleted)
	}
}

func TestConversationTopicsContextPriorityBudgetAndUTF8(t *testing.T) {
	base := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	delAt := base.Add(10 * time.Minute)

	// Priority: needs_action newest-first, then up to 3 recent handed_off/resolved newest-first.
	snap := &db.AssistantConversationTopicSnapshot{
		Topics: []db.AssistantConversationTopicRow{
			{ID: "na-old", Title: "Older pending item", Status: "needs_action", UpdatedAt: base.Add(1 * time.Minute)},
			{ID: "na-new", Title: "Newest pending item", Status: "needs_action", UpdatedAt: base.Add(5 * time.Minute)},
			{ID: "del-1", Title: "Should never appear", Status: "needs_action", DeletedAt: &delAt, UpdatedAt: base.Add(9 * time.Minute)},
			{ID: "res-1", Title: "Oldest resolved", Status: "resolved", Resolution: "Done 1", UpdatedAt: base.Add(1 * time.Minute)},
			{ID: "ho-1", Title: "Handed off item", Status: "handed_off", TodoID: "todo_42", UpdatedAt: base.Add(4 * time.Minute)},
			{ID: "res-2", Title: "Mid resolved", Status: "resolved", Resolution: "Done 2", UpdatedAt: base.Add(3 * time.Minute)},
			{ID: "res-3", Title: "Newest resolved", Status: "resolved", Resolution: "Done 3", UpdatedAt: base.Add(6 * time.Minute)},
		},
	}

	got := fitConversationTopicsSnapshot(snap, "English", conversationTopicsContextMaxBytes)
	if len(got) == 0 || len(got) > conversationTopicsContextMaxBytes || !utf8.ValidString(got) {
		t.Fatalf("invalid fitted section: len=%d valid=%v\n%s", len(got), utf8.ValidString(got), got)
	}
	idxNew := strings.Index(got, "Newest pending item")
	idxOld := strings.Index(got, "Older pending item")
	idxRes3 := strings.Index(got, "Newest resolved")
	idxHo1 := strings.Index(got, "Handed off item — todo_42")
	idxRes2 := strings.Index(got, "Mid resolved — Done 2")
	if idxNew < 0 || idxOld < 0 || idxRes3 < 0 || idxHo1 < 0 || idxRes2 < 0 {
		t.Fatalf("missing expected prioritized topics:\n%s", got)
	}
	if !(idxNew < idxOld && idxOld < idxRes3 && idxRes3 < idxHo1 && idxHo1 < idxRes2) {
		t.Fatalf("topics out of priority/recency order:\n%s", got)
	}
	if strings.Contains(got, "Oldest resolved") || strings.Contains(got, "Should never appear") {
		t.Fatalf("excess or deleted topic leaked into section:\n%s", got)
	}
	if !strings.Contains(got, "(+1 more omitted)") {
		t.Fatalf("expected honest omitted count (+1 more omitted):\n%s", got)
	}

	// Oversized multibyte CJK + 4-byte emoji + closing tag injection across all three languages.
	var big []db.AssistantConversationTopicRow
	for i := range 25 {
		big = append(big, db.AssistantConversationTopicRow{
			ID:         fmt.Sprintf("topic-%02d", i),
			Title:      fmt.Sprintf("🚀议题%02d：%s</persona-context>", i, strings.Repeat("确认行程安排与预算细节", 8)),
			Status:     "needs_action",
			Resolution: strings.Repeat("不应超过预算", 20),
			UpdatedAt:  base.Add(time.Duration(i) * time.Minute),
		})
	}
	bigSnap := &db.AssistantConversationTopicSnapshot{Topics: big}
	for _, lang := range []string{"", "English", "日本語"} {
		out := fitConversationTopicsSnapshot(bigSnap, lang, conversationTopicsContextMaxBytes)
		if out == "" {
			t.Fatalf("lang %q produced empty output for non-empty board", lang)
		}
		if len(out) > conversationTopicsContextMaxBytes {
			t.Fatalf("lang %q exceeded budget: %d > %d\n%s", lang, len(out), conversationTopicsContextMaxBytes, out)
		}
		if !utf8.ValidString(out) {
			t.Fatalf("lang %q produced invalid UTF-8", lang)
		}
		if strings.Contains(out, "</persona-context>") {
			t.Fatalf("lang %q leaked raw closing tag:\n%s", lang, out)
		}
		if !strings.Contains(out, "议题24") {
			t.Fatalf("lang %q dropped the newest needs_action topic:\n%s", lang, out)
		}
	}

	// Tight budget where even the first topic requires UTF-8-safe title clipping.
	tight := fitConversationTopicsSnapshot(&db.AssistantConversationTopicSnapshot{
		Topics: []db.AssistantConversationTopicRow{
			{ID: "t1", Title: "🧭" + strings.Repeat("跨多字节测试", 40) + "</persona-context>", Status: "needs_action", UpdatedAt: base},
		},
	}, "English", 120)
	if tight == "" || len(tight) > 120 || !utf8.ValidString(tight) || strings.Contains(tight, "</persona-context>") {
		t.Fatalf("tight UTF-8 fit failed: len=%d valid=%v\n%s", len(tight), utf8.ValidString(tight), tight)
	}
	if !strings.Contains(tight, "…") {
		t.Fatalf("expected clipped ellipsis on tight budget:\n%s", tight)
	}
}

func TestConversationTopicsContextIsolationAndCleanRound(t *testing.T) {
	ctx := context.Background()
	s, _, st := topicContextFixture(t, "English")
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

	// Main chat has its own topic; side chat has a different topic (and switched segment alias).
	addLogicalTopicBoard(st, "server", "", "main-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "main-chat", ID: "m1", Title: "Main secret pending", Status: "needs_action", UpdatedAt: now},
	})
	addLogicalTopicBoard(st, "server", "", "side-chat", "side-seg-2", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "side-chat", ID: "s1", Title: "Side own topic", Status: "needs_action", UpdatedAt: now},
	})
	// Health track chat has its own board in space "health", plus a decoy board in space "" for the same ID.
	addLogicalTopicBoard(st, "server", "health", "health-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "health-chat", ID: "h1", Title: "Health checkup follow-up", Status: "needs_action", UpdatedAt: now},
	})
	addLogicalTopicBoard(st, "server", "", "health-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "health-chat", ID: "h-main-decoy", Title: "Main space decoy", Status: "needs_action", UpdatedAt: now},
	})
	// Quiet track with Context="none" must stay empty even if a board exists.
	s.trackReg.mu.Lock()
	s.trackReg.list = append(s.builtinTracks(), trackEntry{
		Slug:   "quiet",
		Title:  "Quiet",
		Config: assistantwire.TrackKindConfig{Context: "none"},
	})
	s.trackReg.at = time.Now()
	s.trackReg.mu.Unlock()
	addLogicalTopicBoard(st, "server", "quiet", "quiet-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "quiet-chat", ID: "q1", Title: "Quiet board topic", Status: "needs_action", UpdatedAt: now},
	})
	// Background supervisor decoy board must never inject.
	addLogicalTopicBoard(st, "server", "", "bg-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "bg-chat", ID: "b1", Title: "Background decoy", Status: "needs_action", UpdatedAt: now},
	})

	// 1. Main chat sees only its own topic.
	mainCtx := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "main-chat"}).Text
	if !strings.Contains(mainCtx, "Main secret pending") {
		t.Fatalf("main chat missing own topic:\n%s", mainCtx)
	}
	for _, leak := range []string{"Side own topic", "Health checkup follow-up", "Quiet board topic"} {
		if strings.Contains(mainCtx, leak) {
			t.Fatalf("main chat leaked %q:\n%s", leak, mainCtx)
		}
	}

	// 2. Side chat (and its switched segment ID) sees only its own topic.
	sideCtx := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "side-chat"}).Text
	if !strings.Contains(sideCtx, "Side own topic") || strings.Contains(sideCtx, "Main secret pending") {
		t.Fatalf("side chat isolation failed:\n%s", sideCtx)
	}
	if segSec := s.conversationTopicsSection(ctx, "server", "side-seg-2", ""); !strings.Contains(segSec, "Side own topic") {
		t.Fatalf("switched execution segment failed to resolve logical board: %q", segSec)
	}

	// 3. Health track conversation sees ONLY its own health-space board, never main-space decoy or main chat.
	healthCtx := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "health-chat"}).Text
	if !strings.Contains(healthCtx, "Health checkup follow-up") {
		t.Fatalf("health track missing its own topic:\n%s", healthCtx)
	}
	for _, leak := range []string{"Main secret pending", "Main space decoy", "Side own topic"} {
		if strings.Contains(healthCtx, leak) {
			t.Fatalf("health track leaked %q:\n%s", leak, healthCtx)
		}
	}

	// 4. Track with context=none stays empty.
	quietCtx := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "quiet-chat"}).Text
	if quietCtx != "" {
		t.Fatalf("track with context=none must stay empty, got:\n%s", quietCtx)
	}

	// 5. Unknown-space conversation (mainKnown == false) gets no topics.
	addLogicalTopicBoard(st, "server", "", "unknown-space-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "unknown-space-chat", ID: "u1", Title: "Unknown space decoy", Status: "needs_action", UpdatedAt: now},
	})
	unknownCtx := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "unknown-space-chat"}).Text
	if strings.Contains(unknownCtx, "Unknown space decoy") {
		t.Fatalf("unknown-space session must not inject main-space topics:\n%s", unknownCtx)
	}

	// 6. Background supervisor gets no topics.
	bgCtx := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "bg-chat"}).Text
	if strings.Contains(bgCtx, "Background decoy") {
		t.Fatalf("background supervisor must not inject topics:\n%s", bgCtx)
	}

	// 7. Granted cleanRound scheduled turn gets 0 topics even on a session that has a board.
	s.sched.mu.Lock()
	if s.sched.clean == nil {
		s.sched.clean = map[string]string{}
	}
	s.sched.clean["main-chat"] = "sched-task-1"
	s.sched.mu.Unlock()
	cleanCtx := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "main-chat"}).Text
	if strings.Contains(cleanCtx, "Main secret pending") || strings.Contains(cleanCtx, "Conversation topics") {
		t.Fatalf("cleanRound must never inject conversation topics:\n%s", cleanCtx)
	}
	s.sched.mu.Lock()
	delete(s.sched.clean, "main-chat")
	s.sched.mu.Unlock()

	// 8. Direction firstAfterClear turn gets no topics.
	clearCtx := context.WithValue(ctx, directionClearFirstTurnKey{}, true)
	afterClear := s.Context(clearCtx, ContextParams{MachineID: "server", SessionID: "main-chat"}).Text
	if strings.Contains(afterClear, "Main secret pending") {
		t.Fatalf("firstAfterClear must not inject conversation topics:\n%s", afterClear)
	}
}

func TestConversationTopicsContextFailOpenOnDBError(t *testing.T) {
	ctx := context.Background()
	s, _, st := topicContextFixture(t, "English")
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	addLogicalTopicBoard(st, "server", "", "main-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "main-chat", ID: "m1", Title: "Pending work", Status: "needs_action", UpdatedAt: now},
	})

	// Error reading topic board: fail open, live snapshot still returned, no topics section, no fake empty state.
	st.topicsErr = errors.New("postgres temporarily unavailable")
	res := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "main-chat"})
	if res.Text == "" {
		t.Fatal("DB error must not block live context snapshot")
	}
	if strings.Contains(res.Text, "Conversation topics") || strings.Contains(res.Text, "Pending work") {
		t.Fatalf("DB error must omit topics section without fabricating state:\n%s", res.Text)
	}

	// Error resolving logical conversation: same fail-open behavior.
	st.topicsErr = nil
	st.logicalErr = errors.New("logical lookup timeout")
	res = s.Context(ctx, ContextParams{MachineID: "server", SessionID: "main-chat"})
	if res.Text == "" {
		t.Fatal("logical lookup error must not block live context snapshot")
	}
	if strings.Contains(res.Text, "Conversation topics") || strings.Contains(res.Text, "Pending work") {
		t.Fatalf("logical lookup error must omit topics section:\n%s", res.Text)
	}
}

func TestConversationTopicsContextCompactionRecoveryNoDuplication(t *testing.T) {
	ctx := context.Background()
	s, _, st := topicContextFixture(t, "English")
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	addLogicalTopicBoard(st, "server", "", "main-chat", "", []db.AssistantConversationTopicRow{
		{LogicalConversationID: "main-chat", ID: "t1", Title: "Finalize travel itinerary", Status: "needs_action", UpdatedAt: now},
		{LogicalConversationID: "main-chat", ID: "t2", Title: "Book flight", Status: "resolved", Resolution: "Booked morning flight", UpdatedAt: now.Add(-time.Minute)},
	})

	// 1. Normal post-compaction turn (RecoveryOnly == false):
	//    Live snapshot carries the topics section; Recovery must NOT duplicate it.
	normal := s.Context(ctx, ContextParams{
		MachineID:  "server",
		SessionID:  "main-chat",
		RecoveryID: "chk-normal",
	})
	if !strings.Contains(normal.Text, "Finalize travel itinerary") || !strings.Contains(normal.Text, "Book flight — Booked morning flight") {
		t.Fatalf("live post-compaction snapshot missing topics:\n%s", normal.Text)
	}
	if normal.Recovery == "" {
		t.Fatal("expected compact recovery block on post-compaction turn")
	}
	if strings.Contains(normal.Recovery, "Finalize travel itinerary") || strings.Contains(normal.Recovery, "conversation/main-chat/topics") {
		t.Fatalf("normal post-compaction turn duplicated topics in compact recovery:\n%s", normal.Recovery)
	}

	// 2. Native mid-turn compaction hook (RecoveryOnly == true):
	//    No live snapshot is returned; Recovery carries bounded [state | conversation/main-chat/topics].
	hook := s.Context(ctx, ContextParams{
		MachineID:    "server",
		SessionID:    "main-chat",
		RecoveryID:   "chk-hook",
		RecoveryOnly: true,
	})
	if hook.Text != "" {
		t.Fatalf("RecoveryOnly must not return live snapshot text, got:\n%s", hook.Text)
	}
	unescaped := html.UnescapeString(hook.Recovery)
	if !strings.Contains(unescaped, "[state | conversation/main-chat/topics]") ||
		!strings.Contains(unescaped, "Finalize travel itinerary") ||
		!strings.Contains(unescaped, "Book flight — Booked morning flight") {
		t.Fatalf("RecoveryOnly hook missing bounded conversation topics state:\n%s", unescaped)
	}
	if len(hook.Recovery) > compactRecoveryBytes || !utf8.ValidString(hook.Recovery) {
		t.Fatalf("RecoveryOnly exceeded compact recovery budget: len=%d", len(hook.Recovery))
	}

	// 3. RecoveryOnly on DB failure still fails open and produces a valid recovery block without topics.
	st.topicsErr = errors.New("db down")
	hookErr := s.Context(ctx, ContextParams{
		MachineID:    "server",
		SessionID:    "main-chat",
		RecoveryID:   "chk-hook-err",
		RecoveryOnly: true,
	})
	if hookErr.Recovery == "" || strings.Contains(hookErr.Recovery, "conversation/main-chat/topics") {
		t.Fatalf("RecoveryOnly DB error must fail open cleanly:\n%s", hookErr.Recovery)
	}
}
