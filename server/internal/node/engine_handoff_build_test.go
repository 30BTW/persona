//go:build !node_shard || node_launcher

package node

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The handoff note's builder on items made up here (agentexec/modelswitch/handoff.go); engine_handoff_test.go reads real
// transcript files.

const handoffEnd = "== End of handoff note; the user's new message follows =="

func hUser(seq int, text string) proto.Item {
	return proto.Item{ID: fmt.Sprintf("u%d#0", seq), Seq: seq, Role: "user", Kind: proto.KindText, Text: text}
}

func hSaid(seq int, text string) proto.Item {
	return proto.Item{ID: fmt.Sprintf("a%d#0", seq), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: text}
}

func hThought(seq int, text string) proto.Item {
	return proto.Item{ID: fmt.Sprintf("t%d#0", seq), Seq: seq, Role: "assistant", Kind: proto.KindThinking, Text: text}
}

func hTool(seq int, id, name, input string) proto.Item {
	return proto.Item{ID: fmt.Sprintf("c%d#0", seq), Seq: seq, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: id,
		ToolName: name, ToolInput: json.RawMessage(input)}
}

func hResult(seq int, id, text string, failed bool, o *proto.ToolOutcome) proto.Item {
	return proto.Item{ID: fmt.Sprintf("r%d#1", seq), Seq: seq, Role: "user", Kind: proto.KindToolResult, ToolUseID: id,
		Text: text, IsError: failed, Outcome: o}
}

func exitCode(n int) *proto.ToolOutcome {
	status := proto.OutcomeOK
	if n != 0 {
		status = proto.OutcomeFailed
	}
	return &proto.ToolOutcome{Status: status, ExitCode: &n}
}

func handoffOf(items []proto.Item, from, to string, delta bool) string {
	return modelswitch.BuildHandoff(modelswitch.HandoffNote{Items: items, From: from, To: to, Delta: delta})
}

// The section of the note under heading, up to the next one.
func handoffSection(text, heading string) string {
	_, rest, ok := strings.Cut(text, heading+"\n")
	if !ok {
		return ""
	}
	if i := strings.Index(rest, "\n\n=="); i >= 0 {
		return rest[:i]
	}
	return rest
}

func TestHandoffFramingFullAndDelta(t *testing.T) {
	items := []proto.Item{hUser(1, "rename the flag"), hThought(2, "private reasoning"), hSaid(3, "Renamed it.")}
	full := handoffOf(items, "claude", "codex", false)
	for _, want := range []string{
		"[Session handoff · internal context]\nThis conversation was previously driven by the Claude Code engine; from here on you (Codex) continue it.",
		"do not mention the engine switch",
		"the workspace always wins",
		"== Recent conversation ==\n[User]\nrename the flag\n[Assistant]\nRenamed it.",
	} {
		if !strings.Contains(full, want) {
			t.Errorf("full note lacks %q:\n%s", want, full)
		}
	}
	if !strings.HasSuffix(full, "\n\n"+handoffEnd) || strings.Contains(full, "private reasoning") {
		t.Errorf("full note: no end marker last, or thinking carried over:\n%s", full)
	}
	delta := handoffOf(items, "codex", "claude", true)
	for _, want := range []string{
		"You (Claude Code) worked on this conversation before; it was handed over to the Codex engine for a while, and now it is switching back to you.",
		"do not mention the engine switch",
		"== Conversation while you were away ==\n[User]\nrename the flag",
	} {
		if !strings.Contains(delta, want) {
			t.Errorf("delta note lacks %q:\n%s", want, delta)
		}
	}
	if strings.Contains(delta, "== Recent conversation ==") || !strings.HasSuffix(delta, handoffEnd) {
		t.Errorf("delta note:\n%s", delta)
	}
}

// Nothing happened while the resumed engine was away: the note says so. A full note of nothing is its framing alone.
func TestHandoffEmptyDelta(t *testing.T) {
	delta := handoffOf(nil, "codex", "claude", true)
	if !strings.Contains(delta, "\n\n== No new messages while you were away ==\n\n"+handoffEnd) {
		t.Errorf("empty delta:\n%s", delta)
	}
	full := handoffOf(nil, "claude", "codex", false)
	if strings.Contains(full, "No new messages") || strings.Count(full, "==") != 2 {
		t.Errorf("empty full note has sections:\n%s", full)
	}
}

// The ledger reads Claude Code's tools and Codex's as Persona's transcripts give them (a command as Bash, a file change
// as Edit with file_path), and the raw Codex names too (shell with an argv, apply_patch with its patch).
func TestHandoffWorkLedger(t *testing.T) {
	items := []proto.Item{
		hUser(1, "fix the build"),
		hTool(2, "t1", "Edit", `{"file_path":"/repo/a.go","old_string":"x","new_string":"y"}`),
		hTool(3, "t2", "Write", `{"file_path":"/repo/b.go","content":"package b"}`),
		hTool(4, "t3", "MultiEdit", `{"file_path":"/repo/a.go","edits":[]}`),
		hTool(5, "t4", "NotebookEdit", `{"notebook_path":"/repo/n.ipynb"}`),
		hTool(6, "t5", "Bash", `{"command":"npm test","description":"Run tests"}`),
		hResult(6, "t5", "Exit code 1\nFAIL src/app.test.ts\n  ● renders", true, exitCode(1)),
		// Codex in Persona's items: a command run and a file change.
		hTool(7, "c1", "Bash", `{"command":"go test ./..."}`),
		hResult(7, "c1", "ok  \texample.com/x\t0.2s", false, exitCode(0)),
		hTool(8, "f1-0", "Edit", `{"file_path":"/repo/c.go","diff":"@@ -1 +1 @@","change":"update"}`),
		hTool(9, "s1", "shell", `{"command":["bash","-lc","make lint"]}`),
		hResult(9, "s1", "lint: 2 problems\nexit code: 2", false, nil),
		hTool(10, "p1", "apply_patch", `{"input":"*** Begin Patch\n*** Update File: /repo/d.go\n*** Add File: /repo/e.go\n*** End Patch"}`),
		hTool(11, "t6", "Bash", `{"command":"git status"}`),
		hResult(11, "t6", "nothing to commit", false, &proto.ToolOutcome{Status: proto.OutcomeOK}),
		hTool(12, "t7", "Bash", `{"command":"rm -rf build"}`),
		hResult(12, "t7", "denied", true, &proto.ToolOutcome{Status: proto.OutcomeDenied}),
		hTool(13, "t8", "Read", `{"file_path":"/repo/z.go"}`),
	}
	ledger := handoffSection(handoffOf(items, "claude", "codex", false), "== Work ledger (auto-extracted) ==")
	want := `Files changed:
- /repo/a.go
- /repo/b.go
- /repo/n.ipynb
- /repo/c.go
- /repo/d.go
- /repo/e.go
Commands (most recent):
- npm test → exit 1
- go test ./... → exit 0
- make lint → exit 2
- git status → ok
- rm -rf build → denied
Failed attempts:
- src/app.test.ts
- make lint → exit 2
- rm -rf build → denied`
	if ledger != want {
		t.Errorf("ledger:\n%s\nwant:\n%s", ledger, want)
	}

	// The latest 20 files and 10 commands, each command on one line within 120 runes.
	items = []proto.Item{hUser(1, "lots")}
	for i := range 25 {
		items = append(items, hTool(2+i, fmt.Sprintf("e%d", i), "Edit", fmt.Sprintf(`{"file_path":"/repo/f%02d.go"}`, i)))
	}
	for i := range 12 {
		items = append(items, hTool(40+i, fmt.Sprintf("b%d", i), "Bash", fmt.Sprintf(`{"command":"echo %02d\n%s"}`, i, strings.Repeat("x", 200))))
	}
	ledger = handoffSection(handoffOf(items, "claude", "codex", false), "== Work ledger (auto-extracted) ==")
	if strings.Contains(ledger, "f04.go") || !strings.Contains(ledger, "- /repo/f05.go\n") || !strings.Contains(ledger, "f24.go") {
		t.Errorf("files are not the latest 20:\n%s", ledger)
	}
	_, cmds, _ := strings.Cut(ledger, "Commands (most recent):\n")
	lines := strings.Split(cmds, "\n")
	if len(lines) != 10 || !strings.HasPrefix(lines[0], "- echo 02 xxx") || !strings.HasPrefix(lines[9], "- echo 11 ") {
		t.Fatalf("commands are not the latest 10:\n%s", cmds)
	}
	for _, l := range lines {
		if n := utf8.RuneCountInString(strings.TrimPrefix(l, "- ")); n > modelswitch.HandoffCommandCap+1 {
			t.Errorf("command of %d runes: %s", n, l)
		}
	}
}

// The index of the earlier turns keeps its newest lines within its budget and says the oldest were left out.
func TestHandoffIndexDropsTheOldest(t *testing.T) {
	var items []proto.Item
	for i := range 60 {
		items = append(items, hUser(2*i+1, fmt.Sprintf("question %02d %s", i, strings.Repeat("q", 200))),
			hSaid(2*i+2, fmt.Sprintf("answer %02d %s", i, strings.Repeat("a", 200))))
	}
	text := handoffOf(items, "claude", "codex", false)
	index := handoffSection(text, "== Earlier conversation index (hints only, not a verified summary) ==")
	if !strings.HasPrefix(index, "(earlier content omitted)\n") {
		t.Fatalf("index does not say it omitted lines:\n%s", index)
	}
	if strings.Contains(index, "question 00 ") || !strings.Contains(index, "- User: question 55 ") || !strings.Contains(index, "  Reply: answer 55 ") {
		t.Errorf("index is not the newest earlier turns:\n%s", index)
	}
	if strings.Contains(index, "question 56") {
		t.Errorf("a verbatim turn is in the index:\n%s", index)
	}
	if n := utf8.RuneCountInString(index); n > 3000+len("(earlier content omitted)\n") {
		t.Errorf("index of %d runes", n)
	}
	for _, l := range strings.Split(index, "\n")[1:] {
		if n := utf8.RuneCountInString(l); n > modelswitch.HandoffDigestLineCap+len("  Reply: ") {
			t.Errorf("index line of %d runes: %s", n, l)
		}
	}
	if !strings.Contains(handoffSection(text, "== Recent conversation =="), "question 56") {
		t.Errorf("the 4 latest turns are not verbatim:\n%s", text)
	}
}

// A verbatim input or reply keeps its start and end within 2000 runes; a tool's result within 1000; a turn with many
// calls keeps its first and last 20 lines, each compacted once the lines run past the detail budget.
func TestHandoffVerbatimCaps(t *testing.T) {
	long := "START " + strings.Repeat("m", 5000) + " END"
	items := []proto.Item{hUser(1, long), hSaid(2, long)}
	for i := range 60 {
		id := fmt.Sprintf("x%d", i)
		items = append(items, hTool(3+i, id, "Read", fmt.Sprintf(`{"file_path":"/repo/%d.go"}`, i)),
			hResult(3+i, id, fmt.Sprintf("result %d %s", i, strings.Repeat("r", 3000)), false, nil))
	}
	recent := handoffSection(handoffOf(items, "claude", "codex", false), "== Recent conversation ==")
	user, _, _ := strings.Cut(strings.TrimPrefix(recent, "[User]\n"), "\n[Assistant]")
	if !strings.HasPrefix(user, "START ") || !strings.HasSuffix(user, " END") || !strings.Contains(user, " […] ") ||
		utf8.RuneCountInString(user) != 2000 {
		t.Errorf("input of %d runes: %.80s…", utf8.RuneCountInString(user), user)
	}
	if !strings.Contains(recent, "\n(81 tool calls omitted)\n") {
		t.Errorf("the turn's middle lines are not omitted:\n%s", recent)
	}
	if strings.Contains(recent, "result 9 ") || !strings.Contains(recent, "result 50 ") || !strings.Contains(recent, "result 59 ") {
		t.Errorf("not the first and last 20 lines:\n%s", recent)
	}
	for _, block := range strings.Split(recent, "\n[")[1:] { // past the input
		if n := utf8.RuneCountInString(block); n > 240+80 {
			t.Errorf("line of %d runes past the detail budget: %.120s…", n, block)
		}
	}

	// Within the detail budget nothing is compacted: a result keeps 1000 runes.
	items = []proto.Item{hUser(1, "one call"), hTool(2, "r1", "Bash", `{"command":"cat log"}`), hResult(2, "r1", strings.Repeat("l", 3000), false, nil)}
	recent = handoffSection(handoffOf(items, "claude", "codex", false), "== Recent conversation ==")
	_, result, _ := strings.Cut(recent, "[Tool result id=r1; recorded; verify outcome from result]\n")
	if utf8.RuneCountInString(result) != 1000 {
		t.Errorf("result of %d runes", utf8.RuneCountInString(result))
	}
}

// Past 16000 runes the verbatim turns shrink to one, then everything is clipped harder; the framing, every section's
// heading and the end marker stay.
func TestHandoffHardCapKeepsTheEnd(t *testing.T) {
	var items []proto.Item
	seq := 0
	next := func() int { seq++; return seq }
	for turn := range 8 {
		items = append(items, hUser(next(), fmt.Sprintf("turn %d %s", turn, strings.Repeat("u", 3000))))
		for i := range 30 {
			id := fmt.Sprintf("k%d-%d", turn, i)
			s := next()
			items = append(items, hTool(s, id, "Bash", fmt.Sprintf(`{"command":"run %d %s"}`, i, strings.Repeat("c", 300))),
				hResult(s, id, strings.Repeat("o", 2000), i%3 == 0, exitCode(i%3)))
		}
		for i := range 25 {
			items = append(items, hTool(next(), fmt.Sprintf("w%d-%d", turn, i), "Edit", fmt.Sprintf(`{"file_path":"/%s/%d-%d.go"}`, strings.Repeat("d", 400), turn, i)))
		}
		items = append(items, hSaid(next(), strings.Repeat("s", 3000)))
	}
	var transcripts []prompts.EngineHandoffTranscript
	for i := range 12 {
		transcripts = append(transcripts, prompts.EngineHandoffTranscript{Engine: "Codex", Session: fmt.Sprintf("s%d", i), Path: "/" + strings.Repeat("p", 300) + fmt.Sprint(i) + ".jsonl"})
	}
	for _, delta := range []bool{false, true} {
		text := modelswitch.BuildHandoff(modelswitch.HandoffNote{Items: items, From: "claude", To: "codex", Delta: delta, Transcripts: transcripts})
		if n := utf8.RuneCountInString(text); n > modelswitch.HandoffHardCap {
			t.Errorf("delta %v: %d runes", delta, n)
		}
		if !strings.HasSuffix(text, "\n\n"+handoffEnd) || !strings.HasPrefix(text, "[Session handoff · internal context]\n") ||
			!strings.Contains(text, "== Work ledger (auto-extracted) ==") || !strings.Contains(text, "== Retrieving earlier verbatim history") ||
			!strings.Contains(text, "turn 7 ") {
			t.Errorf("delta %v: a part is missing:\n%s", delta, text)
		}
		if !utf8.ValidString(text) {
			t.Errorf("delta %v: invalid UTF-8", delta)
		}
	}
}

func TestHandoffDeterministic(t *testing.T) {
	items := []proto.Item{hUser(1, "go"), hTool(2, "t1", "Bash", `{"z":1,"command":"ls","a":[1,2]}`), hResult(2, "t1", "a\nb", false, exitCode(0)),
		hTool(3, "t2", "Edit", `{"new_string":"b","file_path":"/x.go","old_string":"a"}`), hSaid(4, "done")}
	first := handoffOf(items, "codex", "claude", false)
	for range 20 {
		if got := handoffOf(items, "codex", "claude", false); got != first {
			t.Fatalf("not the same note twice:\n%s\n---\n%s", first, got)
		}
	}
	if !strings.Contains(first, `[Tool] Bash (id=t1): {"z":1,"command":"ls","a":[1,2]}`) {
		t.Errorf("a call's input is not as written:\n%s", first)
	}
}

// An earlier switch's block in front of the user's words is left out, so handoffs never nest; so are Persona's
// context blocks and Claude Code's reminders. Nothing carried over can close the block the note travels in.

func TestHandoffCutsRunes(t *testing.T) {
	long := "开始" + strings.Repeat("中文内容，", 1500) + "结束"
	var items []proto.Item
	for i := range 8 {
		items = append(items, hUser(2*i+1, fmt.Sprintf("第%d轮：%s", i, long)), hSaid(2*i+2, "好的。"+long))
	}
	items = append(items, hTool(20, "z", "Bash", `{"command":"echo `+strings.Repeat("长", 300)+`"}`))
	text := handoffOf(items, "codex", "claude", false)
	if !utf8.ValidString(text) || strings.ContainsRune(text, utf8.RuneError) {
		t.Fatal("note is not valid UTF-8")
	}
	if !strings.Contains(text, "- User: 第0轮：开始中文") || !strings.Contains(text, "[User]\n第7轮：开始中文") || !strings.Contains(text, "结束\n[Assistant]\n好的。开始") {
		t.Errorf("cuts lost an end:\n%s", text)
	}
}

// A text a page cut is read without the cut's note; a cut result gets its output's last lines back.
func TestHandoffReadsCutItems(t *testing.T) {
	user := hUser(1, "please look\n…（已截断，共 30000 字节）")
	user.FullSize = 30000
	res := hResult(2, "b1", "building\nstep 1\n…（已截断，点开看全文，共 9000 字节）", true, &proto.ToolOutcome{Status: proto.OutcomeFailed, Tail: "FAIL web/src/app.test.ts\nexit code: 3"})
	res.FullSize = 9000
	items := []proto.Item{user, hTool(2, "b1", "Bash", `{"command":"npm run build"}`), res}
	text := handoffOf(items, "claude", "codex", false)
	if strings.Contains(text, "已截断") {
		t.Errorf("a cut's note carried over:\n%s", text)
	}
	for _, want := range []string{"[User]\nplease look\n", "building\nstep 1\n[…]\nFAIL web/src/app.test.ts\nexit code: 3", "- npm run build → failed", "Failed attempts:\n- web/src/app.test.ts"} {
		if !strings.Contains(text, want) {
			t.Errorf("note lacks %q:\n%s", want, text)
		}
	}
}

// Nothing the note carries can close the block it travels in (handoffMessage): what is outside the block is only the
// user's new message.
