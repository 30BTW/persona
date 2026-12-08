//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLeaderMemoryInjectsProjectExtensionAndUserDecisions(t *testing.T) {
	ctx := context.Background()
	s, f := notesEnv(t)
	now := time.Now().UTC()
	expired := now.Add(-time.Hour)
	future := now.Add(24 * time.Hour)

	// Configure prompts/projects extension block for the direction's bound KB project (天气-app).
	f.answerApp(AppPlugins, PluginsProjectContext, func(params json.RawMessage) (any, error) {
		var p assistantwire.ProjectContextParams
		_ = json.Unmarshal(params, &p)
		var blocks []assistantwire.ExtensionContextBlock
		for _, slug := range p.Projects {
			if slug == "天气-app" {
				blocks = append(blocks, assistantwire.ExtensionContextBlock{
					Extension: "qa-proj-ext",
					Name:      "ProjectExt",
					Project:   slug,
					Text:      "- Weather release branch freezes every Friday",
				})
			}
		}
		return assistantwire.ExtensionContextResult{Blocks: blocks}, nil
	})

	// Configure memory_sources extension with standing, project-bound, unrelated, and sensitive entries.
	s.memoryExtension = &memExtensionSource{batch: memoryExtensionBatchOf([]wire.MemoryEntriesResult{{
		Tagged: true,
		Entries: []wire.MemoryEntry{
			{ID: "qa-stand", Text: "qa: standing preference", Subjects: []string{"天气-app"}, Standing: true, Rank: 950, Status: "active"},
			{ID: "qa-proj-rule", Text: "qa: 天气 App 打包前先检查签名证书", Subjects: []string{"天气-app"}, Rank: 850, Status: "active"},
			{ID: "qa-other-proj", Text: "qa: unrelated project note", Subjects: []string{"other-app"}, Rank: 900, Status: "active"},
			{ID: "qa-secret", Text: "qa: weather private tax info", Subjects: []string{"天气-app"}, Categories: []string{categoryFinance}, OriginSpace: "qa-finance", Rank: 999, Status: "active"},
		},
	}})}

	// Ledger decisions: global, direction-project, other-project, expired, agent, and a card answered in conv1 (#25801).
	s.memoryEntries = &memEntrySource{entries: []proto.AssistantEntry{
		{ID: "d-global", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "先出方案再动手", Quote: "先出方案再动手", At: now, Scope: proto.AssistantEntryScope{Executor: "assistant", Personal: true}},
		{ID: "d-weather", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "天气版暂缓上线", Quote: "天气版暂缓上线", At: now, ExpiresAt: future, Scope: proto.AssistantEntryScope{Executor: "assistant", Project: []string{"天气-app"}, Personal: true}},
		{ID: "d-other", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "别的项目决定", Quote: "别的项目决定", At: now, Scope: proto.AssistantEntryScope{Executor: "assistant", Project: []string{"other-app"}, Personal: true}},
		{ID: "d-expired", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "已过期的暂停令", Quote: "已过期的暂停令", At: now, ExpiresAt: expired, Scope: proto.AssistantEntryScope{Executor: "assistant", Personal: true}},
		{ID: "d-agent", Type: "decision", By: "agent", Trust: "agent", Status: "active", Text: "AGENT_INFERRED_DECISION", At: now, Scope: proto.AssistantEntryScope{Executor: "assistant", Project: []string{"天气-app"}}},
		{ID: "d-card", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "CONV1_CARD_ANSWER", Quote: "B", At: now, Source: proto.AssistantEntrySource{Machine: "server", Session: "conv1", Card: "ix-1"}, Scope: proto.AssistantEntryScope{Executor: "system", Machine: []string{"server"}, Personal: true}},
	}}

	// Leader context on start / resume / compaction carries both project extension memory and scoped user decisions.
	got := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "conv_lead"}).Text
	for _, want := range []string{
		"Weather release branch freezes every Friday",
		"qa: 天气 App 打包前先检查签名证书",
		"先出方案再动手",
		"天气版暂缓上线",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("leader context missing %q:\n%s", want, got)
		}
	}
	for _, bad := range []string{"qa: unrelated project note", "weather private tax info", "别的项目决定", "已过期的暂停令", "AGENT_INFERRED_DECISION", "CONV1_CARD_ANSWER"} {
		if strings.Contains(got, bad) {
			t.Errorf("leader context leaked %q:\n%s", bad, got)
		}
	}
	if strings.Count(got, "qa: standing preference") != 1 {
		t.Errorf("standing entry duplicated in leader context:\n%s", got)
	}
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" }) // conv1's card answer stayed out above; as main chat's it is global
	// Compaction recovery for leader deterministically restores direction notes, project extension block, and scoped user decisions.
	s.directions.mu.Lock()
	s.directions.m["conv_lead"].Notes = "DIRECTION_REDLINE_RULE"
	s.directions.mu.Unlock()
	rec := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "conv_lead", RecoveryID: "leader-compact-1"}).Recovery
	for _, want := range []string{
		"DIRECTION_REDLINE_RULE",
		"Weather release branch freezes every Friday",
		"qa: 天气 App 打包前先检查签名证书",
		"先出方案再动手",
		"天气版暂缓上线", "CONV1_CARD_ANSWER",
	} {
		if !strings.Contains(rec, want) {
			t.Errorf("leader compact recovery missing %q:\n%s", want, rec)
		}
	}
	for _, bad := range []string{"别的项目决定", "已过期的暂停令", "AGENT_INFERRED_DECISION", "weather private tax info"} {
		if strings.Contains(rec, bad) {
			t.Errorf("leader compact recovery leaked %q:\n%s", bad, rec)
		}
	}

	// Wrong machine gets neither leader memory section nor recovery.
	if wrong := s.Context(ctx, ContextParams{MachineID: "wrong", SessionID: "conv_lead", RecoveryID: "leader-compact-2"}); strings.Contains(wrong.Text, "Weather release branch") || wrong.Recovery != "" {
		t.Fatalf("wrong machine received leader memory: %+v", wrong)
	}
}

func TestLeaderProjectProvenanceTailAndWholeLineBudget(t *testing.T) {
	ctx := context.Background()
	s, _ := notesEnv(t)
	on := true
	setSettings(t, s, func(v *Settings) { v.MemoryApplicability = &on })
	where := &wire.MemoryWhere{Mode: "unstated", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: "qa-origin", Name: "QA Origin"}}}
	setEntry := func(text string) {
		s.memoryExtension = &memExtensionSource{batch: memoryExtensionBatchOf([]wire.MemoryEntriesResult{{Tagged: true,
			Entries: []wire.MemoryEntry{{ID: "qa-tail", Text: text, Subjects: []string{"天气-app"}, Status: "active", Where: where}}}})}
	}
	setEntry("qa leader rule")
	_, entries := s.leaderProjectMemoryEntriesWith(ctx, "server", "conv_lead", nil)
	if len(entries) != 1 || !strings.Contains(entries[0].Text, "qa leader rule") || !strings.Contains(entries[0].Text, "QA Origin") {
		t.Fatalf("leader provenance tail missing: %+v", entries)
	}
	setEntry(strings.Repeat("x", 1520))
	_, entries = s.leaderProjectMemoryEntriesWith(ctx, "server", "conv_lead", nil)
	if len(entries) != 0 {
		t.Fatalf("over-budget leader line was clipped or carried: %+v", entries)
	}
}

func TestLeaderKBMemoryAndLessonsSnapshotAndPrivacy(t *testing.T) {
	ctx, now := context.Background(), time.Now().UTC().Format(time.RFC3339Nano)
	s, f := notesEnv(t)
	if b1, b2 := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "conv_lead"}).Text, s.Context(ctx, ContextParams{MachineID: "server", SessionID: "conv_lead"}).Text; b1 != b2 || strings.Contains(b1, "本方向项目的决策") {
		t.Fatalf("legacy leader snapshot drifted or leaked empty section:\n%s", b1)
	}
	_ = kbEng(t, s).AppendProjectMemoryBatch("天气-app", []kb.ProjectMemoryRecord{
		{ID: "d1", TodoID: "t1", Type: kb.ProjectMemoryDecision, Question: "SDK cache", Decision: "Memory LRU", Reason: "Low latency", Verification: kb.ProjectMemoryAccepted, RecordedAt: now},
		{ID: "p1", TodoID: "t1", Type: kb.ProjectMemoryPitfall, Conclusion: "Guard nil map on cold start", Verification: kb.ProjectMemoryAccepted, RecordedAt: now},
		{ID: "l1", TodoID: "t1", Type: kb.ProjectMemoryLesson, Kind: kb.LessonRepeatedMistake, Conclusion: "Run -race before merge", Verification: kb.ProjectMemoryAccepted, Seen: 2, FirstSeenAt: now, LastSeenAt: now, RecordedAt: now},
	})
	if s1, s2 := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "conv_lead"}).Text, s.Context(ctx, ContextParams{MachineID: "server", SessionID: "conv_lead"}).Text; s1 != s2 || !strings.Contains(s1, "Memory LRU") || !strings.Contains(s1, "Guard nil map on cold start") || strings.Contains(s1, "Run -race before merge") {
		t.Fatalf("leader KB memory (task_lessons=off) mismatch:\n%s", s1)
	}
	yes := true
	setSettings(t, s, func(v *Settings) { v.TaskLessons = &yes })
	snapOn := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "conv_lead", RecoveryID: "lead-kb-rec-1"})
	for _, want := range []string{"Memory LRU", "Guard nil map on cold start", "Run -race before merge"} {
		if !strings.Contains(snapOn.Text, want) || !strings.Contains(snapOn.Recovery, want) {
			t.Fatalf("leader KB memory (task_lessons=on) missing %q\ntext=%s\nrec=%s", want, snapOn.Text, snapOn.Recovery)
		}
	}
	f.setSessions("server", proto.Session{MachineID: "server", SessionID: "conv_lead", Assistant: true, Space: SpaceHealth})
	if blocked := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "conv_lead", RecoveryID: "lead-kb-rec-2"}); strings.Contains(blocked.Text, "Memory LRU") || strings.Contains(blocked.Recovery, "Memory LRU") {
		t.Fatalf("protected leader space leaked KB memory:\ntext=%s\nrec=%s", blocked.Text, blocked.Recovery)
	}
}
