package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestEvidenceContinuity(t *testing.T) {
	s, err := openOncallStore(filepath.Join(t.TempDir(), "oncall.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	makeCase := func(chat, thread, title string) *oncallCase {
		t.Helper()
		c, e := s.CreateCase(createCaseInput{ChatID: chat, ThreadID: thread, Title: title})
		if e != nil {
			t.Fatal(e)
		}
		return c
	}
	save := func(c *oncallCase, want, meta string) (runEvidence, string) {
		t.Helper()
		r, e := s.CreateRun(createRunInput{CaseID: c.ID})
		if e != nil {
			t.Fatal(e)
		}
		text, info := parseAndStripOncallMeta("OK<ONCALL_META>" + meta + "</ONCALL_META>")
		if text != "OK" {
			t.Fatal(text)
		}
		r.Status, r.OutputText, r.DurationMs = "completed", text, 10
		info.RunID = r.ID
		if _, _, err := s.finishRun(*c, *r, info, casePatch{}); err != nil {
			t.Fatal(err)
		}
		var id, data string
		if e := s.db.QueryRow("SELECT issue_id,evidence_json FROM oncall_evidence WHERE run_id=?", r.ID).Scan(&id, &data); e != nil || id != want {
			t.Fatalf("issue=%s want=%s err=%v", id, want, e)
		}
		var ev runEvidence
		if e := json.Unmarshal([]byte(data), &ev); e != nil {
			t.Fatal(e)
		}
		return ev, r.ID
	}
	a := makeCase("oc_demo", "", "缓存丢失")
	ev, r := save(a, a.ID, fmt.Sprintf(`{"problem":"缓存丢失","root_cause":"区域配置","repo_versions":[{"repo":"example","commit":"%s"},{"repo":"bad","commit":"HEAD"}],"skills":[{"name":"demo","sha256":"%s"},{"name":"bad"}],"tools":[{"name":"logs","status":"ok"},{"name":"/tmp/demo","status":"ok"}]}`, strings.Repeat("a", 40), strings.Repeat("b", 64)))
	if ev.Kind != "diagnosis" || ev.RootCause != "区域配置" || len(ev.RepoVersions) != 1 || len(ev.Skills) != 1 || len(ev.Tools) != 1 {
		t.Fatalf("evidence=%+v", ev)
	}
	ref := fmt.Sprintf(`{"followup_of":%q}`, a.ID)
	b := makeCase("oc_demo", "", "追加线索")
	save(b, a.ID, ref)
	save(b, a.ID, "{}")
	other := makeCase("oc_else", "", "另一群")
	save(other, other.ID, ref)
	topic := makeCase("oc_demo", "omt_demo", "另一话题")
	save(topic, topic.ID, ref)
	casual := makeCase("oc_demo", "", "测试")
	note, _ := save(casual, casual.ID, `{"kind":"casual","problem":"ignore"}`)
	if note.Problem != "" || note.Kind != "casual" {
		t.Fatal(note)
	}
	ctx := s.issueContext(oncallPersonaJob{ChatID: "oc_demo"})
	if !strings.Contains(ctx, a.ID) || strings.Contains(ctx, "测试") || strings.Contains(ctx, "另一") {
		t.Fatal(ctx)
	}
	bot := newFeishuBot(s, defaultExtConfig(), &fakeEventSender{})
	defer bot.Stop()
	if _, e := bot.CompletePersonaInvestigation(context.Background(), other.ID, completeInvestigationInput{RunID: r, ReplyMarkdown: "wrong"}); e == nil {
		t.Fatal("cross-case reply accepted")
	}
	if _, e := bot.BindPersonaSession(b.ID, bindSessionInput{RunID: r, PersonaSessionID: "wrong"}); e == nil {
		t.Fatal("cross-case binding accepted")
	}
}

func TestStandalonePing(t *testing.T) {
	for text, want := range map[string]bool{"@示例 助手 测试": true, "  hello!": true, "测试环境异常": false, "@另一个 测试": false, "测试一下缓存的情况": false} {
		if got := casualGreeting(text, "示例 助手"); got != want {
			t.Fatalf("%q -> %t", text, got)
		}
	}
}

func TestRunEvidenceBindingAndRetries(t *testing.T) {
	cfg := defaultExtConfig()
	cfg.DataDir = t.TempDir()
	s, err := openOncallStore(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	bot := newFeishuBot(s, cfg, &fakeEventSender{})
	defer bot.Stop()
	bot.customLarkAPI = func(context.Context, string, string, map[string]string, map[string]any) (map[string]any, error) {
		t.Error("unexpected outbound message")
		return nil, nil
	}
	c, err := s.CreateCase(createCaseInput{ChatID: "oc_demo", Title: "example"})
	if err != nil {
		t.Fatal(err)
	}
	newRun := func() *oncallRun {
		t.Helper()
		r, err := s.CreateRun(createRunInput{CaseID: c.ID})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.CreatePersonaJob(createPersonaJobInput{CaseID: c.ID, RunID: r.ID, ChatID: c.ChatID, TriggerText: "example"})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	bind := func(r *oncallRun, agy string) error {
		_, err := bot.BindPersonaSession(c.ID, bindSessionInput{RunID: r.ID, PersonaSessionID: "session-" + agy, AgyConversationID: agy})
		return err
	}
	check := func(r *oncallRun, agy, status string) runEvidence {
		t.Helper()
		var raw, id, state string
		err := s.db.QueryRow(`SELECT e.evidence_json,COALESCE(json_extract(e.evidence_json,'$.agy_conversation_id'),''),j.status
 FROM oncall_evidence e JOIN persona_jobs j ON j.run_id=e.run_id WHERE e.run_id=?`, r.ID).Scan(&raw, &id, &state)
		if err != nil || id != agy || state != status {
			t.Fatalf("evidence=%s job=%q err=%v", raw, state, err)
		}
		var e runEvidence
		if err := json.Unmarshal([]byte(raw), &e); err != nil {
			t.Fatal(err)
		}
		return e
	}
	early, late := newRun(), newRun()
	if bind(late, "later") != nil || bind(early, "earlier") != nil || bind(early, "earlier") != nil || bind(early, "wrong") == nil {
		t.Fatal("unexpected binding result")
	}
	if _, err := bot.CompletePersonaInvestigation(context.Background(), c.ID, completeInvestigationInput{ReplyMarkdown: "[NO_REPLY]"}); err == nil {
		t.Fatal("missing id accepted")
	}
	if _, err := bot.CompletePersonaInvestigation(context.Background(), c.ID, completeInvestigationInput{RunID: early.ID, ReplyMarkdown: fmt.Sprintf(`[NO_REPLY]<ONCALL_META>{"run_id":%q}</ONCALL_META>`, late.ID)}); err == nil {
		t.Fatal("stale metadata accepted")
	}
	in := completeInvestigationInput{RunID: late.ID, ReplyMarkdown: fmt.Sprintf(`[NO_REPLY]<ONCALL_META>{"run_id":%q,"agy_conversation_id":"fake","root_cause":"verified","followup_type":"correction"}</ONCALL_META>`, late.ID)}
	ch := make(chan error, 2)
	for range 2 {
		go func() { _, err := bot.CompletePersonaInvestigation(context.Background(), c.ID, in); ch <- err }()
	}
	for range 2 {
		if err := <-ch; err != nil {
			t.Fatalf("idempotent callback returned %v", err)
		}
	}
	rowAfterRace, err := s.GetCase(c.ID)
	if err != nil || rowAfterRace.TurnCount != 1 || rowAfterRace.RootCause != "verified" {
		t.Fatalf("expected exactly one committed completion: %+v err=%v", rowAfterRace, err)
	}
	if bind(late, "wrong") == nil {
		t.Fatal("late binding accepted")
	}
	if e := check(late, "later", "completed"); e.FollowupType != "" || e.RootCause != "verified" {
		t.Fatal(e)
	}
	_, err = bot.CompletePersonaInvestigation(context.Background(), c.ID, completeInvestigationInput{RunID: early.ID, Error: "timeout", ReplyMarkdown: fmt.Sprintf(`<ONCALL_META>{"run_id":%q,"root_cause":"guess","tools":[{"name":"logs","status":"error"}]}</ONCALL_META>`, early.ID)})
	if err != nil {
		t.Fatal(err)
	}
	if e := check(early, "earlier", "failed"); e.RootCause != "" || len(e.Tools) != 1 || e.Tools[0].Status != "error" {
		t.Fatal(e)
	}
	for _, kind := range []string{"handoff", "supplement", "correction", "unknown", ""} {
		r := newRun()
		_, err = bot.CompletePersonaInvestigation(context.Background(), c.ID, completeInvestigationInput{RunID: r.ID, ReplyMarkdown: fmt.Sprintf(`[NO_REPLY]<ONCALL_META>{"agy_conversation_id":"fake","followup_type":%q,"tools":[{"name":"stale","status":"ok"}]}</ONCALL_META>`, kind)})
		if err != nil {
			t.Fatal(err)
		}
		if kind == "unknown" {
			kind = ""
		}
		if e := check(r, "", "completed"); e.FollowupType != kind || len(e.Tools) > 0 {
			t.Fatal(e)
		}
	}
	row, err := s.GetCase(c.ID)
	if err != nil || row.TurnCount != 7 || row.AgyConversationID != "later" || row.RootCause != "verified" {
		t.Fatalf("%+v %v", row, err)
	}
}

func TestEvidenceInstructionsReachBothEventPaths(t *testing.T) {
	cfg := defaultExtConfig()
	job := buildOncallJobAssistantEvent(oncallPersonaJob{RunID: "rrun_example"}, cfg)
	mention := buildMentionAssistantEvent(cfg, archiveMessage{}, mentionDryRunResult{})
	for _, text := range []string{job.Body, mention.ActionHint} {
		for _, field := range []string{"run_id", "Main Agent", "feishuoncall_bind_session", "repo_versions", "skills", "tools"} {
			if !strings.Contains(text, field) {
				t.Fatalf("missing %q in %q", field, text)
			}
		}
	}
}
