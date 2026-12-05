package scheduledrun

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestSilentRun(t *testing.T) {
	prompt := proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: "⏰ 早报（定时任务）\n\n给我今天的早报"}
	empty := proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: ""}
	end := proto.Item{ID: "e1", Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{DurationMS: 900}}
	other := proto.Item{ID: "u2", Role: "user", Kind: proto.KindText, Text: "顺便看下明天的会"}
	reply := proto.Item{ID: "a2", Role: "assistant", Kind: proto.KindText, Text: "今天三个会"}
	for _, tc := range []struct {
		name  string
		items []proto.Item
		ran   bool
		want  bool
	}{
		{"seen working then no output", []proto.Item{prompt}, true, true},
		{"empty assistant item without working", []proto.Item{prompt, empty}, false, false},
		{"thinking", []proto.Item{prompt, {ID: "t1", Role: "assistant", Kind: proto.KindThinking, Text: "想一想"}}, false, false},
		{"empty assistant item after working", []proto.Item{prompt, empty}, true, true},
		{"user mentions task", []proto.Item{{ID: "u3", Role: "user", Kind: proto.KindText, Text: "给我今天的早报呢？"}}, true, false},
		{"end marker", []proto.Item{prompt, end}, false, true},
		{"prompt alone", []proto.Item{prompt}, false, false},
		{"user next turn", []proto.Item{other, empty}, true, false},
		{"answered", []proto.Item{prompt, reply}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SilentRun(tc.items, "", "给我今天的早报", tc.ran); got != tc.want {
				t.Fatalf("SilentRun = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSilentRunWithSelectedPrompt(t *testing.T) {
	const reference = `<persona-context kind="skill" ref="review">Review</persona-context>`
	body := reference + "\n\nReview notes"
	user := proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Scheduled task\n\n" + body}
	empty := proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText}
	if !SilentRun([]proto.Item{user, empty}, "", body, true) {
		t.Fatal("the completed selected prompt with no response was not recognized")
	}
	empty.Text = "The example looks good."
	if SilentRun([]proto.Item{user, empty}, "", body, true) {
		t.Fatal("a selected prompt with a response was marked silent")
	}
}

func latestTurn(items []proto.Item) []proto.Item {
	for i := len(items) - 1; i > 0; i-- {
		if items[i].Role == "user" && items[i].Kind == proto.KindText && !items[i].Queued {
			return items[i:]
		}
	}
	return items
}

func TestReferenceOnlySilentRunMatchesItsOwnTurn(t *testing.T) {
	file := `<persona-context kind="file" path="notes.txt" machine="fixture" cwd="/work" launcher="claude">Notes</persona-context>`
	render := func(runID string) string {
		return prompts.MessageSourceText(file, &proto.MessageSource{Kind: proto.SourceFollowup, ScheduleRunID: runID})
	}
	sent := render("run_current") + "\n\n" + prompts.RenderAssistantSelectedFiles([]prompts.AssistantSelectedFile{{Name: "notes.txt", Path: "/work/notes.txt"}}, "")
	line := fmt.Sprintf(`{"uuid":"u1","parentUuid":null,"type":"user","message":{"role":"user","content":%q}}`, sent)
	log := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(log, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reader := transcript.NewFile(log)
	if _, err := reader.Refresh(); err != nil {
		t.Fatal(err)
	}
	items, _, _ := reader.PageTurns(0, 1, 2000)
	if len(items) != 1 {
		t.Fatalf("node transcript did not retain the scheduled prompt: %+v", items)
	}
	current := items[0]
	another := proto.Item{ID: "other", Role: "user", Kind: proto.KindText, Text: render("run_previous")}
	user := proto.Item{ID: "user", Role: "user", Kind: proto.KindText, Text: "Did the notes get reviewed?"}
	end := proto.Item{ID: "end", Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{DurationMS: 300}}
	for _, tc := range []struct {
		name  string
		items []proto.Item
		ran   bool
		want  bool
	}{
		{"ended", []proto.Item{current, end}, false, true},
		{"seen working then idle", []proto.Item{current}, true, true},
		{"prompt only with no end evidence", []proto.Item{current}, false, false},
		{"different scheduled run", []proto.Item{current, end, another, end}, true, false},
		{"user follow-up", []proto.Item{current, end, user, end}, true, false},
		{"nonempty reply", []proto.Item{current, {Role: "assistant", Kind: proto.KindText, Text: "Reviewed."}, end}, true, false},
		{"tool call", []proto.Item{current, {Role: "assistant", Kind: proto.KindToolUse, ToolName: "Read"}, end}, true, false},
		{"user interrupted", []proto.Item{current, {Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice}, end}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SilentRun(latestTurn(tc.items), "run_current", file, tc.ran); got != tc.want {
				t.Fatalf("SilentRun = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSilentRunInAReusedChat(t *testing.T) {
	at := time.Date(2026, 11, 16, 8, 0, 0, 0, time.UTC)
	run := prompts.RenderTaskRun(prompts.TaskRun{Label: "早报", Prompt: "给我今天的早报", Due: at, Continued: true})
	if prompts.ParseInjected(run) == nil {
		t.Fatal("the run's prompt is not injected: the page would stop at it")
	}
	n := 0
	line := func(b *strings.Builder, format string, args ...any) {
		parent := "null"
		if n > 0 {
			parent = fmt.Sprintf(`"l%d"`, n)
		}
		n++
		fmt.Fprintf(b, `{"uuid":"l%d","parentUuid":%s,"timestamp":"2026-11-16T08:%02d:00Z",`+format+"}\n", append([]any{n, parent, n}, args...)...)
	}
	user := func(b *strings.Builder, text string) {
		line(b, `"type":"user","message":{"role":"user","content":%q}`, text)
	}
	reply := func(b *strings.Builder, text string) {
		line(b, `"type":"assistant","message":{"role":"assistant","id":"m%d","content":[{"type":"text","text":%q}]}`, n+1, text)
	}
	tool := func(b *strings.Builder) {
		line(b, `"type":"assistant","message":{"role":"assistant","id":"m%d","content":[{"type":"tool_use","id":"tu%d","name":"Read","input":{"file_path":"a.md"}}]}`, n+1, n+1)
	}
	end := func(b *strings.Builder) { line(b, `"type":"system","subtype":"turn_duration","durationMs":900`) }
	page := func(build func(b *strings.Builder)) []proto.Item {
		var b strings.Builder
		build(&b)
		p := filepath.Join(t.TempDir(), "s.jsonl")
		if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		f := transcript.NewFile(p)
		if _, err := f.Refresh(); err != nil {
			t.Fatal(err)
		}
		items, _, _ := f.PageTurns(0, 1, 2000)
		return items
	}
	previous := func(b *strings.Builder) { user(b, run); reply(b, "今天三个会"); end(b) }
	for _, tc := range []struct {
		name  string
		build func(b *strings.Builder)
		want  bool
	}{
		{"a fresh chat", func(b *strings.Builder) { user(b, run); end(b) }, true},
		{"after a run that replied", func(b *strings.Builder) { previous(b); user(b, run); end(b) }, true},
		{"after a run that replied, working only", func(b *strings.Builder) { previous(b); user(b, run) }, true},
		{"this run replied", func(b *strings.Builder) { previous(b); user(b, run); reply(b, "今天两个会"); end(b) }, false},
		{"this run called a tool", func(b *strings.Builder) { previous(b); user(b, run); tool(b); end(b) }, false},
		{"the user wrote since", func(b *strings.Builder) {
			previous(b)
			user(b, run)
			end(b)
			user(b, "顺便看下明天的会")
			end(b)
		}, false},
	} {
		items := page(tc.build)
		if got := SilentRun(latestTurn(items), "", "给我今天的早报", true); got != tc.want {
			t.Errorf("%s: SilentRun = %v, want %v (page %+v)", tc.name, got, tc.want, items)
		}
	}
	if items := page(func(b *strings.Builder) { previous(b); user(b, run); end(b) }); !slices.ContainsFunc(items, func(it proto.Item) bool {
		return it.Text == "今天三个会"
	}) {
		t.Fatalf("the page did not reach the previous run: %+v", items)
	}
}

func TestRunAsk(t *testing.T) {
	for _, tc := range []struct {
		ask, prompt string
		want        bool
	}{
		{"Check status", "Check status", true},
		{"Header\n\nCheck status", "Check status", true},
		{"Header\n\nCheck status\n\nKB hint", "Check status", true},
		{"Where is the briefing?", "briefing", false},
		{"Check status", "", false},
	} {
		if got := RunAsk(tc.ask, tc.prompt); got != tc.want {
			t.Errorf("RunAsk(%q, %q) = %v, want %v", tc.ask, tc.prompt, got, tc.want)
		}
	}
}
