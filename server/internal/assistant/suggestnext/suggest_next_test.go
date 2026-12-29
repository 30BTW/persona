package suggestnext

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// The suggestion's own rules, on no Host: what the model reads, how its answer is cleaned, and how a session row shows
// a suggestion. The root's suggest_next_test.go runs the rest through the whole Service.

// pushRisky stands in for the root's risky words (agents_work_turns.go), which the work agents share.
func pushRisky(t string) bool { return strings.Contains(strings.ToLower(t), "push") }

func codexSession() proto.Session {
	return proto.Session{SessionID: "cx1", Agent: "codex", PaneID: "p1", Cwd: "/home/u/src/app"}
}

func TestSuggestionTurnsCap(t *testing.T) {
	var items []proto.Item
	for i := range 12 {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		items = append(items, proto.Item{Seq: i + 1, Role: role, Kind: proto.KindText, Text: strings.Repeat("x", 2000)})
	}
	items = append(items, proto.Item{Role: "user", Kind: proto.KindText, Text: "injected", Injected: &proto.Injected{Kind: proto.InjectedFollowup}},
		proto.Item{Role: "user", Kind: proto.KindText, Text: "a picture", Image: &proto.Image{}})
	got := suggestionTurns(items)
	if len(got) > suggestMaxMessages {
		t.Fatalf("%d messages", len(got))
	}
	total := 0
	for _, m := range got {
		total += len([]rune(m.Text))
		if m.Text == "injected" || m.Text == "a picture" {
			t.Fatalf("read %q", m.Text)
		}
	}
	if total > suggestMaxChars {
		t.Fatalf("%d characters", total)
	}
	if got[len(got)-1].Role != "assistant" { // oldest first: the newest visible message last
		t.Fatalf("order: %+v", got[len(got)-1].Role)
	}
}

func TestCleanSuggestion(t *testing.T) {
	for in, want := range map[string]string{
		"  Fix both  ": "Fix both",
		`"Fix both"`:   "Fix both",
		"「继续」":         "继续",
		"NONE":         "",
		"none.":        "",
		"a\nb":         "",
		"":             "",
		"`ls`":         "ls",
		"Do 1 and 3":   "Do 1 and 3",
	} {
		if got := cleanSuggestion(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// A risky suggestion of Claude Code's own is marked too.
func TestDecorateSuggestionMarksRisky(t *testing.T) {
	sess := proto.Session{SessionID: "cl1", Agent: "claude", PaneID: "p1", Suggestion: "push to main"}
	Decorate(&sess, nil, pushRisky)
	if !sess.SuggestionRisky {
		t.Fatal("not risky")
	}
	cx := codexSession()
	cx.Status = proto.StatusWorking
	Decorate(&cx, map[string]Reply{"cx1": {text: "Fix both"}}, pushRisky)
	if cx.Suggestion != "" {
		t.Fatal("suggested while working")
	}
	cx.Status = proto.StatusDone
	Decorate(&cx, map[string]Reply{"cx1": {text: "Fix both"}}, pushRisky)
	if cx.Suggestion != "Fix both" || cx.SuggestionRisky {
		t.Fatalf("%q %v", cx.Suggestion, cx.SuggestionRisky)
	}
}

func TestSuggestionTurnsFiltersBackgroundAndPersonaContext(t *testing.T) {
	items := []proto.Item{
		{Seq: 1, Role: "user", Kind: proto.KindText, Text: "<persona-context kind=\"context\">now: 2026-12-29</persona-context>\nHelp me fix the build"},
		{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Sure, checking it now."},
		{Seq: 3, Role: "user", Kind: proto.KindText, Text: "Scheduled status check", Source: &proto.MessageSource{Kind: proto.SourcePatrol}},
		{Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Patrol found nothing."},
		{Seq: 5, Role: "user", Kind: proto.KindText, Text: "<persona-context kind=\"context\">snapshot</persona-context>\nShould I run the tests?"},
		{Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Yes, run the unit tests first."},
	}
	got := suggestionTurns(items)
	if len(got) != 4 {
		t.Fatalf("got %d turns, want 4: %+v", len(got), got)
	}
	if got[0].Text != "Help me fix the build" || got[2].Text != "Should I run the tests?" {
		t.Fatalf("did not strip <persona-context>: %+v", got)
	}
	for _, turn := range got {
		if strings.Contains(turn.Text, "Patrol") || strings.Contains(turn.Text, "Scheduled") || strings.Contains(turn.Text, "persona-context") {
			t.Fatalf("leaked background or system snapshot into suggestion turns: %q", turn.Text)
		}
	}
}

func TestLatestTurnIsBackground(t *testing.T) {
	for _, tc := range []struct {
		name  string
		items []proto.Item
		want  bool
	}{
		{
			name: "normal owner turn",
			items: []proto.Item{
				{Role: "user", Kind: proto.KindText, Text: "Fix the bug"},
				{Role: "assistant", Kind: proto.KindText, Text: "Done."},
			},
			want: false,
		},
		{
			name: "background wake turn",
			items: []proto.Item{
				{Role: "user", Kind: proto.KindText, Text: "Run build"},
				{Role: "assistant", Kind: proto.KindText, Text: "Started."},
				{Role: "user", Kind: proto.KindText, Text: "Background command finished", Wake: true},
				{Role: "assistant", Kind: proto.KindText, Text: "Build succeeded."},
			},
			want: true,
		},
		{
			name: "supervision background round",
			items: []proto.Item{
				{Role: "user", Kind: proto.KindText, Text: "Hello"},
				{Role: "assistant", Kind: proto.KindText, Text: "Hi"},
				{Role: "user", Kind: proto.KindText, Text: "Task update", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
				{Role: "assistant", Kind: proto.KindText, Text: "Noted."},
			},
			want: true,
		},
		{
			name: "conversation relay round",
			items: []proto.Item{
				{Role: "user", Kind: proto.KindText, Text: "Relay from another chat", Source: &proto.MessageSource{Kind: proto.SourceConversation}},
				{Role: "assistant", Kind: proto.KindText, Text: "Handled."},
			},
			want: true,
		},
		{
			name: "continues own work after limit reset is not background",
			items: []proto.Item{
				{Role: "user", Kind: proto.KindText, Text: "Continue", Injected: &proto.Injected{Kind: proto.InjectedFollowup, State: "limit_continue"}},
				{Role: "assistant", Kind: proto.KindText, Text: "Finished!"},
			},
			want: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := latestTurnIsBackground(tc.items); got != tc.want {
				t.Fatalf("latestTurnIsBackground() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLatestTurnSignalsExtractsSanitizedWorkSummary(t *testing.T) {
	exit2 := 2
	last := []proto.Item{
		{Seq: 1, Role: "user", Kind: proto.KindText, Text: "Update auth and run tests"},
		{Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Edit", ToolInput: []byte(`{"file_path":"/home/alice/repo/server/auth.go"}`)},
		{Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Outcome: &proto.ToolOutcome{
			Status: proto.OutcomeOK,
			Files:  []proto.OutcomeFile{{Path: "/home/alice/repo/server/auth_test.go", Adds: 10}},
		}},
		{Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t2", ToolName: "Bash", ToolInput: []byte(`{"command":"go test ./..."}`)},
		{Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t2", IsError: true, Text: "FAIL TestLogin: invalid token sk-1234567890abcdef1234", Outcome: &proto.ToolOutcome{
			Status:   proto.OutcomeFailed,
			ExitCode: &exit2,
		}},
		{Seq: 6, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t3", PlanSnapshot: &proto.PlanSnapshot{
			Done:  1,
			Total: 3,
			Items: []proto.PlanSnapshotItem{
				{ID: "todo:1", Subject: "Edit auth.go", Status: proto.PlanSnapshotItemStatusCompleted},
				{ID: "todo:2", Subject: "Fix TestLogin", Status: proto.PlanSnapshotItemStatusInProgress},
				{ID: "todo:3", Subject: "Update docs", Status: proto.PlanSnapshotItemStatusPending},
			},
		}},
		{Seq: 7, Role: "assistant", Kind: proto.KindText, Text: "Auth is updated, TestLogin failed."},
	}
	signals := latestTurnSignals(last)
	joined := strings.Join(signals, "\n")
	if !strings.Contains(joined, "Changed files: server/auth.go, server/auth_test.go") {
		t.Fatalf("missing changed files signal:\n%s", joined)
	}
	if !strings.Contains(joined, "Failed Bash (exit 2): FAIL TestLogin: invalid token [REDACTED]") {
		t.Fatalf("missing sanitized failure signal:\n%s", joined)
	}
	if strings.Contains(joined, "sk-1234567890abcdef1234") {
		t.Fatalf("secret leaked into signals:\n%s", joined)
	}
	if !strings.Contains(joined, "Unfinished plan (1/3 done): Fix TestLogin; Update docs") {
		t.Fatalf("missing plan signal:\n%s", joined)
	}
}

func TestLatestTurnSignalsSkipsFailedEditsAndRedactsAllSecretTokens(t *testing.T) {
	last := []proto.Item{
		{Seq: 1, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "e-denied", ToolName: "Edit", ToolInput: []byte(`{"file_path":"/repo/secret/denied.go"}`)},
		{Seq: 2, Role: "user", Kind: proto.KindToolResult, ToolUseID: "e-denied", Outcome: &proto.ToolOutcome{Status: proto.OutcomeDenied}},
		{Seq: 3, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "e-err", ToolName: "Write", ToolInput: []byte(`{"file_path":"/repo/secret/failed.go"}`)},
		{Seq: 4, Role: "user", Kind: proto.KindToolResult, ToolUseID: "e-err", IsError: true, Text: "validation failed"},
		{Seq: 5, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "e-ok", ToolName: "Edit", ToolInput: []byte(`{"file_path":"/repo/pkg/good.go"}`)},
		{Seq: 6, Role: "user", Kind: proto.KindToolResult, ToolUseID: "e-ok", Outcome: &proto.ToolOutcome{Status: proto.OutcomeOK}},
		{Seq: 7, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "b1", ToolName: "Bash"},
		{Seq: 8, Role: "user", Kind: proto.KindToolResult, ToolUseID: "b1", IsError: true, Text: "error auth failed key sk-abcdefghijklmnopqrstuvwxyz and raw ABCDEFGHIJKLMNOPQRSTUVWXYZ"},
	}
	signals := latestTurnSignals(last)
	joined := strings.Join(signals, "\n")
	if !strings.Contains(joined, "Changed files: pkg/good.go") {
		t.Fatalf("missing successful changed file:\n%s", joined)
	}
	for _, bad := range []string{"denied.go", "failed.go", "sk-abcdefghijklmnopqrstuvwxyz", "ABCDEFGHIJKLMNOPQRSTUVWXYZ"} {
		if strings.Contains(joined, bad) {
			t.Fatalf("unexpected %q in signals:\n%s", bad, joined)
		}
	}
	if !strings.Contains(joined, "key [REDACTED] and raw [REDACTED]") {
		t.Fatalf("expected both letter-only tokens to be redacted:\n%s", joined)
	}
}
