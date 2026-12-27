package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBusinessSkillRouting(t *testing.T) {
	cfg := defaultExtConfig()
	cfg.BusinessSkills = "demo-search, demo-storage,../bad,cmd shell"
	cfg.KnowledgeRepoDir = "/work/demo"
	job := buildOncallJobAssistantEvent(oncallPersonaJob{TriggerText: "缓存未命中"}, cfg)
	mention := buildMentionAssistantEvent(cfg, archiveMessage{}, mentionDryRunResult{})
	for _, body := range []string{job.Body, mention.Body} {
		if !strings.Contains(body, "demo-search、demo-storage") || strings.Contains(body, "../bad") || strings.Contains(body, "cmd shell") {
			t.Fatal(body)
		}
	}
	if !strings.Contains(job.ActionHint, cfg.KnowledgeRepoDir) {
		t.Fatal(job.ActionHint)
	}
	if defaultExtConfig().skillHint() != "" {
		t.Fatal("unexpected default business skill")
	}
}

func TestBusinessEvidenceInCaseAndReport(t *testing.T) {
	cfg := defaultExtConfig()
	cfg.DataDir = t.TempDir()
	store, err := openOncallStore(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	bot := newFeishuBot(store, cfg, &fakeEventSender{})
	bot.customLarkAPI = func(_ context.Context, _, _ string, _ map[string]string, data map[string]any) (map[string]any, error) {
		if strings.Contains(fmt.Sprint(data), "ONCALL_META") {
			t.Fatal("private metadata in public card")
		}
		return map[string]any{"message_id": "om_card"}, nil
	}
	c, err := store.CreateCase(createCaseInput{Title: "缓存未命中", ChatID: "oc_demo"})
	if err != nil {
		t.Fatal(err)
	}
	complete := func(reply string) *oncallCase {
		t.Helper()
		r, err := store.CreateRun(createRunInput{CaseID: c.ID})
		if err != nil {
			t.Fatal(err)
		}
		_, err = bot.CompletePersonaInvestigation(context.Background(), c.ID, completeInvestigationInput{RunID: r.ID, ReplyMarkdown: reply})
		if err != nil {
			t.Fatal(err)
		}
		row, err := store.GetCaseByRef(c.ID)
		if err != nil || row == nil {
			t.Fatal(err)
		}
		return row
	}
	first := complete("已收到，目前尚未确认根因。")
	if first.RootCause != "" {
		t.Fatal("summary was recorded as a finding")
	}
	next := complete(`检查完成。
<ONCALL_META>{"business_ids":["request_id=demo","task_id=example","task_id=example"],"root_cause":"未启用缓存"}</ONCALL_META>`)
	if strings.Join(next.BusinessIDs, ",") != "request_id=demo,task_id=example" || next.RootCause != "未启用缓存" {
		t.Fatalf("%+v", next)
	}
	md, err := os.ReadFile(filepath.Join(cfg.CasesDir(), c.ID+".md"))
	if err != nil || !strings.Contains(string(md), "request_id=demo") || strings.Contains(string(md), "缓存 Oncall") {
		t.Fatalf("unexpected case report: %q %v", md, err)
	}
}
