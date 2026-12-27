package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestOwnerApprovalAndExternalReads(t *testing.T) {
	var m wire.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	writes := map[string][]string{
		"feishuoncall_dispatch":            {"text", "title", "severity", "sender_name"},
		"feishuoncall_invite_and_dispatch": {"text", "title", "severity", "sender_name"},
		"feishuoncall_reply":               {"text", "title", "mention_names[]", "mention_open_ids[]"},
		"feishuoncall_complete":            {"reply_markdown", "error", "sender_name"},
	}
	reads := map[string]bool{"feishuoncall_report": true, "feishuoncall_cases": true}
	b, c, r := deliveryFixture(t, "om_progress")
	a := newExtensionApp("demo")
	a.bot, a.store = b, b.store
	var sent atomic.Int32
	b.customLarkAPI = func(_ context.Context, method, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
		if method != "GET" {
			sent.Add(1)
		}
		if filepath.Base(path) == "om_new" {
			return fixtureMessage(path, c.ChatID, "omt_new"), nil
		}
		return fixtureMessage(path, c.ChatID, c.ThreadID), nil
	}
	for _, tool := range m.Contributes.McpTools {
		name := string(tool.ID)
		if reads[name] {
			if !tool.ExternalData || tool.Agents || tool.Access != "read" {
				t.Fatalf("unsafe history declaration: %s", name)
			}
			delete(reads, name)
		}
		fields, ok := writes[name]
		if !ok {
			continue
		}
		if tool.Audience != "human_external" || tool.Sensitivity != "outward" || tool.Access != "write" || tool.Agents {
			t.Fatalf("not owner-gated: %s", name)
		}
		for _, field := range fields {
			if !slices.Contains(tool.VisibleTextFields, field) {
				t.Fatalf("missing %s in %s", field, name)
			}
		}
		raw := wire.MCPToolArguments(`{"chat_id":"oc_demo","thread_id":"omt_new","text":"queue delayed","title":"Update","message_id":"om_new"}`)
		want := []string{"oc_demo", "omt_new", "om_new", "Update", "queue delayed"}
		switch name {
		case "feishuoncall_reply":
			want = append(want, "in_thread=true")
			raw = wire.MCPToolArguments(`{"chat_id":"oc_demo","thread_id":"omt_new","reply_to_message_id":"om_new","title":"Update","text":"queue delayed"}`)
		case "feishuoncall_complete":
			raw = wire.MCPToolArguments(fmt.Sprintf(`{"case_ref":%q,"run_id":%q,"error":"queue paused"}`, c.ID, r.ID))
			want = []string{"oc_demo", "omt_demo", "om_demo_root", "om_progress", "queue paused", c.Title}
		}
		desc, err := a.mcpDescribe(t.Context(), wire.MCPToolCallParams{Contribution: tool.ID, Args: raw})
		if err != nil {
			t.Fatal(name, err)
		}
		for _, s := range want {
			if !strings.Contains(desc.Summary, s) {
				t.Fatalf("missing %s in %s", s, desc.Summary)
			}
		}
		if _, err := a.mcpCall(t.Context(), wire.MCPToolCallParams{Contribution: tool.ID, Args: raw}); err == nil {
			t.Fatalf("read invoked %s", name)
		}
		if _, err := a.mcpDo(t.Context(), wire.MCPToolDoParams{Contribution: tool.ID, Args: raw}); err == nil {
			t.Fatalf("missing hub request accepted: %s", name)
		}
		if _, err := a.executeTool(t.Context(), name, json.RawMessage(raw)); err == nil {
			t.Fatalf("socket executed %s", name)
		}
		delete(writes, name)
	}
	if sent.Load() != 0 || len(writes)+len(reads) != 0 {
		t.Fatal("unexpected writes or missing declarations", sent.Load(), writes, reads)
	}
}

func TestUnverifiedMessageNeverLeavesChat(t *testing.T) {
	for _, mode := range []string{"other chat", "other topic", "unknown", "ambiguous", "wrong message", "missing topic", "missing group", "deleted"} {
		t.Run(mode, func(t *testing.T) {
			b := routingBot(t)
			var writes atomic.Int32
			b.customLarkAPI = func(_ context.Context, method, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
				if method != "GET" {
					writes.Add(1)
					return nil, errors.New("unexpected send")
				}
				if strings.Contains(path, "/chats/") {
					return map[string]any{"chat_mode": "group"}, nil
				}
				data := fixtureMessage(path, "oc_demo", "omt_demo")
				if filepath.Base(path) == "om_allowed" {
					return data, nil
				}
				row := data["items"].([]any)[0].(map[string]any)
				switch mode {
				case "other chat":
					row["chat_id"] = "oc_other"
				case "other topic":
					row["thread_id"] = "omt_other"
				case "unknown":
					return nil, errors.New("offline")
				case "ambiguous":
					data["items"] = []any{row, row}
				case "wrong message":
					row["message_id"] = "om_other"
				case "missing topic":
					delete(row, "thread_id")
				case "missing group":
					delete(row, "chat_id")
				case "deleted":
					row["deleted"] = true
				}
				return data, nil
			}
			for _, format := range []string{"text", "markdown_card"} {
				a := oncallReplyReq{ChatID: "oc_demo", ThreadID: "omt_demo", ReplyToMessageID: "om_denied", ReplyInThread: true, Text: "status", Format: format}
				if _, err := b.SendLightweightReply(t.Context(), a); !errors.Is(err, errDestination) {
					t.Fatal("reply not blocked", err)
				}
				raw, _ := json.Marshal(a)
				if _, err := b.outwardSummary(t.Context(), "feishuoncall_reply", raw); err == nil {
					t.Fatal("unverified preview")
				}
			}
			for _, ids := range [][3]string{{"om_denied"}, {"om_allowed", "om_denied"}, {"om_allowed", "", "om_denied"}} {
				if _, err := b.DispatchExternalTrigger(t.Context(), oncallDispatchReq{ChatID: "oc_demo", ThreadID: "omt_demo", MessageID: ids[0], ParentID: ids[1], RootID: ids[2], Text: "queue"}); !errors.Is(err, errDestination) {
					t.Fatal("dispatch not blocked", err)
				}
			}
			if count, _, _ := b.store.CountCases(); count != 0 || writes.Load() != 0 {
				t.Fatal(count, writes.Load())
			}
		})
	}
}

func TestRecoveryRechecksEveryStoredDestination(t *testing.T) {
	for _, target := range []string{"", "om_card"} {
		for _, bad := range []string{"om_demo_root", target} {
			if bad == "" {
				continue
			}
			t.Run(target+"_"+bad, func(t *testing.T) {
				b, c, r := deliveryFixture(t, target)
				r.Status = "completed"
				r.OutputText = "reviewed"
				if _, _, err := b.store.finishRun(*c, *r, parsedOncallMeta{}, casePatch{}); err != nil {
					t.Fatal(err)
				}
				if err := b.store.Close(); err != nil {
					t.Fatal(err)
				}
				store, err := openOncallStore(b.cfg.DBPath())
				if err != nil {
					t.Fatal(err)
				}
				defer store.Close()
				next := newFeishuBot(store, b.cfg, nil)
				next.nowFn = func() time.Time { return time.Now().Add(time.Minute) }
				var writes int
				next.customLarkAPI = func(_ context.Context, method, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
					if method != "GET" {
						writes++
					}
					if filepath.Base(path) == bad {
						return fixtureMessage(path, c.ChatID, "omt_other"), nil
					}
					return fixtureMessage(path, c.ChatID, c.ThreadID), nil
				}
				next.retryPendingDeliveries(t.Context())
				res, err := next.deliveryResult(*c, r.ID)
				if err != nil || writes != 0 || res.Delivered || res.DeliveryStatus != "failed" || res.DeliveryError != "destination_unavailable" {
					t.Fatal(writes, res, err)
				}
			})
		}
	}
}

func TestLightReplyChecksFinalFieldsAndMembership(t *testing.T) {
	b := routingBot(t)
	var writes []string
	b.customLarkAPI = func(_ context.Context, method, path string, _ map[string]string, data map[string]any) (map[string]any, error) {
		if method != "GET" {
			writes = append(writes, fmt.Sprint(data))
			return map[string]any{"message_id": "om_demo"}, nil
		}
		if strings.HasSuffix(path, "/members") {
			return map[string]any{"items": []any{map[string]any{"member_id": "ou_guest", "name": "Guest"}}, "has_more": true}, nil
		}
		return map[string]any{"chat_mode": "group"}, nil
	}
	for _, secret := range []string{`{"token":"example_value"}`, `{"password":"example value"}`, `{"client_secret":"test_value"}`, `{"authorization":"example"}`, `{"api_key":"demo_unsafe"}`, `/home/demo/private`, `{"to\u006ben":"example_value"}`} {
		for _, format := range []string{"text", "markdown_card"} {
			for _, pair := range [][2]string{{"title", secret}, {secret, "body"}} {
				if _, err := b.SendLightweightReply(t.Context(), oncallReplyReq{ChatID: "oc_demo", Title: pair[0], Text: pair[1], Format: format}); err == nil {
					t.Fatalf("unsafe %s accepted", format)
				}
			}
		}
		if _, err := validateReviewedReport("", secret, parsedOncallMeta{}); err == nil {
			t.Error("unsafe failure accepted")
		}
	}
	if len(writes) != 0 {
		t.Fatal("outbound privacy failure")
	}
	for _, format := range []string{"text", "markdown_card"} {
		out, err := b.SendLightweightReply(t.Context(), oncallReplyReq{ChatID: "oc_demo", Text: `{"token":"***"} <at id="ou_outside"></at> status`, Format: format, MentionOpenIDs: []string{"ou_guest"}})
		if err != nil || len(out.Mentions) != 0 || len(out.MentionWarnings) == 0 {
			t.Fatal(out, err)
		}
	}
	if len(writes) != 2 || strings.Contains(strings.Join(writes, ""), "ou_") {
		t.Fatal("unverified mention")
	}
}

func TestHistoryHonorsCurrentScope(t *testing.T) {
	b, c, r := deliveryFixture(t, "om_card")
	a := newExtensionApp("test")
	a.bot, a.store = b, b.store
	if err := b.store.RecordChatType(c.ChatID, "group"); err != nil {
		t.Fatal(err)
	}
	other, err := b.store.CreateCase(createCaseInput{ChatID: "oc_other", Title: "private history"})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.store.RecordChatType(other.ChatID, "group"); err != nil {
		t.Fatal(err)
	}
	b.allowedChatIDs = map[string]bool{c.ChatID: true}
	query := func(tool, raw, caller string) (string, error) {
		res, err := a.mcpCall(t.Context(), wire.MCPToolCallParams{Contribution: wire.MCPToolName("feishuoncall_" + tool), Args: wire.MCPToolArguments(raw), ConversationID: wire.ConnectorConversationID(caller)})
		return res.Text, err
	}
	if text, err := query("cases", `{"include_report":true}`, "main"); err != nil || strings.Contains(text, other.Title) || !strings.Contains(text, c.Title) {
		t.Fatal(text, err)
	}
	if text, err := query("cases", `{"chat_id":"oc_other"}`, "main"); err != nil || strings.Contains(text, c.Title) || strings.Contains(text, other.Title) {
		t.Fatal(text, err)
	}
	if _, err := b.store.db.Exec("UPDATE persona_jobs SET persona_session_id='worker' WHERE run_id=?", r.ID); err != nil {
		t.Fatal(err)
	}
	for _, caller := range []string{"", " ", "worker"} {
		if _, err := query("cases", "{}", caller); err == nil {
			t.Fatal("unidentified or bound worker enumerated history")
		}
		if _, err := query("report", fmt.Sprintf(`{"case_ref":%q}`, c.ID), caller); err == nil {
			t.Fatal("unidentified or bound worker read report")
		}
	}
	for _, run := range []string{"", r.ID} {
		raw := fmt.Sprintf(`{"case_ref":%q,"run_id":%q}`, c.ID, run)
		if _, err := query("report", raw, "main"); err != nil {
			t.Fatal(err)
		}
		if _, err := query("report", raw, "worker"); err == nil {
			t.Fatal("worker read report")
		}
		b.blockedChatIDs[c.ChatID] = true
		if _, err := query("report", raw, "main"); err == nil {
			t.Fatal("read blocked report")
		}
		delete(b.blockedChatIDs, c.ChatID)
	}
}

func TestPreviewUsesExistingTitleAndEvidenceFailure(t *testing.T) {
	b, c, r := deliveryFixture(t, "om_progress")
	b.customLarkAPI = func(_ context.Context, method, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
		if method != "GET" {
			t.Fatal("preview attempted a write")
		}
		return fixtureMessage(path, c.ChatID, c.ThreadID), nil
	}
	args, _ := json.Marshal(oncallDispatchReq{CaseRef: c.ID, ChatID: c.ChatID, ThreadID: c.ThreadID, Title: "unused title", Text: "next check"})
	desc, err := b.outwardSummary(t.Context(), "feishuoncall_dispatch", args)
	if err != nil || !strings.Contains(desc, c.Title) || strings.Contains(desc, "unused title") || !strings.Contains(desc, c.RootMessageID) {
		t.Fatal(desc, err)
	}
	args, _ = json.Marshal(map[string]string{"case_ref": c.ID, "run_id": r.ID, "reply_markdown": `Query failed. <ONCALL_META>{"kind":"blocked"}</ONCALL_META>`})
	desc, err = b.outwardSummary(t.Context(), "feishuoncall_complete", args)
	if err != nil || !strings.Contains(desc, "关键证据未取得") || !strings.Contains(desc, "Query failed.") {
		t.Fatal(desc, err)
	}
}
