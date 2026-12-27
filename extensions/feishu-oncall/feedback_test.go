package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

func TestFeedbackCardMarkdownLimitsAndButtons(t *testing.T) {
	for _, marker := range []string{"```", "~~~~"} {
		for _, md := range []string{
			marker + "go\n" + strings.Repeat("甲", lightReplyMaxLen),
			marker + "\n" + strings.Repeat("乙", lightReplyMaxLen-len(marker)-2),
			strings.Repeat("丙", lightReplyMaxLen-len(marker)-1) + "\n" + marker,
			"| 甲甲甲 | 乙乙乙 | 丙丙丙 | 丁丁丁 | 戊戊戊 | 己己己 |\n|---|---|---|---|---|---|\n" +
				strings.Repeat("|1|2|3|4|5|6|\n", 28) + "\n" + marker + "\n" + strings.Repeat("丁", 3900) + "\n" + marker,
		} {
			got := guardCardMarkdown(md)
			if got == "" || utf8.RuneCountInString(got) > lightReplyMaxLen ||
				strings.Count(got, marker)%2 != 0 || guardCardMarkdown(got) != got {
				t.Fatalf("unsafe or unstable clipped card, marker=%q end=%q", marker, got[max(0, len(got)-40):])
			}
		}
	}

	body := "<ONCALL_META>{}</ONCALL_META><at user_id=\"all\">群</at>\n```go\n" + strings.Repeat("诊", 5100)
	card := buildDiagnosisCard(oncallCase{ID: "case_demo"}, body, 8200, "run_demo")
	raw, err := json.Marshal(card)
	if err != nil || strings.Count(string(raw), `"run_id":"run_demo"`) != 3 ||
		strings.Contains(string(raw), "ONCALL_META") || strings.Contains(string(raw), "user_id") {
		t.Fatalf("unsafe or unbound buttons: %v", err)
	}
	elements := card["body"].(map[string]any)["elements"].([]map[string]any)
	text := elements[0]["content"].(string)
	if !strings.HasPrefix(text, "```go") || !strings.HasSuffix(text, "\n```") || utf8.RuneCountInString(text) != lightReplyMaxLen {
		t.Fatal("a fenced block was split across two independent Markdown elements")
	}
}

func TestFeedbackCallbackScopeReplayAndParallelVotes(t *testing.T) {
	ctx := context.Background()
	cfg := defaultExtConfig()
	cfg.DataDir, cfg.GroupMessagesOnly = t.TempDir(), true
	dbPath := filepath.Join(cfg.DataDir, "oncall.db")
	store, err := openOncallStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { store.Close() }()
	const chat = "oc_feedback"
	if err := store.RecordChatType(chat, "group"); err != nil {
		t.Fatal(err)
	}
	c, err := store.CreateCase(createCaseInput{ChatID: chat, ThreadID: "omt_demo", Title: "诊断反馈"})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var patches []string
	var prompts int
	api := func(_ context.Context, method, path string, _ map[string]string, data map[string]any) (map[string]any, error) {
		if method == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/") {
			return fixtureMessage(path, chat, "omt_demo"), nil
		}

		mu.Lock()
		defer mu.Unlock()
		switch method {
		case "PATCH":
			patches = append(patches, fmt.Sprint(data["content"]))
		case "POST":
			prompts++
			if !strings.HasSuffix(path, "/om_second/reply") || data["reply_in_thread"] != true {
				t.Errorf("unexpected correction prompt target: %s", path)
			}
		default:
			t.Errorf("unexpected API: %s %s", method, path)
		}
		return map[string]any{"message_id": "om_prompt"}, nil
	}
	bot := newFeishuBot(store, cfg, nil)
	bot.customLarkAPI = api
	defer func() { bot.Stop() }()
	makeRun := func(message string) string {
		t.Helper()
		run, err := store.CreateRun(createRunInput{CaseID: c.ID, TriggerMessageID: "om_trigger"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.CreatePersonaJob(createPersonaJobInput{CaseID: c.ID, CaseSeq: c.Seq, RunID: run.ID,
			ChatID: chat, ThreadID: c.ThreadID, TriggerText: "异常排查", ProgressMessageID: message}); err != nil {
			t.Fatal(err)
		}
		return run.ID
	}
	complete := func(run, message string) {
		t.Helper()
		comp, err := bot.CompletePersonaInvestigation(ctx, c.ID, completeInvestigationInput{
			RunID: run, DurationMs: 8400,
			ReplyMarkdown: "### 核心结论\n仅供测试的排查结果\n### 详细证据\n" + strings.Repeat("逐项核对", 22) + message,
		})
		if err != nil || comp.MessageID != message {
			t.Fatalf("missing final card: %v %+v", err, comp)
		}
	}
	fire := func(event, action, caseID, chatID, msg, runID string) error {
		value := map[string]any{"action": action, "case_id": caseID}
		if runID != "" {
			value["run_id"] = runID
		}
		return bot.HandleCardActionEvent(ctx, map[string]any{
			"header": map[string]any{"event_id": event},
			"event": map[string]any{
				"action":  map[string]any{"value": value},
				"context": map[string]any{"open_message_id": msg, "open_chat_id": chatID},
			},
		})
	}
	first := makeRun("om_first")
	complete(first, "om_first")
	second := makeRun("om_second")
	if err := fire("running", "close_case", c.ID, chat, "om_first", first); err != nil {
		t.Fatal(err)
	}
	if current, err := store.GetCase(c.ID); err != nil || current.Status == "closed" || len(patches) != 1 {
		t.Fatalf("old card modified an active follow-up: %v %+v", err, current)
	}
	complete(second, "om_second")
	// The delivery body may include an extra suggestion absent from run output.
	if _, err := store.db.Exec("UPDATE oncall_deliveries SET body=body||?,status='pending' WHERE run_id=?", "\n协同建议原文", second); err != nil {
		t.Fatal(err)
	}
	if err := fire("down", "feedback_down", c.ID, chat, "om_second", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec("UPDATE oncall_deliveries SET status='sent' WHERE run_id=?", second); err != nil {
		t.Fatal(err)
	}
	for _, scope := range [][4]string{
		{c.ID, chat, "om_first", first}, {c.ID, chat, "om_first", ""},
		{c.ID, chat, "om_first", second}, {c.ID, chat, "om_second", first},
		{c.ID, "oc_other", "om_second", second}, {c.ID, "", "om_second", second},
		{c.ID, chat, "", second}, {"case_other", chat, "om_second", second},
	} {
		if err := fire("down", "feedback_down", scope[0], scope[1], scope[2], scope[3]); err != nil {
			t.Fatal(err)
		}
	}
	if len(patches) != 2 || prompts != 0 {
		t.Fatal("stale or unrelated button changed the chat")
	}
	if err := fire("down", "feedback_down", c.ID, chat, "om_second", second); err != nil {
		t.Fatal(err)
	}
	if prompts != 1 || len(patches) != 3 {
		t.Fatal("valid event rejected or poisoned by an invalid callback")
	}
	bot.Stop()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := openOncallStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	store = reopened
	bot = newFeishuBot(store, cfg, nil)
	bot.customLarkAPI = api
	if err := fire("down", "feedback_down", c.ID, chat, "om_second", second); err != nil {
		t.Fatal(err)
	}

	const votes = 12
	var wg sync.WaitGroup
	for i := range 2 * votes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fire(fmt.Sprintf("up_%d", i%votes), "feedback_up", c.ID, chat, "om_second", second); err != nil {
				t.Errorf("concurrent callback: %v", err)
			}
		}()
	}
	wg.Wait()
	current, err := store.GetCase(c.ID)
	if err != nil || current.FeedbackUp != votes || current.FeedbackDown != 1 || current.Status != "verified" ||
		len(patches) != votes+3 || prompts != 1 {
		t.Fatalf("lost or duplicated vote: %v %+v patches=%d prompts=%d", err, current, len(patches), prompts)
	}
	last := patches[len(patches)-1]
	for _, token := range []string{"om_second", "耗时 8s", "collapsible_panel", "准确 (12)", "协同建议原文", second} {
		if !strings.Contains(last, token) {
			t.Errorf("missing original detail or updated counter: %q", token)
		}
	}

	// Simulate a pre-upgrade card. Without a receipt, the persisted job and
	// message must agree; an unrelated message in the same case is insufficient.
	if _, err := store.db.Exec("DELETE FROM oncall_deliveries WHERE run_id=?", second); err != nil {
		t.Fatal(err)
	}
	for i, msg := range []string{"om_other", "om_second", "om_second"} {
		if _, err := store.db.Exec("UPDATE persona_jobs SET progress_message_id=? WHERE run_id=?", msg, second); err != nil {
			t.Fatal(err)
		}
		if err := fire("", "close_case", c.ID, chat, "om_second", ""); err != nil {
			t.Fatal(err)
		}
		current, err := store.GetCase(c.ID)
		if err != nil || (current.Status == "closed") != (i > 0) || len(patches) != votes+3+min(i, 1) {
			t.Fatalf("legacy callback %d: %v %+v patches=%d", i, err, current, len(patches))
		}
	}
	if body := patches[len(patches)-1]; !strings.Contains(body, "耗时 8s") || !strings.Contains(body, "om_second") {
		t.Fatal("legacy card lost run output")
	}
}
