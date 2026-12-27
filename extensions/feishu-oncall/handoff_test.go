package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

func sampleDomainOwnersDoc() domainOwnersDoc {
	return domainOwnersDoc{
		Version: 1,
		Domains: []domainOwnerGroup{
			{
				ID:       "demo-downstream",
				Name:     "示例下游服务",
				Services: []string{"demo.downstream.svc"},
				Owners: []domainOwnerEntry{
					{Name: "甲乙", Email: "alice@example.com"},
					{Name: "丙丁", Email: "bob@example.com"},
				},
			},
			{
				ID:       "demo-portal",
				Name:     "示例管理后台",
				Services: []string{"demo.portal.svc"},
				Owners: []domainOwnerEntry{
					{Name: "戊己", Email: "carol@example.com"},
					{Name: "庚辛", Email: ""},
					{Name: "壬癸", Email: ""},
					{Name: "子丑", Email: ""},
				},
			},
		},
	}
}

func TestParseOncallMetaHandoffFields(t *testing.T) {
	raw := "结论如下。\n<ONCALL_META>{\"title\":\"下游限流拦截\",\"severity\":\"P1\",\"service\":\"demo.origin.svc\",\"business_ids\":[\"biz_id=demo_1\"],\"handoff_service\":\"demo.downstream.svc\",\"handoff_targets\":[\"甲乙\",\"bob@example.com\"],\"handoff_reason\":\"下游标签缺失触发限流\"}</ONCALL_META>"
	clean, meta := parseAndStripOncallMeta(raw)
	if strings.Contains(clean, "ONCALL_META") {
		t.Fatalf("expected meta stripped, got %q", clean)
	}
	if meta.HandoffService != "demo.downstream.svc" {
		t.Fatalf("unexpected handoff_service: %q", meta.HandoffService)
	}
	if len(meta.BusinessIDs) != 1 || meta.BusinessIDs[0] != "biz_id=demo_1" {
		t.Fatalf("unexpected business_ids: %+v", meta.BusinessIDs)
	}
	if len(meta.HandoffTargets) != 2 || meta.HandoffTargets[0] != "甲乙" || meta.HandoffTargets[1] != "bob@example.com" {
		t.Fatalf("unexpected handoff_targets: %+v", meta.HandoffTargets)
	}
	if !strings.Contains(meta.HandoffReason, "下游标签缺失") {
		t.Fatalf("unexpected handoff_reason: %q", meta.HandoffReason)
	}
}

func TestLoadDomainOwnersEnvAndDataDirAndSymlinkSkip(t *testing.T) {
	t.Run("env_overrides_data_dir", func(t *testing.T) {
		dataDir := t.TempDir()
		envDir := t.TempDir()
		writeTestDomainOwners(t, dataDir)

		envDoc := domainOwnersDoc{
			Version: 1,
			Domains: []domainOwnerGroup{{
				ID:       "env-domain",
				Name:     "环境变量域",
				Services: []string{"env.only.svc"},
				Owners:   []domainOwnerEntry{{Name: "乙丙", Email: "envuser@example.com"}},
			}},
		}
		raw, err := json.Marshal(envDoc)
		if err != nil {
			t.Fatal(err)
		}
		envPath := filepath.Join(envDir, "custom-owners.local.json")
		if err := os.WriteFile(envPath, raw, 0600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("FEISHU_ONCALL_DOMAIN_OWNERS_PATH", envPath)

		got := loadDomainOwners(dataDir)
		if len(got.Domains) != 1 || got.Domains[0].ID != "env-domain" {
			t.Fatalf("expected env domain owners to take precedence, got %+v", got)
		}
	})

	t.Run("data_dir_default_and_symlink_ignored", func(t *testing.T) {
		dataDir := t.TempDir()
		targetDir := t.TempDir()
		t.Setenv("FEISHU_ONCALL_DOMAIN_OWNERS_PATH", "")

		writeTestDomainOwners(t, targetDir)
		linkPath := filepath.Join(dataDir, domainOwnersFilename)
		if err := os.Symlink(filepath.Join(targetDir, domainOwnersFilename), linkPath); err != nil {
			t.Fatal(err)
		}
		got := loadDomainOwners(dataDir)
		if len(got.Domains) != 0 {
			t.Fatalf("expected symlinked domain owners to be ignored, got %+v", got)
		}
		_ = os.Remove(linkPath)

		writeTestDomainOwners(t, dataDir)
		got = loadDomainOwners(dataDir)
		if len(got.Domains) != 2 {
			t.Fatalf("expected 2 domains from data dir, got %+v", got)
		}
	})
}

func TestResolveHandoffMentionsRules(t *testing.T) {
	owners := sampleDomainOwnersDoc()
	members := []chatMember{
		{OpenID: "ou_demo_bot", Name: "诊断助手", IsAgent: true},
		{OpenID: "ou_demo_trigger", Name: "触发人", IsAgent: false},
		{OpenID: "ou_demo_alice", Name: "甲乙", IsAgent: false},
		{OpenID: "ou_demo_bob", Name: "丙丁", IsAgent: false},
		{OpenID: "ou_demo_dup_1", Name: "重名同事", IsAgent: false},
		{OpenID: "ou_demo_dup_2", Name: "重名同事", IsAgent: false},
		{OpenID: "ou_demo_agent_same", Name: "戊己", IsAgent: true}, // agent with same name ignored
		{OpenID: "ou_demo_carol", Name: "戊己", IsAgent: false},
		{OpenID: "ou_demo_d", Name: "庚辛", IsAgent: false},
		{OpenID: "ou_demo_e", Name: "壬癸", IsAgent: false},
	}
	exclude := map[string]bool{"ou_demo_bot": true, "ou_demo_trigger": true}

	t.Run("inactive when empty", func(t *testing.T) {
		r := resolveHandoffMentions(parsedOncallMeta{}, owners, members, false, nil, exclude)
		if r.Active || len(r.Matched) != 0 || len(r.SuggestedNames) != 0 {
			t.Fatalf("expected inactive result, got %+v", r)
		}
	})

	t.Run("email priority and cross-dept unique name fallback", func(t *testing.T) {
		meta := parsedOncallMeta{
			HandoffService: "demo.downstream.svc",
			HandoffReason:  "标签缺失覆写限流",
		}

		emailMap := map[string]string{
			"alice@example.com": "ou_demo_alice",
		}
		r := resolveHandoffMentions(meta, owners, members, false, emailMap, exclude)
		if len(r.Matched) != 2 {
			t.Fatalf("expected 2 matched, got %+v", r.Matched)
		}
		if r.Matched[0].OpenID != "ou_demo_alice" || r.Matched[1].OpenID != "ou_demo_bob" {
			t.Fatalf("unexpected match order: %+v", r.Matched)
		}
		if len(r.SuggestedNames) != 0 {
			t.Fatalf("unexpected suggestions: %+v", r.SuggestedNames)
		}
	})

	t.Run("email resolved to non-member does not fall back to homonym name", func(t *testing.T) {
		meta := parsedOncallMeta{
			HandoffTargets: []string{"alice@example.com"},
		}
		emailMap := map[string]string{
			"alice@example.com": "ou_demo_alice_outside_chat",
		}
		r := resolveHandoffMentions(meta, owners, members, false, emailMap, exclude)
		if len(r.Matched) != 0 {
			t.Fatalf("expected 0 matched when resolved open_id not in chat, got %+v", r.Matched)
		}
		if len(r.SuggestedNames) != 1 || r.SuggestedNames[0] != "甲乙" {
			t.Fatalf("expected 甲乙 in suggestions, got %+v", r.SuggestedNames)
		}
	})

	t.Run("ambiguous homonym skipped, trigger sender excluded silently, agent ignored", func(t *testing.T) {
		allowlist := sampleDomainOwnersDoc()
		allowlist.Domains = append(allowlist.Domains, domainOwnerGroup{
			ID:       "demo-extra",
			Name:     "示例扩展组",
			Services: []string{"demo.extra.svc"},
			Owners: []domainOwnerEntry{
				{Name: "重名同事", Email: ""},
				{Name: "触发人", Email: ""},
			},
		})
		meta := parsedOncallMeta{
			HandoffTargets: []string{"重名同事", "触发人", "戊己"},
		}
		r := resolveHandoffMentions(meta, allowlist, members, false, nil, exclude)

		if len(r.Matched) != 1 || r.Matched[0].OpenID != "ou_demo_carol" {
			t.Fatalf("expected only ou_demo_carol matched, got %+v", r.Matched)
		}

		if len(r.SuggestedNames) != 1 || r.SuggestedNames[0] != "重名同事" {
			t.Fatalf("expected only 重名同事 suggested, got %+v", r.SuggestedNames)
		}
	})

	t.Run("unregistered handoff_targets only enter SuggestedNames and never trigger real @", func(t *testing.T) {
		meta := parsedOncallMeta{
			HandoffTargets: []string{"重名同事", "触发人", "outsider@example.com", "甲乙"},
		}

		r := resolveHandoffMentions(meta, owners, members, false, map[string]string{
			"outsider@example.com": "ou_demo_alice", // even if contact API would map it, must not match
		}, exclude)
		if len(r.Matched) != 1 || r.Matched[0].OpenID != "ou_demo_alice" {
			t.Fatalf("expected only allowlisted 甲乙 matched, got %+v", r.Matched)
		}
		if len(r.CandidateEmail) != 1 || r.CandidateEmail[0] != "alice@example.com" {
			t.Fatalf("expected only allowlisted email in CandidateEmail, got %+v", r.CandidateEmail)
		}
		wantSuggested := []string{"重名同事", "触发人", "outsider@example.com"}
		if strings.Join(r.SuggestedNames, ",") != strings.Join(wantSuggested, ",") {
			t.Fatalf("unexpected SuggestedNames: got %+v want %+v", r.SuggestedNames, wantSuggested)
		}
	})

	t.Run("missing domain owners config never triggers real @ for handoff_targets", func(t *testing.T) {
		emptyOwners := domainOwnersDoc{Version: 1}
		meta := parsedOncallMeta{
			HandoffTargets: []string{"甲乙", "alice@example.com"},
		}
		r := resolveHandoffMentions(meta, emptyOwners, members, false, map[string]string{
			"alice@example.com": "ou_demo_alice",
		}, exclude)
		if len(r.Matched) != 0 {
			t.Fatalf("expected 0 matched without allowlist config, got %+v", r.Matched)
		}
		if len(r.CandidateEmail) != 0 {
			t.Fatalf("expected no CandidateEmail without allowlist config, got %+v", r.CandidateEmail)
		}
		if len(r.SuggestedNames) != 2 || r.SuggestedNames[0] != "甲乙" || r.SuggestedNames[1] != "alice@example.com" {
			t.Fatalf("expected both targets in SuggestedNames, got %+v", r.SuggestedNames)
		}
	})

	t.Run("cap at 2 matched and overflow into suggested", func(t *testing.T) {
		meta := parsedOncallMeta{
			HandoffService: "demo.portal.svc",
		}
		r := resolveHandoffMentions(meta, owners, members, false, nil, exclude)
		if len(r.Matched) != 2 {
			t.Fatalf("expected cap of 2 matched, got %+v", r.Matched)
		}
		if r.Matched[0].OpenID != "ou_demo_carol" || r.Matched[1].OpenID != "ou_demo_d" {
			t.Fatalf("unexpected top 2 matched: %+v", r.Matched)
		}
		if len(r.SuggestedNames) != 2 || r.SuggestedNames[0] != "壬癸" || r.SuggestedNames[1] != "子丑" {
			t.Fatalf("expected overflow + missing in suggestions, got %+v", r.SuggestedNames)
		}
	})
}

func TestListChatMembersPaginationAndCap(t *testing.T) {
	store, err := openOncallStore(filepath.Join(t.TempDir(), "oncall.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	bot := newFeishuBot(store, extConfig{DataDir: t.TempDir()}, nil)
	pageCalls := 0
	bot.customLarkAPI = func(_ context.Context, method, apiPath string, params map[string]string, _ map[string]any) (map[string]any, error) {
		pageCalls++
		if method != "GET" || apiPath != "/open-apis/im/v1/chats/oc_demo_test/members" {
			t.Fatalf("unexpected API call: %s %s", method, apiPath)
		}
		if pageCalls == 1 {
			return map[string]any{
				"items": []any{
					map[string]any{"member_id": "ou_demo_1", "name": "示例甲", "is_agent": false},
				},
				"has_more":   true,
				"page_token": "example_page",
			}, nil
		}
		if params["page_token"] != "example_page" {
			t.Fatalf("expected page_token=example_page, got %q", params["page_token"])
		}
		return map[string]any{
			"items": []any{
				map[string]any{"member_id": "ou_demo_2", "name": "机器人", "is_agent": true},
			},
			"has_more": false,
		}, nil
	}

	got, truncated, err := bot.listChatMembers(context.Background(), "oc_demo_test")
	if err != nil {
		t.Fatalf("listChatMembers: %v", err)
	}
	if truncated {
		t.Fatalf("expected truncated=false for complete 2-page group")
	}
	if pageCalls != 2 || len(got) != 2 {
		t.Fatalf("expected 2 pages / 2 members, got pages=%d members=%+v", pageCalls, got)
	}
	if !got[1].IsAgent || got[0].IsAgent {
		t.Fatalf("unexpected is_agent flags: %+v", got)
	}
}

func TestBatchGetOpenIDsByEmailCrossDeptPartial(t *testing.T) {
	store, err := openOncallStore(filepath.Join(t.TempDir(), "oncall.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	bot := newFeishuBot(store, extConfig{DataDir: t.TempDir()}, nil)
	bot.customLarkAPI = func(_ context.Context, method, apiPath string, params map[string]string, _ map[string]any) (map[string]any, error) {
		if method != "POST" || apiPath != "/open-apis/contact/v3/users/batch_get_id" {
			t.Fatalf("unexpected call: %s %s", method, apiPath)
		}
		if params["user_id_type"] != "open_id" {
			t.Fatalf("expected user_id_type=open_id, got %+v", params)
		}
		return map[string]any{
			"user_list": []any{
				map[string]any{"email": "carol@example.com", "user_id": "ou_demo_carol"},
				map[string]any{"email": "alice@example.com"}, // cross-dept invisible: no user_id
			},
		}, nil
	}

	got, err := bot.batchGetOpenIDsByEmail(context.Background(), []string{"carol@example.com", "ALICE@example.com", "carol@example.com"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 1 || got["carol@example.com"] != "ou_demo_carol" {
		t.Fatalf("unexpected map: %+v", got)
	}
}

func writeTestDomainOwners(t *testing.T, dataDir string) {
	t.Helper()
	raw, err := json.Marshal(sampleDomainOwnersDoc())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, domainOwnersFilename), raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestCompleteInvestigationHandoffEndToEnd(t *testing.T) {
	t.Setenv("FEISHU_ONCALL_DOMAIN_OWNERS_PATH", "")

	t.Run("thread matched sends single polite text reply after card patch", func(t *testing.T) {
		dataDir := t.TempDir()
		writeTestDomainOwners(t, dataDir)
		store, err := openOncallStore(filepath.Join(dataDir, "oncall.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		c, err := store.CreateCase(createCaseInput{
			ChatID:        "oc_demo_group_1",
			ThreadID:      "omt_demo_thread_1",
			RootMessageID: "om_demo_root_1",
			Title:         "示例下游限流",
			Severity:      "P1",
		})
		if err != nil {
			t.Fatal(err)
		}
		run, err := store.CreateRun(createRunInput{CaseID: c.ID, TriggerMessageID: "om_demo_root_1", SenderName: "提单人", TriggerSenderID: "ou_demo_requester", Model: "persona-managed"})
		if err != nil {
			t.Fatal(err)
		}
		progID := "om_demo_card_1"
		_, err = store.CreatePersonaJob(createPersonaJobInput{
			CaseID: c.ID, CaseSeq: c.Seq, RunID: run.ID, ChatID: c.ChatID, ThreadID: c.ThreadID,
			ProgressMessageID: progID, Status: "dispatched",
		})
		if err != nil {
			t.Fatal(err)
		}

		var ops []string
		var replyTextContent string
		var replyInThread bool
		bot := newFeishuBot(store, extConfig{DataDir: dataDir}, nil)
		bot.botOpenID = "ou_demo_bot"
		bot.customLarkAPI = func(_ context.Context, method, apiPath string, _ map[string]string, data map[string]any) (map[string]any, error) {
			if method == "GET" && strings.HasPrefix(apiPath, "/open-apis/im/v1/messages/") {
				return fixtureMessage(apiPath, c.ChatID, "omt_demo_thread_1"), nil
			}

			ops = append(ops, method+" "+apiPath)
			switch {
			case method == "GET" && strings.HasSuffix(apiPath, "/members"):
				return map[string]any{
					"items": []any{
						map[string]any{"member_id": "ou_demo_bot", "name": "诊断助手", "is_agent": true},
						map[string]any{"member_id": "ou_demo_alice", "name": "甲乙", "is_agent": false},
						map[string]any{"member_id": "ou_demo_bob", "name": "丙丁", "is_agent": false},
					},
					"has_more": false,
				}, nil
			case method == "POST" && strings.Contains(apiPath, "batch_get_id"):
				return map[string]any{
					"user_list": []any{
						map[string]any{"email": "alice@example.com", "user_id": "ou_demo_alice"},
						map[string]any{"email": "bob@example.com"}, // cross-dept fallback to unique Chinese name
					},
				}, nil
			case method == "PATCH":
				return map[string]any{"message_id": progID}, nil
			case method == "POST" && apiPath == "/open-apis/im/v1/messages/om_demo_root_1/reply":
				if data["msg_type"] == "text" {
					replyTextContent = strField(data, "content")
					replyInThread, _ = data["reply_in_thread"].(bool)
					return map[string]any{"message_id": "om_demo_reply_at_1"}, nil
				}
				return map[string]any{"message_id": "om_demo_card_new"}, nil
			default:
				return map[string]any{}, nil
			}
		}

		md := fmt.Sprintf("已定位根因。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"root_cause\":\"downstream limit\",\"title\":\"示例下游限流\",\"severity\":\"P1\",\"handoff_service\":\"demo.downstream.svc\",\"handoff_reason\":\"标签缺失触发限流\"}</ONCALL_META>", run.ID)
		res, err := bot.CompletePersonaInvestigation(context.Background(), c.ID, completeInvestigationInput{
			RunID:           run.ID,
			ReplyMarkdown:   md,
			TriggerSenderID: "ou_demo_requester",
		})
		if err != nil {
			t.Fatalf("CompletePersonaInvestigation: %v", err)
		}
		if len(res.HandoffMentioned) != 2 || res.HandoffMentioned[0] != "甲乙" || res.HandoffMentioned[1] != "丙丁" {
			t.Fatalf("unexpected handoff_mentioned: %+v", res.HandoffMentioned)
		}
		if !replyInThread {
			t.Fatalf("expected reply_in_thread=true for topic/thread case")
		}
		var decodedContent map[string]string
		if err := json.Unmarshal([]byte(replyTextContent), &decodedContent); err != nil {
			t.Fatalf("invalid reply content JSON %q: %v", replyTextContent, err)
		}
		if strings.Contains(replyTextContent, `\u003c`) {
			t.Fatalf("expected unescaped <at> XML tag in content JSON, got %s", replyTextContent)
		}
		txt := decodedContent["text"]
		if !strings.Contains(txt, `<at user_id="ou_demo_alice">甲乙</at>`) ||
			!strings.Contains(txt, `<at user_id="ou_demo_bob">丙丁</at>`) ||
			!strings.Contains(txt, "demo.downstream.svc") ||
			!strings.Contains(txt, "麻烦帮忙看下~") {
			t.Fatalf("unexpected reply text content: %s", txt)
		}
		// Ensure PATCH happened before POST reply.
		patchIdx, replyIdx := -1, -1
		for i, op := range ops {
			if strings.HasPrefix(op, "PATCH ") && patchIdx == -1 {
				patchIdx = i
			}
			if op == "POST /open-apis/im/v1/messages/om_demo_root_1/reply" {
				replyIdx = i
			}
		}
		if patchIdx == -1 || replyIdx == -1 || replyIdx <= patchIdx {
			t.Fatalf("expected PATCH before POST reply, ops=%v", ops)
		}

		// Calling again with the same run_id returns the original receipt
		// without a second PATCH, lookup or @ reply.
		before := len(ops)
		if replay, err := bot.CompletePersonaInvestigation(context.Background(), c.ID, completeInvestigationInput{
			RunID:         run.ID,
			ReplyMarkdown: md,
		}); err != nil || !replay.Delivered || replay.MessageID != progID || replay.HandoffStatus != "sent" ||
			len(replay.HandoffMentioned) != 2 || replay.Case.TurnCount != 1 || len(ops) != before {
			t.Fatalf("unexpected replay: %+v, err=%v ops=%v", replay, err, ops[before:])
		}
		for _, op := range ops[before:] {
			if op == "POST /open-apis/im/v1/messages/om_demo_root_1/reply" {
				t.Fatalf("duplicate POST reply detected: %v", ops[before:])
			}
		}
	})

	t.Run("plain group replies in group not thread and excludes stored trigger sender", func(t *testing.T) {
		dataDir := t.TempDir()
		writeTestDomainOwners(t, dataDir)
		store, err := openOncallStore(filepath.Join(dataDir, "oncall.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		c, err := store.CreateCase(createCaseInput{
			ChatID:        "oc_demo_group_plain",
			RootMessageID: "om_demo_root_plain",
			Title:         "普通群下游问题",
		})
		if err != nil {
			t.Fatal(err)
		}
		bot := newFeishuBot(store, extConfig{DataDir: dataDir}, nil)
		bot.botOpenID = "ou_demo_bot"
		replyInThread := true
		replyTextContent := ""
		bot.customLarkAPI = func(_ context.Context, method, apiPath string, _ map[string]string, data map[string]any) (map[string]any, error) {
			if method == "GET" && strings.HasPrefix(apiPath, "/open-apis/im/v1/messages/") {
				return fixtureMessage(apiPath, c.ChatID, ""), nil
			}

			switch {
			case method == "GET" && strings.HasSuffix(apiPath, "/members"):
				return map[string]any{
					"items": []any{
						map[string]any{"member_id": "ou_demo_alice", "name": "甲乙", "is_agent": false},
						map[string]any{"member_id": "ou_demo_bob", "name": "丙丁", "is_agent": false},
					},
					"has_more": false,
				}, nil
			case method == "POST" && strings.Contains(apiPath, "batch_get_id"):
				return map[string]any{
					"user_list": []any{
						map[string]any{"email": "alice@example.com", "user_id": "ou_demo_alice"},
						map[string]any{"email": "bob@example.com", "user_id": "ou_demo_bob"},
					},
				}, nil
			case method == "POST" && apiPath == "/open-apis/im/v1/messages/om_demo_root_plain/reply":
				if data["msg_type"] == "text" {
					replyInThread, _ = data["reply_in_thread"].(bool)
					replyTextContent = strField(data, "content")
					return map[string]any{"message_id": "om_demo_plain_at"}, nil
				}
				return map[string]any{"message_id": "om_demo_plain_card"}, nil
			default:
				return map[string]any{"message_id": "om_demo_default"}, nil
			}
		}

		// Start run with TriggerSenderID=ou_demo_alice so alice must be excluded automatically.
		_, runID, _, err := bot.startPersonaManagedRun(context.Background(), startRunParams{
			CaseItem:        *c,
			ChatID:          c.ChatID,
			MessageID:       c.RootMessageID,
			SenderName:      "甲乙",
			TriggerSenderID: "ou_demo_alice",
			TriggerType:     "mention",
			TriggerText:     "请查下游问题",
			ReplyInThread:   false,
		})
		if err != nil {
			t.Fatalf("startPersonaManagedRun: %v", err)
		}

		md := fmt.Sprintf("结论。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"root_cause\":\"下游异常\",\"handoff_service\":\"demo.downstream.svc\"}</ONCALL_META>", runID)
		res, err := bot.CompletePersonaInvestigation(context.Background(), c.ID, completeInvestigationInput{
			RunID:         runID,
			ReplyMarkdown: md,
		})
		if err != nil {
			t.Fatalf("CompletePersonaInvestigation: %v", err)
		}
		if replyInThread {
			t.Fatalf("expected reply_in_thread=false for plain group chat")
		}
		if len(res.HandoffMentioned) != 1 || res.HandoffMentioned[0] != "丙丁" {
			t.Fatalf("expected only 丙丁 mentioned (trigger sender excluded), got %+v", res.HandoffMentioned)
		}
		if strings.Contains(replyTextContent, "ou_demo_alice") {
			t.Fatalf("trigger sender must not be mentioned: %s", replyTextContent)
		}
	})

	t.Run("no match appends polite card suggestion and sends no reply text", func(t *testing.T) {
		dataDir := t.TempDir()
		writeTestDomainOwners(t, dataDir)
		store, err := openOncallStore(filepath.Join(dataDir, "oncall.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		c, _ := store.CreateCase(createCaseInput{ChatID: "oc_demo_group_2", RootMessageID: "om_demo_root_2", Title: "无对接人在群"})
		run, _ := store.CreateRun(createRunInput{CaseID: c.ID, TriggerMessageID: "om_demo_root_2", TriggerSenderID: "ou_demo_requester", Model: "persona-managed"})
		progID := "om_demo_card_2"
		_, _ = store.CreatePersonaJob(createPersonaJobInput{
			CaseID: c.ID, CaseSeq: c.Seq, RunID: run.ID, ChatID: c.ChatID, ProgressMessageID: progID, Status: "dispatched",
		})

		var patchedCard string
		sentTextReply := false
		bot := newFeishuBot(store, extConfig{DataDir: dataDir}, nil)
		bot.customLarkAPI = func(_ context.Context, method, apiPath string, _ map[string]string, data map[string]any) (map[string]any, error) {
			if method == "GET" && strings.HasPrefix(apiPath, "/open-apis/im/v1/messages/") {
				return fixtureMessage(apiPath, c.ChatID, ""), nil
			}

			switch {
			case method == "GET" && strings.HasSuffix(apiPath, "/members"):
				return map[string]any{"items": []any{map[string]any{"member_id": "ou_demo_other", "name": "其他人", "is_agent": false}}, "has_more": false}, nil
			case method == "POST" && strings.Contains(apiPath, "batch_get_id"):
				return map[string]any{"user_list": []any{}}, nil
			case method == "PATCH":
				patchedCard = strField(data, "content")
				return map[string]any{"message_id": progID}, nil
			case method == "POST" && strings.Contains(apiPath, "/reply"):
				sentTextReply = true
				return map[string]any{"message_id": "unexpected"}, nil
			default:
				return map[string]any{}, nil
			}
		}

		res, err := bot.CompletePersonaInvestigation(context.Background(), c.ID, completeInvestigationInput{
			RunID:         run.ID,
			ReplyMarkdown: fmt.Sprintf("结论。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"root_cause\":\"下游异常\",\"handoff_service\":\"demo.downstream.svc\"}</ONCALL_META>", run.ID),
		})
		if err != nil {
			t.Fatalf("CompletePersonaInvestigation: %v", err)
		}
		if sentTextReply {
			t.Fatalf("expected no text reply when nobody matched")
		}
		if !strings.Contains(patchedCard, "建议协同") || !strings.Contains(patchedCard, "甲乙") {
			t.Fatalf("expected polite suggestion line inside card, got: %s", patchedCard)
		}
		if len(res.HandoffSuggested) != 2 {
			t.Fatalf("expected 2 suggested names, got %+v", res.HandoffSuggested)
		}
	})

	t.Run("api failure degrades gracefully without failing completion", func(t *testing.T) {
		dataDir := t.TempDir()
		writeTestDomainOwners(t, dataDir)
		store, err := openOncallStore(filepath.Join(dataDir, "oncall.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		c, _ := store.CreateCase(createCaseInput{ChatID: "oc_demo_group_3", RootMessageID: "om_demo_root_3", Title: "接口异常降级"})
		run, _ := store.CreateRun(createRunInput{CaseID: c.ID, TriggerMessageID: "om_demo_root_3", TriggerSenderID: "ou_demo_requester", Model: "persona-managed"})
		progID := "om_demo_card_3"
		_, _ = store.CreatePersonaJob(createPersonaJobInput{
			CaseID: c.ID, CaseSeq: c.Seq, RunID: run.ID, ChatID: c.ChatID, ProgressMessageID: progID, Status: "dispatched",
		})

		bot := newFeishuBot(store, extConfig{DataDir: dataDir}, nil)
		bot.customLarkAPI = func(_ context.Context, method, apiPath string, _ map[string]string, _ map[string]any) (map[string]any, error) {
			if method == "GET" && strings.HasPrefix(apiPath, "/open-apis/im/v1/messages/") {
				return fixtureMessage(apiPath, c.ChatID, ""), nil
			}

			if method == "GET" && strings.HasSuffix(apiPath, "/members") {
				return nil, fmt.Errorf("simulated 403 forbidden")
			}
			return map[string]any{"message_id": progID}, nil
		}

		res, err := bot.CompletePersonaInvestigation(context.Background(), c.ID, completeInvestigationInput{
			RunID:         run.ID,
			ReplyMarkdown: fmt.Sprintf("正常结案。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"root_cause\":\"下游异常\",\"handoff_service\":\"demo.downstream.svc\"}</ONCALL_META>", run.ID),
		})
		if err != nil {
			t.Fatalf("expected graceful degradation, got error: %v", err)
		}
		if len(res.HandoffMentioned) != 0 {
			t.Fatalf("expected no mentioned on error, got %+v", res.HandoffMentioned)
		}
		if len(res.HandoffSuggested) != 2 {
			t.Fatalf("expected fallback suggested names, got %+v", res.HandoffSuggested)
		}
	})

	t.Run("casual, clarification, and normal cases make zero member or reply calls", func(t *testing.T) {
		dataDir := t.TempDir()
		writeTestDomainOwners(t, dataDir)
		store, err := openOncallStore(filepath.Join(dataDir, "oncall.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		bot := newFeishuBot(store, extConfig{DataDir: dataDir}, nil)
		bot.customLarkAPI = func(_ context.Context, method, apiPath string, _ map[string]string, _ map[string]any) (map[string]any, error) {
			if method == "GET" && strings.HasPrefix(apiPath, "/open-apis/im/v1/messages/") {
				chat := "oc_demo_group_" + apiPath[len(apiPath)-1:]
				return fixtureMessage(apiPath, chat, ""), nil
			}

			if strings.Contains(apiPath, "/members") || strings.Contains(apiPath, "batch_get_id") || strings.Contains(apiPath, "/reply") {
				t.Fatalf("unexpected handoff API call: %s %s", method, apiPath)
			}
			return map[string]any{"message_id": "om_demo_card_ok"}, nil
		}

		// Normal case without handoff fields.
		c1, _ := store.CreateCase(createCaseInput{ChatID: "oc_demo_group_4", RootMessageID: "om_demo_root_4", Title: "普通诊断"})
		r1, _ := store.CreateRun(createRunInput{CaseID: c1.ID, TriggerMessageID: "om_demo_root_4", Model: "persona-managed"})
		_, _ = store.CreatePersonaJob(createPersonaJobInput{
			CaseID: c1.ID, CaseSeq: c1.Seq, RunID: r1.ID, ChatID: c1.ChatID, ProgressMessageID: "om_demo_card_4", Status: "dispatched",
		})
		if _, err := bot.CompletePersonaInvestigation(context.Background(), c1.ID, completeInvestigationInput{
			RunID:         r1.ID,
			ReplyMarkdown: fmt.Sprintf("普通结论。\n<ONCALL_META>{\"run_id\":%q,\"service\":\"demo.origin.svc\"}</ONCALL_META>", r1.ID),
		}); err != nil {
			t.Fatalf("normal CompletePersonaInvestigation: %v", err)
		}

		// Casual greeting with accidental handoff_service must not trigger @.
		c2, _ := store.CreateCase(createCaseInput{ChatID: "oc_demo_group_5", RootMessageID: "om_demo_root_5", Title: "你好"})
		r2, _ := store.CreateRun(createRunInput{CaseID: c2.ID, TriggerMessageID: "om_demo_root_5", TriggerSenderID: "ou_demo_requester", Model: "persona-managed"})
		_, _ = store.CreatePersonaJob(createPersonaJobInput{
			CaseID: c2.ID, CaseSeq: c2.Seq, RunID: r2.ID, ChatID: c2.ChatID, ProgressMessageID: "om_demo_card_5", Status: "dispatched",
		})
		if _, err := bot.CompletePersonaInvestigation(context.Background(), c2.ID, completeInvestigationInput{
			RunID:         r2.ID,
			ReplyMarkdown: fmt.Sprintf("你好！\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"casual\",\"handoff_service\":\"demo.downstream.svc\"}</ONCALL_META>", r2.ID),
		}); err != nil {
			t.Fatalf("casual CompletePersonaInvestigation: %v", err)
		}

		// Explicit clarification with valid handoff_service must never call handoff APIs or send @.
		c3, _ := store.CreateCase(createCaseInput{ChatID: "oc_demo_group_6", RootMessageID: "om_demo_root_6", Title: "反问补信息"})
		r3, _ := store.CreateRun(createRunInput{CaseID: c3.ID, TriggerMessageID: "om_demo_root_6", TriggerSenderID: "ou_demo_requester", Model: "persona-managed"})
		_, _ = store.CreatePersonaJob(createPersonaJobInput{
			CaseID: c3.ID, CaseSeq: c3.Seq, RunID: r3.ID, ChatID: c3.ChatID, ProgressMessageID: "om_demo_card_6", Status: "dispatched",
		})
		res3, err := bot.CompletePersonaInvestigation(context.Background(), c3.ID, completeInvestigationInput{
			RunID:         r3.ID,
			ReplyMarkdown: fmt.Sprintf("请补充 LogID。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"clarification\",\"handoff_service\":\"demo.downstream.svc\",\"handoff_targets\":[\"甲乙\"]}</ONCALL_META>", r3.ID),
		})
		if err != nil {
			t.Fatalf("clarification CompletePersonaInvestigation: %v", err)
		}
		if len(res3.HandoffMentioned) != 0 || len(res3.HandoffSuggested) != 0 {
			t.Fatalf("expected no handoff on clarification, got mentioned=%+v suggested=%+v", res3.HandoffMentioned, res3.HandoffSuggested)
		}

		// Auto-downgraded clarification (no evidence / empty root_cause) must also block handoff.
		c4, _ := store.CreateCase(createCaseInput{ChatID: "oc_demo_group_7", RootMessageID: "om_demo_root_7", Title: "无证据自动降级"})
		r4, _ := store.CreateRun(createRunInput{CaseID: c4.ID, TriggerMessageID: "om_demo_root_7", TriggerSenderID: "ou_demo_requester", Model: "persona-managed"})
		_, _ = store.CreatePersonaJob(createPersonaJobInput{
			CaseID: c4.ID, CaseSeq: c4.Seq, RunID: r4.ID, ChatID: c4.ChatID, ProgressMessageID: "om_demo_card_7", Status: "dispatched",
		})
		res4, err := bot.CompletePersonaInvestigation(context.Background(), c4.ID, completeInvestigationInput{
			RunID:         r4.ID,
			ReplyMarkdown: fmt.Sprintf("疑似下游问题。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"root_cause\":\"待确认\",\"handoff_service\":\"demo.downstream.svc\"}</ONCALL_META>", r4.ID),
		})
		if err != nil {
			t.Fatalf("auto-downgraded clarification CompletePersonaInvestigation: %v", err)
		}
		if len(res4.HandoffMentioned) != 0 || len(res4.HandoffSuggested) != 0 {
			t.Fatalf("expected no handoff on auto-downgraded clarification, got mentioned=%+v suggested=%+v", res4.HandoffMentioned, res4.HandoffSuggested)
		}
	})

	t.Run("unregistered handoff_targets in end-to-end skip APIs and only show suggestion note", func(t *testing.T) {
		dataDir := t.TempDir()
		writeTestDomainOwners(t, dataDir)
		store, err := openOncallStore(filepath.Join(dataDir, "oncall.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		c, _ := store.CreateCase(createCaseInput{ChatID: "oc_demo_group_8", RootMessageID: "om_demo_root_8", Title: "未登记目标"})
		run, _ := store.CreateRun(createRunInput{CaseID: c.ID, TriggerMessageID: "om_demo_root_8", TriggerSenderID: "ou_demo_requester", Model: "persona-managed"})
		progID := "om_demo_card_8"
		_, _ = store.CreatePersonaJob(createPersonaJobInput{
			CaseID: c.ID, CaseSeq: c.Seq, RunID: run.ID, ChatID: c.ChatID, ProgressMessageID: progID, Status: "dispatched",
		})

		var patchedCard string
		bot := newFeishuBot(store, extConfig{DataDir: dataDir}, nil)
		bot.customLarkAPI = func(_ context.Context, method, apiPath string, _ map[string]string, data map[string]any) (map[string]any, error) {
			if method == "GET" && strings.HasPrefix(apiPath, "/open-apis/im/v1/messages/") {
				return fixtureMessage(apiPath, c.ChatID, ""), nil
			}

			if strings.Contains(apiPath, "/members") || strings.Contains(apiPath, "batch_get_id") || strings.Contains(apiPath, "/reply") {
				t.Fatalf("unexpected Feishu API call for unregistered targets: %s %s", method, apiPath)
			}
			if method == "PATCH" {
				patchedCard = strField(data, "content")
			}
			return map[string]any{"message_id": progID}, nil
		}

		res, err := bot.CompletePersonaInvestigation(context.Background(), c.ID, completeInvestigationInput{
			RunID:         run.ID,
			ReplyMarkdown: fmt.Sprintf("定位完成。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"root_cause\":\"下游异常\",\"handoff_service\":\"demo.downstream.svc\",\"handoff_targets\":[\"路人甲\",\"unknown@example.com\"]}</ONCALL_META>", run.ID),
		})
		if err != nil {
			t.Fatalf("CompletePersonaInvestigation: %v", err)
		}
		if len(res.HandoffMentioned) != 0 {
			t.Fatalf("expected no real @ for unregistered targets, got %+v", res.HandoffMentioned)
		}
		if len(res.HandoffSuggested) != 2 || res.HandoffSuggested[0] != "路人甲" || res.HandoffSuggested[1] != "unknown@example.com" {
			t.Fatalf("unexpected suggested: %+v", res.HandoffSuggested)
		}
		if !strings.Contains(patchedCard, "路人甲") || !strings.Contains(patchedCard, "unknown@example.com") {
			t.Fatalf("expected plain-text suggestion note in card, got %s", patchedCard)
		}
	})
}

func TestHandoffSanitizeAndInjectionGuard(t *testing.T) {
	t.Run("strips at-all tags, angle tags, normalizes whitespace, and truncates", func(t *testing.T) {
		rawService := "  demo.downstream.svc\n\t<at user_id=\"all\">所有人</at>  <<at user_id=\"all\">>x</at>> <b>tag</b>  " + strings.Repeat("a", 120)
		gotService := sanitizeHandoffField(rawService, maxHandoffServiceRunes)
		if strings.ContainsAny(gotService, "<>") || strings.Contains(gotService, "所有人") || strings.Contains(gotService, "\n") || strings.Contains(gotService, "  ") {
			t.Fatalf("unsanitized Service: %q", gotService)
		}
		if utf8.RuneCountInString(gotService) != maxHandoffServiceRunes {
			t.Fatalf("expected Service len %d, got %d (%q)", maxHandoffServiceRunes, utf8.RuneCountInString(gotService), gotService)
		}

		rawReason := "原因\t\n<at user_id=\"all\">所有人</at> <script>alert(1)</script> " + strings.Repeat("中", 150)
		gotReason := sanitizeHandoffField(rawReason, maxHandoffReasonRunes)
		if strings.ContainsAny(gotReason, "<>") || strings.Contains(gotReason, "所有人") || strings.Contains(gotReason, "script") {
			t.Fatalf("unsanitized Reason: %q", gotReason)
		}
		if utf8.RuneCountInString(gotReason) != maxHandoffReasonRunes {
			t.Fatalf("expected Reason len %d, got %d", maxHandoffReasonRunes, utf8.RuneCountInString(gotReason))
		}
	})

	t.Run("pure injection handoff_service has no handoff intent", func(t *testing.T) {
		meta := parsedOncallMeta{
			HandoffService: `<at user_id="all">所有人</at>`,
		}
		if hasHandoffIntent(meta) {
			t.Fatalf("expected pure injection handoff_service to be treated as empty intent")
		}
	})

	t.Run("buildHandoffMentionText only emits authorized member at tags", func(t *testing.T) {
		meta := parsedOncallMeta{
			HandoffService: "demo.downstream.svc <at user_id=\"all\">所有人</at> " + strings.Repeat("p", 100),
			HandoffReason:  "异常原因 <at user_id=\"all\">所有人</at>\n" + strings.Repeat("因", 140),
		}
		txt := buildHandoffMentionText([]chatMember{
			{OpenID: "ou_demo_alice", Name: "甲乙"},
			{OpenID: "ou_bad\"<at>", Name: "恶意"},
		}, meta)
		if strings.Count(txt, `<at user_id="`) != 1 {
			t.Fatalf("expected exactly 1 safe <at> tag, got %q", txt)
		}
		if strings.Contains(txt, `user_id="all"`) || strings.Contains(txt, "所有人") || strings.Contains(txt, "ou_bad") {
			t.Fatalf("injection leaked into mention text: %q", txt)
		}
	})

	t.Run("buildHandoffSuggestionNote strips injected tags", func(t *testing.T) {
		note := buildHandoffSuggestionNote(
			`demo.svc <at user_id="all">所有人</at>`,
			[]string{`甲乙 <at user_id="all">所有人</at>`, `<at user_id="all">纯注入</at>`},
		)
		if strings.Contains(note, "<at") || strings.Contains(note, "所有人") || strings.Contains(note, "纯注入") {
			t.Fatalf("injection leaked into suggestion note: %q", note)
		}
		if !strings.Contains(note, "demo.svc") || !strings.Contains(note, "甲乙") {
			t.Fatalf("expected safe names retained in suggestion note: %q", note)
		}
	})
}

func TestRunTriggerSenderIDPersistenceAndCleanup(t *testing.T) {
	t.Setenv("FEISHU_ONCALL_DOMAIN_OWNERS_PATH", "")

	t.Run("idempotent schema migration adds trigger_sender_id column", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "legacy.db")
		db, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(`
			CREATE TABLE oncall_runs (
				id TEXT PRIMARY KEY,
				case_id TEXT NOT NULL,
				trigger_message_id TEXT NOT NULL DEFAULT '',
				sender_name TEXT NOT NULL DEFAULT '',
				model TEXT NOT NULL DEFAULT '',
				status TEXT NOT NULL DEFAULT 'running',
				output_text TEXT NOT NULL DEFAULT '',
				error TEXT NOT NULL DEFAULT '',
				duration_ms INTEGER NOT NULL DEFAULT 0,
				started_at INTEGER NOT NULL,
				finished_at INTEGER
			);
			INSERT INTO oncall_runs (id, case_id, status, started_at) VALUES ('rrun_legacy', 'rcase_1', 'completed', 1000);
		`)
		if err != nil {
			db.Close()
			t.Fatal(err)
		}
		db.Close()

		// First open runs migration; second open verifies idempotency.
		for i := 0; i < 2; i++ {
			st, err := openOncallStore(dbPath)
			if err != nil {
				t.Fatalf("openOncallStore pass %d: %v", i+1, err)
			}
			r, err := st.GetRun("rrun_legacy")
			if err != nil || r == nil || r.TriggerSenderID != "" {
				st.Close()
				t.Fatalf("unexpected legacy run on pass %d: r=%+v err=%v", i+1, r, err)
			}
			st.Close()
		}
	})

	t.Run("restart fallback from DB excludes trigger sender and omits field in JSON", func(t *testing.T) {
		dataDir := t.TempDir()
		writeTestDomainOwners(t, dataDir)
		dbPath := filepath.Join(dataDir, "oncall.db")
		store1, err := openOncallStore(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		c, err := store1.CreateCase(createCaseInput{
			ChatID:        "oc_demo_restart",
			RootMessageID: "om_demo_root_restart",
			Title:         "重启兜底测试",
		})
		if err != nil {
			store1.Close()
			t.Fatal(err)
		}
		bot1 := newFeishuBot(store1, extConfig{DataDir: dataDir}, nil)
		bot1.customLarkAPI = func(_ context.Context, method, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
			if method == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/") {
				return fixtureMessage(path, "oc_demo_restart", ""), nil
			}

			return map[string]any{"message_id": "om_demo_restart_init"}, nil
		}
		_, runID, _, err := bot1.startPersonaManagedRun(context.Background(), startRunParams{
			CaseItem:        *c,
			ChatID:          c.ChatID,
			MessageID:       c.RootMessageID,
			SenderName:      "甲乙",
			TriggerSenderID: "ou_demo_alice",
			TriggerType:     "mention",
			TriggerText:     "请查问题",
		})
		if err != nil {
			store1.Close()
			t.Fatal(err)
		}

		h := bot1.getProgressCard(c.ID, runID)
		if h == nil || h.stopAndResolveMsgID() != "om_demo_restart_init" {
			store1.Close()
			t.Fatal("missing initial card acknowledgement")
		}
		storedJob, err := store1.GetPersonaJobByRun(runID)
		if err != nil || storedJob == nil || storedJob.ProgressMessageID != "om_demo_restart_init" {
			store1.Close()
			t.Fatalf("initial card not persisted: %+v err=%v", storedJob, err)
		}
		storedRun, err := store1.GetRun(runID)
		if err != nil || storedRun == nil || storedRun.TriggerSenderID != "ou_demo_alice" {
			store1.Close()
			t.Fatalf("expected persisted trigger_sender_id, got %+v err=%v", storedRun, err)
		}
		rawJSON, _ := json.Marshal(storedRun)
		if strings.Contains(string(rawJSON), "ou_demo_alice") {
			store1.Close()
			t.Fatalf("trigger_sender_id must not be exposed in JSON: %s", string(rawJSON))
		}
		store1.Close()

		// Simulate extension restart: fresh store and fresh bot with empty memory map.
		store2, err := openOncallStore(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer store2.Close()
		bot2 := newFeishuBot(store2, extConfig{DataDir: dataDir}, nil)
		bot2.botOpenID = "ou_demo_bot"
		var replyTextContent string
		bot2.customLarkAPI = func(_ context.Context, method, apiPath string, _ map[string]string, data map[string]any) (map[string]any, error) {
			if method == "GET" && strings.HasPrefix(apiPath, "/open-apis/im/v1/messages/") {
				return fixtureMessage(apiPath, "oc_demo_restart", ""), nil
			}

			switch {
			case method == "GET" && strings.HasSuffix(apiPath, "/members"):
				return map[string]any{
					"items": []any{
						map[string]any{"member_id": "ou_demo_alice", "name": "甲乙", "is_agent": false},
						map[string]any{"member_id": "ou_demo_bob", "name": "丙丁", "is_agent": false},
					},
					"has_more": false,
				}, nil
			case method == "POST" && strings.Contains(apiPath, "batch_get_id"):
				return map[string]any{
					"user_list": []any{
						map[string]any{"email": "alice@example.com", "user_id": "ou_demo_alice"},
						map[string]any{"email": "bob@example.com", "user_id": "ou_demo_bob"},
					},
				}, nil
			case method == "POST" && apiPath == "/open-apis/im/v1/messages/om_demo_root_restart/reply":
				if data["msg_type"] == "text" {
					replyTextContent = strField(data, "content")
					return map[string]any{"message_id": "om_demo_restart_at"}, nil
				}
				return map[string]any{"message_id": "om_demo_restart_card"}, nil
			default:
				return map[string]any{"message_id": "om_demo_ok"}, nil
			}
		}

		res, err := bot2.CompletePersonaInvestigation(context.Background(), c.ID, completeInvestigationInput{
			RunID:         runID,
			ReplyMarkdown: fmt.Sprintf("结论。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"root_cause\":\"下游异常\",\"handoff_service\":\"demo.downstream.svc\"}</ONCALL_META>", runID),
		})
		if err != nil {
			t.Fatalf("CompletePersonaInvestigation after restart: %v", err)
		}
		if !res.Delivered || res.MessageID != "om_demo_restart_init" {
			t.Fatalf("original progress card was not used: %+v", res)
		}
		if len(res.HandoffMentioned) != 1 || res.HandoffMentioned[0] != "丙丁" {
			t.Fatalf("expected alice excluded via DB fallback, got %+v", res.HandoffMentioned)
		}
		if strings.Contains(replyTextContent, "ou_demo_alice") {
			t.Fatalf("trigger sender must not be mentioned after restart: %s", replyTextContent)
		}
	})

	t.Run("in-memory runTriggerSenderID cleared on completion, error, and Stop", func(t *testing.T) {
		dataDir := t.TempDir()
		store, err := openOncallStore(filepath.Join(dataDir, "oncall.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		bot := newFeishuBot(store, extConfig{DataDir: dataDir}, nil)
		bot.disableConsumers = true
		bot.customLarkAPI = func(_ context.Context, method, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
			if method == "GET" && strings.HasPrefix(path, "/open-apis/im/v1/messages/") {
				return fixtureMessage(path, "oc_demo_cleanup", ""), nil
			}

			return map[string]any{"message_id": "om_demo_cleanup"}, nil
		}

		c, _ := store.CreateCase(createCaseInput{ChatID: "oc_demo_cleanup", RootMessageID: "om_demo_root_c", Title: "清理测试"})
		_, rDone, _, err := bot.startPersonaManagedRun(context.Background(), startRunParams{
			CaseItem: *c, ChatID: c.ChatID, MessageID: c.RootMessageID, TriggerSenderID: "ou_demo_1", TriggerText: "a",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bot.CompletePersonaInvestigation(context.Background(), c.ID, completeInvestigationInput{
			RunID: rDone, ReplyMarkdown: "ok",
		}); err != nil {
			t.Fatal(err)
		}
		bot.mu.Lock()
		_, stillDone := bot.runTriggerSenderID[rDone]
		bot.mu.Unlock()
		if stillDone {
			t.Fatalf("expected completed run deleted from runTriggerSenderID")
		}

		_, rErr, _, err := bot.startPersonaManagedRun(context.Background(), startRunParams{
			CaseItem: *c, ChatID: c.ChatID, MessageID: c.RootMessageID, TriggerSenderID: "ou_demo_2", TriggerText: "b",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bot.CompletePersonaInvestigation(context.Background(), c.ID, completeInvestigationInput{
			RunID: rErr, Error: "simulated timeout",
		}); err != nil {
			t.Fatal(err)
		}
		bot.mu.Lock()
		_, stillErr := bot.runTriggerSenderID[rErr]
		bot.mu.Unlock()
		if stillErr {
			t.Fatalf("expected failed run deleted from runTriggerSenderID")
		}

		bot.Start(context.Background())
		bot.mu.Lock()
		bot.runTriggerSenderID["rrun_stopped"] = "ou_demo_3"
		bot.mu.Unlock()
		bot.Stop()
		bot.mu.Lock()
		remaining := len(bot.runTriggerSenderID)
		bot.mu.Unlock()
		if remaining != 0 {
			t.Fatalf("expected runTriggerSenderID cleared on Stop, got %d entries", remaining)
		}
	})
}

func TestCompleteInvestigationCardFailureSkipsMentionAndPreservesDedupe(t *testing.T) {
	t.Setenv("FEISHU_ONCALL_DOMAIN_OWNERS_PATH", "")

	for _, tc := range []struct {
		name      string
		target    string
		cardReply func() (map[string]any, error)
	}{
		{
			name:   "patch_error_never_posts_a_new_card",
			target: "om_demo_prog_fail",
			cardReply: func() (map[string]any, error) {
				t.Fatal("unexpected fallback POST for known target")
				return nil, nil
			},
		},
		{
			name: "initial_card_error",
			cardReply: func() (map[string]any, error) {
				return nil, fmt.Errorf("simulated HTTP 500 card send failure")
			},
		},
		{
			name: "initial_card_empty_message_id",
			cardReply: func() (map[string]any, error) {
				return map[string]any{"message_id": ""}, nil
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			writeTestDomainOwners(t, dataDir)
			store, err := openOncallStore(filepath.Join(dataDir, "oncall.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()

			c, err := store.CreateCase(createCaseInput{
				ChatID:        "oc_demo_card_fail",
				RootMessageID: "om_demo_root_fail",
				Title:         "发卡失败不发@",
			})
			if err != nil {
				t.Fatal(err)
			}
			run, err := store.CreateRun(createRunInput{
				CaseID:           c.ID,
				TriggerMessageID: "om_demo_root_fail",
				TriggerSenderID:  "ou_demo_requester",
				Model:            "persona-managed",
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = store.CreatePersonaJob(createPersonaJobInput{
				CaseID: c.ID, CaseSeq: c.Seq, RunID: run.ID, ChatID: c.ChatID,
				ProgressMessageID: tc.target, Status: "dispatched",
			})
			if err != nil {
				t.Fatal(err)
			}

			textPostCalls := 0
			bot := newFeishuBot(store, extConfig{DataDir: dataDir}, nil)
			bot.botOpenID = "ou_demo_bot"
			bot.customLarkAPI = func(_ context.Context, method, apiPath string, _ map[string]string, data map[string]any) (map[string]any, error) {
				if method == "GET" && strings.HasPrefix(apiPath, "/open-apis/im/v1/messages/") {
					return fixtureMessage(apiPath, c.ChatID, ""), nil
				}

				switch {
				case method == "GET" && strings.HasSuffix(apiPath, "/members"):
					return map[string]any{
						"items": []any{
							map[string]any{"member_id": "ou_demo_alice", "name": "甲乙", "is_agent": false},
						},
						"has_more": false,
					}, nil
				case method == "POST" && strings.Contains(apiPath, "batch_get_id"):
					return map[string]any{
						"user_list": []any{
							map[string]any{"email": "alice@example.com", "user_id": "ou_demo_alice"},
						},
					}, nil
				case method == "PATCH":
					return nil, fmt.Errorf("simulated HTTP 500 patch failure")
				case method == "POST" && strings.Contains(apiPath, "/messages"):
					if strField(data, "msg_type") == "text" {
						textPostCalls++
						return map[string]any{"message_id": "om_example_unexpected_text"}, nil
					}
					return tc.cardReply()
				default:
					return map[string]any{}, nil
				}
			}

			res, err := bot.CompletePersonaInvestigation(context.Background(), c.ID, completeInvestigationInput{
				RunID:         run.ID,
				ReplyMarkdown: fmt.Sprintf("结论。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"root_cause\":\"下游异常\",\"handoff_service\":\"demo.downstream.svc\"}</ONCALL_META>", run.ID),
			})
			if err != nil {
				t.Fatalf("CompletePersonaInvestigation: %v", err)
			}
			want := "uncertain"
			if tc.target != "" {
				want = "pending"
			}
			if res.MessageID != "" || res.Delivered || res.DeliveryStatus != want || res.DeliveryError == "" || res.Attempts != 1 {
				t.Fatalf("expected unconfirmed card on send failure, got %+v", res)
			}
			if textPostCalls != 0 {
				t.Fatalf("expected 0 text POST calls when card send fails, got %d", textPostCalls)
			}
			if len(res.HandoffMentioned) != 0 {
				t.Fatalf("expected no handoff_mentioned when card send fails, got %+v", res.HandoffMentioned)
			}
			// Dedupe key must remain unconsumed so retries are not blocked.
			if !store.MarkEventProcessedOnce("handoff_mention:" + run.ID) {
				t.Fatalf("expected handoff_mention dedupe key to remain unconsumed after card failure")
			}
		})
	}
}

func TestCompleteInvestigationTriggerSenderTrustAndDirectDispatch(t *testing.T) {
	t.Setenv("FEISHU_ONCALL_DOMAIN_OWNERS_PATH", "")

	t.Run("conflicting completion input cannot override DB trigger_sender_id", func(t *testing.T) {
		dataDir := t.TempDir()
		writeTestDomainOwners(t, dataDir)
		store, err := openOncallStore(filepath.Join(dataDir, "oncall.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		c, _ := store.CreateCase(createCaseInput{ChatID: "oc_demo_conflict", RootMessageID: "om_demo_root_conflict", Title: "防覆盖测试"})
		run, _ := store.CreateRun(createRunInput{
			CaseID: c.ID, TriggerMessageID: "om_demo_root_conflict", TriggerSenderID: "ou_demo_alice", Model: "persona-managed",
		})
		_, _ = store.CreatePersonaJob(createPersonaJobInput{
			CaseID: c.ID, CaseSeq: c.Seq, RunID: run.ID, ChatID: c.ChatID, ProgressMessageID: "om_demo_card_conflict", Status: "dispatched",
		})

		replyTextContent := ""
		bot := newFeishuBot(store, extConfig{DataDir: dataDir}, nil)
		bot.botOpenID = "ou_demo_bot"
		bot.customLarkAPI = func(_ context.Context, method, apiPath string, _ map[string]string, data map[string]any) (map[string]any, error) {
			if method == "GET" && strings.HasPrefix(apiPath, "/open-apis/im/v1/messages/") {
				return fixtureMessage(apiPath, c.ChatID, ""), nil
			}

			switch {
			case method == "GET" && strings.HasSuffix(apiPath, "/members"):
				return map[string]any{
					"items": []any{
						map[string]any{"member_id": "ou_demo_alice", "name": "甲乙", "is_agent": false},
						map[string]any{"member_id": "ou_demo_bob", "name": "丙丁", "is_agent": false},
					},
					"has_more": false,
				}, nil
			case method == "POST" && strings.Contains(apiPath, "batch_get_id"):
				return map[string]any{
					"user_list": []any{
						map[string]any{"email": "alice@example.com", "user_id": "ou_demo_alice"},
						map[string]any{"email": "bob@example.com", "user_id": "ou_demo_bob"},
					},
				}, nil
			case method == "POST" && strings.Contains(apiPath, "/reply") && strField(data, "msg_type") == "text":
				replyTextContent = strField(data, "content")
				return map[string]any{"message_id": "om_demo_conflict_at"}, nil
			default:
				return map[string]any{"message_id": "om_demo_card_conflict"}, nil
			}
		}

		// Pass a conflicting trigger_sender_id in completion input; persisted ou_demo_alice must win.
		res, err := bot.CompletePersonaInvestigation(context.Background(), c.ID, completeInvestigationInput{
			RunID:           run.ID,
			ReplyMarkdown:   fmt.Sprintf("结论。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"root_cause\":\"下游异常\",\"handoff_service\":\"demo.downstream.svc\"}</ONCALL_META>", run.ID),
			TriggerSenderID: "ou_demo_spoofed_other",
		})
		if err != nil {
			t.Fatalf("CompletePersonaInvestigation: %v", err)
		}
		if len(res.HandoffMentioned) != 1 || res.HandoffMentioned[0] != "丙丁" {
			t.Fatalf("expected persisted initiator excluded and only 丙丁 mentioned, got %+v", res.HandoffMentioned)
		}
		if strings.Contains(replyTextContent, "ou_demo_alice") {
			t.Fatalf("persisted trigger sender must never be @'d: %s", replyTextContent)
		}
	})

	t.Run("mcp feishuoncall_complete ignores injected trigger_sender_id", func(t *testing.T) {
		dataDir := t.TempDir()
		writeTestDomainOwners(t, dataDir)
		store, err := openOncallStore(filepath.Join(dataDir, "oncall.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		c, _ := store.CreateCase(createCaseInput{ChatID: "oc_demo_mcp_conflict", RootMessageID: "om_demo_root_mcp", Title: "MCP防覆盖"})
		run, _ := store.CreateRun(createRunInput{
			CaseID: c.ID, TriggerMessageID: "om_demo_root_mcp", TriggerSenderID: "ou_demo_alice", Model: "persona-managed",
		})
		_, _ = store.CreatePersonaJob(createPersonaJobInput{
			CaseID: c.ID, CaseSeq: c.Seq, RunID: run.ID, ChatID: c.ChatID, ProgressMessageID: "om_demo_card_mcp", Status: "dispatched",
		})

		bot := newFeishuBot(store, extConfig{DataDir: dataDir}, nil)
		bot.botOpenID = "ou_demo_bot"
		replyTextContent := ""
		bot.customLarkAPI = func(_ context.Context, method, apiPath string, _ map[string]string, data map[string]any) (map[string]any, error) {
			if method == "GET" && strings.HasPrefix(apiPath, "/open-apis/im/v1/messages/") {
				return fixtureMessage(apiPath, c.ChatID, ""), nil
			}

			switch {
			case method == "GET" && strings.HasSuffix(apiPath, "/members"):
				return map[string]any{
					"items": []any{
						map[string]any{"member_id": "ou_demo_alice", "name": "甲乙", "is_agent": false},
						map[string]any{"member_id": "ou_demo_bob", "name": "丙丁", "is_agent": false},
					},
					"has_more": false,
				}, nil
			case method == "POST" && strings.Contains(apiPath, "batch_get_id"):
				return map[string]any{
					"user_list": []any{
						map[string]any{"email": "alice@example.com", "user_id": "ou_demo_alice"},
						map[string]any{"email": "bob@example.com", "user_id": "ou_demo_bob"},
					},
				}, nil
			case method == "POST" && strings.Contains(apiPath, "/reply") && strField(data, "msg_type") == "text":
				replyTextContent = strField(data, "content")
				return map[string]any{"message_id": "om_demo_mcp_at"}, nil
			default:
				return map[string]any{"message_id": "om_demo_card_mcp"}, nil
			}
		}

		app := newExtensionApp("诊断助手")
		defer app.close()
		app.mu.Lock()
		app.store = store
		app.bot = bot
		app.mu.Unlock()

		rawArgs, _ := json.Marshal(map[string]any{
			"case_ref":          c.ID,
			"run_id":            run.ID,
			"reply_markdown":    fmt.Sprintf("结论。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"root_cause\":\"下游异常\",\"handoff_service\":\"demo.downstream.svc\"}</ONCALL_META>", run.ID),
			"trigger_sender_id": "ou_demo_spoofed_mcp",
		})
		res, err := app.mcpDo(context.Background(), wire.MCPToolDoParams{RequestID: "approved_52559",
			Contribution: "feishuoncall_complete",
			Args:         rawArgs,
		})
		if err != nil {
			t.Fatalf("mcpDo feishuoncall_complete: %v", err)
		}
		if strings.Contains(replyTextContent, "ou_demo_alice") || !strings.Contains(replyTextContent, "ou_demo_bob") {
			t.Fatalf("expected only ou_demo_bob mentioned, got text=%q resp=%s", replyTextContent, res.Text)
		}
	})

	t.Run("missing trusted trigger_sender_id degrades to card hint only with zero real @", func(t *testing.T) {
		dataDir := t.TempDir()
		writeTestDomainOwners(t, dataDir)
		store, err := openOncallStore(filepath.Join(dataDir, "oncall.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		c, _ := store.CreateCase(createCaseInput{ChatID: "oc_demo_no_trig", RootMessageID: "om_demo_root_notrig", Title: "无触发者身份降级"})
		// No TriggerSenderID persisted in DB and none in memory.
		run, _ := store.CreateRun(createRunInput{
			CaseID: c.ID, TriggerMessageID: "om_demo_root_notrig", Model: "persona-managed",
		})
		_, _ = store.CreatePersonaJob(createPersonaJobInput{
			CaseID: c.ID, CaseSeq: c.Seq, RunID: run.ID, ChatID: c.ChatID, ProgressMessageID: "om_demo_card_notrig", Status: "dispatched",
		})

		patchedCard := ""
		bot := newFeishuBot(store, extConfig{DataDir: dataDir}, nil)
		bot.customLarkAPI = func(_ context.Context, method, apiPath string, _ map[string]string, data map[string]any) (map[string]any, error) {
			if method == "GET" && strings.HasPrefix(apiPath, "/open-apis/im/v1/messages/") {
				return fixtureMessage(apiPath, c.ChatID, ""), nil
			}

			if strings.Contains(apiPath, "/members") || strings.Contains(apiPath, "batch_get_id") || (method == "POST" && strField(data, "msg_type") == "text") {
				t.Fatalf("must not call member/contact/text-@ APIs without trusted trigger sender: %s %s", method, apiPath)
			}
			if method == "PATCH" {
				patchedCard = strField(data, "content")
			}
			return map[string]any{"message_id": "om_demo_card_notrig"}, nil
		}

		// Even if an untrusted TriggerSenderID is passed at completion time, it must be ignored and degraded.
		res, err := bot.CompletePersonaInvestigation(context.Background(), c.ID, completeInvestigationInput{
			RunID:           run.ID,
			ReplyMarkdown:   fmt.Sprintf("结论。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"root_cause\":\"下游异常\",\"handoff_service\":\"demo.downstream.svc\"}</ONCALL_META>", run.ID),
			TriggerSenderID: "ou_demo_untrusted_override",
		})
		if err != nil {
			t.Fatalf("CompletePersonaInvestigation: %v", err)
		}
		if len(res.HandoffMentioned) != 0 {
			t.Fatalf("expected 0 real mentions without trusted trigger sender, got %+v", res.HandoffMentioned)
		}
		if len(res.HandoffSuggested) != 2 || res.HandoffSuggested[0] != "甲乙" || res.HandoffSuggested[1] != "丙丁" {
			t.Fatalf("expected card-only suggestions, got %+v", res.HandoffSuggested)
		}
		if !strings.Contains(patchedCard, "建议协同") || !strings.Contains(patchedCard, "甲乙") {
			t.Fatalf("expected suggestion hint in card, got: %s", patchedCard)
		}
	})

	t.Run("direct dispatch persists trigger_sender_id and excludes initiator", func(t *testing.T) {
		dataDir := t.TempDir()
		writeTestDomainOwners(t, dataDir)
		store, err := openOncallStore(filepath.Join(dataDir, "oncall.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		replyTextContent := ""
		bot := newFeishuBot(store, extConfig{DataDir: dataDir, GroupMessagesOnly: true}, nil)
		bot.botOpenID = "ou_demo_bot"
		bot.customLarkAPI = func(_ context.Context, method, apiPath string, _ map[string]string, data map[string]any) (map[string]any, error) {
			if method == "GET" && strings.HasPrefix(apiPath, "/open-apis/im/v1/messages/") {
				return fixtureMessage(apiPath, "oc_demo_direct", ""), nil
			}

			switch {
			case method == "GET" && apiPath == "/open-apis/im/v1/chats/oc_demo_direct":
				return map[string]any{"name": "直派测试群", "chat_mode": "group"}, nil
			case method == "GET" && strings.HasSuffix(apiPath, "/members"):
				return map[string]any{
					"items": []any{
						map[string]any{"member_id": "ou_demo_alice", "name": "甲乙", "is_agent": false},
						map[string]any{"member_id": "ou_demo_bob", "name": "丙丁", "is_agent": false},
					},
					"has_more": false,
				}, nil
			case method == "POST" && strings.Contains(apiPath, "batch_get_id"):
				return map[string]any{
					"user_list": []any{
						map[string]any{"email": "alice@example.com", "user_id": "ou_demo_alice"},
						map[string]any{"email": "bob@example.com", "user_id": "ou_demo_bob"},
					},
				}, nil
			case method == "POST" && strings.Contains(apiPath, "/reply") && strField(data, "msg_type") == "text":
				replyTextContent = strField(data, "content")
				return map[string]any{"message_id": "om_demo_direct_at"}, nil
			default:
				return map[string]any{"message_id": "om_demo_direct_card"}, nil
			}
		}

		skipEv := true
		disp, err := bot.DispatchExternalTrigger(context.Background(), oncallDispatchReq{
			ChatID:           "oc_demo_direct",
			MessageID:        "om_demo_direct_msg",
			SenderName:       "甲乙",
			TriggerSenderID:  "ou_demo_alice",
			Text:             "请排查下游限流",
			SkipPersonaEvent: &skipEv,
		})
		if err != nil {
			t.Fatalf("DispatchExternalTrigger: %v", err)
		}
		persisted, err := store.GetRun(disp.RunID)
		if err != nil || persisted == nil || persisted.TriggerSenderID != "ou_demo_alice" {
			t.Fatalf("expected direct dispatch to persist trigger_sender_id, got %+v err=%v", persisted, err)
		}

		res, err := bot.CompletePersonaInvestigation(context.Background(), disp.CaseID, completeInvestigationInput{
			RunID:         disp.RunID,
			ReplyMarkdown: fmt.Sprintf("结论。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"root_cause\":\"下游异常\",\"handoff_service\":\"demo.downstream.svc\"}</ONCALL_META>", disp.RunID),
		})
		if err != nil {
			t.Fatalf("CompletePersonaInvestigation: %v", err)
		}
		if len(res.HandoffMentioned) != 1 || res.HandoffMentioned[0] != "丙丁" {
			t.Fatalf("expected only 丙丁 mentioned after direct dispatch, got %+v", res.HandoffMentioned)
		}
		if strings.Contains(replyTextContent, "ou_demo_alice") {
			t.Fatalf("direct dispatch initiator must not be @'d: %s", replyTextContent)
		}
	})
}

func TestHandoffTruncatedLargeGroupDisablesNameFallback(t *testing.T) {
	t.Setenv("FEISHU_ONCALL_DOMAIN_OWNERS_PATH", "")

	t.Run("listChatMembers flags truncated=true when has_more remains true after 5 pages", func(t *testing.T) {
		store, err := openOncallStore(filepath.Join(t.TempDir(), "oncall.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		bot := newFeishuBot(store, extConfig{DataDir: t.TempDir()}, nil)
		pages := 0
		bot.customLarkAPI = func(_ context.Context, method, apiPath string, _ map[string]string, _ map[string]any) (map[string]any, error) {
			pages++
			items := make([]any, 0, chatMemberPageSize)
			for i := 0; i < chatMemberPageSize; i++ {
				items = append(items, map[string]any{
					"member_id": fmt.Sprintf("ou_demo_p%d_%d", pages, i),
					"name":      fmt.Sprintf("成员_%d_%d", pages, i),
					"is_agent":  false,
				})
			}
			return map[string]any{
				"items":      items,
				"has_more":   true,
				"page_token": fmt.Sprintf("example_page_%d", pages+1),
			}, nil
		}

		members, truncated, err := bot.listChatMembers(context.Background(), "oc_demo_huge_group")
		if err != nil {
			t.Fatalf("listChatMembers: %v", err)
		}
		if pages != maxChatMemberPages || len(members) != maxChatMembersCap || !truncated {
			t.Fatalf("expected pages=%d len=%d truncated=true, got pages=%d len=%d truncated=%v",
				maxChatMemberPages, maxChatMembersCap, pages, len(members), truncated)
		}
	})

	t.Run("truncated group omits all mentions including exact email matches", func(t *testing.T) {
		dataDir := t.TempDir()
		writeTestDomainOwners(t, dataDir)
		store, err := openOncallStore(filepath.Join(dataDir, "oncall.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		c, _ := store.CreateCase(createCaseInput{ChatID: "oc_demo_large_501", RootMessageID: "om_demo_large_root", Title: "超500人大群"})
		run, _ := store.CreateRun(createRunInput{
			CaseID: c.ID, TriggerMessageID: "om_demo_large_root", TriggerSenderID: "ou_demo_requester", Model: "persona-managed",
		})
		_, _ = store.CreatePersonaJob(createPersonaJobInput{
			CaseID: c.ID, CaseSeq: c.Seq, RunID: run.ID, ChatID: c.ChatID, ProgressMessageID: "om_demo_large_card", Status: "dispatched",
		})

		page := 0
		replyTextContent := ""
		bot := newFeishuBot(store, extConfig{DataDir: dataDir}, nil)
		bot.botOpenID = "ou_demo_bot"
		bot.customLarkAPI = func(_ context.Context, method, apiPath string, _ map[string]string, data map[string]any) (map[string]any, error) {
			if method == "GET" && strings.HasPrefix(apiPath, "/open-apis/im/v1/messages/") {
				return fixtureMessage(apiPath, c.ChatID, ""), nil
			}

			switch {
			case method == "GET" && strings.HasSuffix(apiPath, "/members"):
				page++
				items := make([]any, 0, chatMemberPageSize)
				for i := 0; i < chatMemberPageSize; i++ {
					oid := fmt.Sprintf("ou_demo_m_%d_%d", page, i)
					name := fmt.Sprintf("群成员_%d_%d", page, i)
					if page == 1 && i == 0 {
						oid, name = "ou_demo_alice", "甲乙"
					}
					if page == 1 && i == 1 {
						oid, name = "ou_demo_bob", "丙丁"
					}
					items = append(items, map[string]any{"member_id": oid, "name": name, "is_agent": false})
				}
				return map[string]any{
					"items":      items,
					"has_more":   true,
					"page_token": fmt.Sprintf("example_page_%d", page+1),
				}, nil
			case method == "POST" && strings.Contains(apiPath, "batch_get_id"):

				return map[string]any{
					"user_list": []any{
						map[string]any{"email": "alice@example.com", "user_id": "ou_demo_alice"},
						map[string]any{"email": "bob@example.com"},
						map[string]any{"email": "carol@example.com", "user_id": "ou_demo_carol_page6"},
					},
				}, nil
			case method == "POST" && strings.Contains(apiPath, "/reply") && strField(data, "msg_type") == "text":
				replyTextContent = strField(data, "content")
				return map[string]any{"message_id": "om_demo_large_at"}, nil
			default:
				return map[string]any{"message_id": "om_demo_large_card"}, nil
			}
		}

		res, err := bot.CompletePersonaInvestigation(context.Background(), c.ID, completeInvestigationInput{
			RunID:         run.ID,
			ReplyMarkdown: fmt.Sprintf("结论。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"root_cause\":\"下游异常\",\"handoff_service\":\"demo.downstream.svc\",\"handoff_targets\":[\"甲乙\",\"丙丁\",\"戊己\"]}</ONCALL_META>", run.ID),
		})
		if err != nil {
			t.Fatalf("CompletePersonaInvestigation: %v", err)
		}
		if page != maxChatMemberPages {
			t.Fatalf("expected exactly %d member pages fetched, got %d", maxChatMemberPages, page)
		}
		if len(res.HandoffMentioned) != 0 || replyTextContent != "" {
			t.Fatalf("mentions without complete membership: %+v", res.HandoffMentioned)
		}
		if strings.Contains(replyTextContent, "ou_demo_bob") || strings.Contains(replyTextContent, "ou_demo_carol_page6") {
			t.Fatalf("truncated group must not mention name-fallback or unconfirmed member: %s", replyTextContent)
		}
		if strings.Join(res.HandoffSuggested, ",") != "甲乙,丙丁,戊己" {
			t.Fatalf("expected suggestions only: %+v", res.HandoffSuggested)
		}
	})
}

func TestHandoffRedactedErrorLogging(t *testing.T) {
	t.Setenv("FEISHU_ONCALL_DOMAIN_OWNERS_PATH", "")

	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origOut)

	dataDir := t.TempDir()
	writeTestDomainOwners(t, dataDir)
	store, err := openOncallStore(filepath.Join(dataDir, "oncall.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	secretChatID := "oc_example_secret_chat_999"
	secretStderr := "RAW_STDERR_SECRET_TOKEN=example_value email=alice@example.com https://internal.example.com/api?token=example_leak"

	// 1. listChatMembers failure must log case, run, stage, and HTTP/Lark code without chat_id or raw stderr.
	c1, _ := store.CreateCase(createCaseInput{ChatID: secretChatID, RootMessageID: "om_demo_log_1", Title: "脱敏测试1"})
	r1, _ := store.CreateRun(createRunInput{CaseID: c1.ID, TriggerMessageID: "om_demo_log_1", TriggerSenderID: "ou_demo_requester", Model: "persona-managed"})
	_, _ = store.CreatePersonaJob(createPersonaJobInput{CaseID: c1.ID, CaseSeq: c1.Seq, RunID: r1.ID, ChatID: c1.ChatID, ProgressMessageID: "om_demo_log_card_1", Status: "dispatched"})

	bot := newFeishuBot(store, extConfig{DataDir: dataDir}, nil)
	bot.customLarkAPI = func(_ context.Context, method, apiPath string, _ map[string]string, _ map[string]any) (map[string]any, error) {
		if method == "GET" && strings.HasPrefix(apiPath, "/open-apis/im/v1/messages/") {
			return fixtureMessage(apiPath, secretChatID, ""), nil
		}

		if method == "GET" && strings.HasSuffix(apiPath, "/members") {
			return nil, fmt.Errorf("lark-cli api GET /open-apis/im/v1/chats/%s/members failed: exit status 1 (HTTP 403 {\"code\":12345,\"msg\":%q})", secretChatID, secretStderr)
		}
		return map[string]any{"message_id": "om_demo_log_card_1"}, nil
	}
	if _, err := bot.CompletePersonaInvestigation(context.Background(), c1.ID, completeInvestigationInput{
		RunID:         r1.ID,
		ReplyMarkdown: fmt.Sprintf("结论。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"root_cause\":\"下游异常\",\"handoff_service\":\"demo.downstream.svc\"}</ONCALL_META>", r1.ID),
	}); err != nil {
		t.Fatalf("case 1 complete: %v", err)
	}

	// 2. batchGetOpenIDsByEmail + replyText failures must also redact chat_id and raw CLI stderr.
	c2, _ := store.CreateCase(createCaseInput{ChatID: secretChatID, RootMessageID: "om_demo_log_2", Title: "脱敏测试2"})
	r2, _ := store.CreateRun(createRunInput{CaseID: c2.ID, TriggerMessageID: "om_demo_log_2", TriggerSenderID: "ou_demo_requester", Model: "persona-managed"})
	_, _ = store.CreatePersonaJob(createPersonaJobInput{CaseID: c2.ID, CaseSeq: c2.Seq, RunID: r2.ID, ChatID: c2.ChatID, ProgressMessageID: "om_demo_log_card_2", Status: "dispatched"})

	bot.customLarkAPI = func(_ context.Context, method, apiPath string, _ map[string]string, data map[string]any) (map[string]any, error) {
		if method == "GET" && strings.HasPrefix(apiPath, "/open-apis/im/v1/messages/") {
			return fixtureMessage(apiPath, secretChatID, ""), nil
		}

		switch {
		case method == "GET" && strings.HasSuffix(apiPath, "/members"):
			return map[string]any{
				"items":    []any{map[string]any{"member_id": "ou_demo_alice", "name": "甲乙", "is_agent": false}},
				"has_more": false,
			}, nil
		case method == "POST" && strings.Contains(apiPath, "batch_get_id"):
			return nil, fmt.Errorf("lark-cli api POST /open-apis/contact/v3/users/batch_get_id failed: HTTP 429 (%s)", secretStderr)
		case method == "POST" && strings.Contains(apiPath, "/reply") && strField(data, "msg_type") == "text":
			return nil, fmt.Errorf("lark-cli api POST reply failed: HTTP 500 (%s)", secretStderr)
		default:
			return map[string]any{"message_id": "om_demo_log_card_2"}, nil
		}
	}
	if _, err := bot.CompletePersonaInvestigation(context.Background(), c2.ID, completeInvestigationInput{
		RunID:         r2.ID,
		ReplyMarkdown: fmt.Sprintf("结论。\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"root_cause\":\"下游异常\",\"handoff_service\":\"demo.downstream.svc\"}</ONCALL_META>", r2.ID),
	}); err != nil {
		t.Fatalf("case 2 complete: %v", err)
	}

	logged := logBuf.String()
	for _, want := range []string{
		fmt.Sprintf("case=#%d run=%s stage=list_chat_members reason=http_403:lark_code_12345", c1.Seq, r1.ID),
		fmt.Sprintf("case=#%d run=%s stage=batch_get_id reason=http_429", c2.Seq, r2.ID),
		fmt.Sprintf("case=#%d run=%s stage=reply_text reason=http_500", c2.Seq, r2.ID),
	} {
		if !strings.Contains(logged, want) {
			t.Fatalf("expected redacted log %q, got:\n%s", want, logged)
		}
	}
	for _, forbidden := range []string{secretChatID, "RAW_STDERR_SECRET_TOKEN", "example_value", "alice@example.com", "internal.example.com", "token=example_leak"} {
		if strings.Contains(logged, forbidden) {
			t.Fatalf("redacted handoff log leaked %q:\n%s", forbidden, logged)
		}
	}
}
