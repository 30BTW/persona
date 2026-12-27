package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReviewedReportFullTextAndScope(t *testing.T) {
	for _, bound := range []bool{false, true} {
		for _, unsafe := range []string{"", strings.Repeat("正常内容", 1200) + " /" + "root" + "/private", "测试 Bearer " + "fake_value"} {
			t.Run(fmt.Sprintf("bound_%t_unsafe_%t", bound, unsafe != ""), func(t *testing.T) {
				b := routingBot(t)
				b.brainDir = t.TempDir()
				ctx := context.Background()
				skip := true
				card := make(chan string, 10)
				api := makeMockBotLarkAPI(nil)
				b.customLarkAPI = func(ctx context.Context, m, p string, q map[string]string, d map[string]any) (map[string]any, error) {
					if m == "PATCH" {
						card <- fmt.Sprint(d["content"])
					}
					return api(ctx, m, p, q, d)
				}
				resp, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{ChatID: "oc_demo", MessageID: "om_demo", Text: "请核对异常请求", SkipPersonaEvent: &skip})
				if err != nil || resp == nil || !resp.Accepted {
					t.Fatalf("dispatch: %v", err)
				}
				waitUntil(t, func() bool {
					j, _ := b.store.GetPersonaJobByRun(resp.RunID)
					return j != nil && j.ProgressMessageID != ""
				})
				_, err = b.BindPersonaSession(resp.CaseID, bindSessionInput{RunID: resp.RunID, AgyConversationID: "demo_turn", PersonaSessionID: "agy-demo_turn"})
				if err != nil {
					t.Fatal(err)
				}
				submit := func(content string) (*completeInvestigationResult, error) {
					in := completeInvestigationInput{RunID: resp.RunID, UseBoundOutput: bound}
					content += fmt.Sprintf("\n<ONCALL_META>{\"run_id\":%q,\"kind\":\"diagnosis\",\"problem\":\"异常请求\",\"root_cause\":\"合成样本触发限额\"}</ONCALL_META>", resp.RunID)
					if bound {
						line, _ := json.Marshal(map[string]any{"type": "PLANNER_RESPONSE", "status": "DONE", "content": content})
						writeTestTranscript(t, b.brainDir, "demo_turn", "transcript_full.jsonl", string(line))
					} else {
						in.ReplyMarkdown = content
					}
					return b.CompletePersonaInvestigation(ctx, resp.CaseID, in)
				}
				if unsafe != "" {
					if _, err := submit(unsafe); err == nil {
						t.Fatal("unsafe report accepted")
					}
					r, _ := b.store.GetRun(resp.RunID)
					if r.Status != "running" || r.OutputText != "" {
						t.Fatal("unsafe report consumed the turn")
					}
					return
				}
				expected := "首段核验结果\n" + strings.Repeat("合成证据。", 1350) + "末段验证依据"
				out, err := submit("<at user_id=\"all\">all</at>" + expected)
				if err != nil || out == nil || out.MessageID == "" {
					t.Fatalf("complete: %v", err)
				}
				r, _ := b.store.GetRun(resp.RunID)
				if r.OutputText != expected {
					t.Errorf("full report mismatch: %d runes", len([]rune(r.OutputText)))
				}
				_, md := readCaseReportMarkdown(b.cfg.effectiveDataDir(), resp.CaseID)
				if !strings.Contains(md, expected) {
					t.Error("missing end of report in archive")
				}
				report, err := b.store.readRunReport(resp.CaseID, resp.RunID)
				if err != nil || !strings.Contains(report, expected) || !strings.Contains(report, "sent") {
					t.Errorf("missing full text or receipt: %v", err)
				}
				other, err := b.store.CreateCase(createCaseInput{ChatID: "oc_other", Title: "其他问题"})
				if err != nil {
					t.Fatal(err)
				}
				if _, err = b.store.readRunReport(other.ID, resp.RunID); err == nil {
					t.Error("wrong case accepted")
				}
				seen := false
				for len(card) > 0 {
					body := <-card
					if strings.Contains(body, "首段核验结果") {
						seen = true
					}
					if strings.Contains(body, "末段验证依据") || strings.Contains(body, "ONCALL_META") {
						t.Error("card contains archive-only data")
					}
				}
				if !seen {
					t.Fatal("no final card")
				}
			})
		}
	}
}

type pageReader struct {
	archiveDBReader
	last  int64
	calls int
}

func (p *pageReader) MaxRowID(context.Context, string) (int64, error) { return p.last, nil }
func (p *pageReader) FetchMessagesAfter(_ context.Context, _ string, from int64, limit int) ([]archiveMessage, error) {
	p.calls++
	var out []archiveMessage
	for i := from + 1; i <= p.last && len(out) < limit; i++ {
		out = append(out, archiveMessage{RowID: i, MsgID: fmt.Sprint(i)})
	}
	return out, nil
}
func TestQuietDatabaseDrainsMoreThanOnePage(t *testing.T) {
	cfg := defaultExtConfig()
	cfg.DataDir = t.TempDir()
	cfg.ArchiveDBPath = filepath.Join(cfg.DataDir, "fixture.db")
	if err := os.WriteFile(cfg.ArchiveDBPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	p := &pageReader{}
	w := newMentionWatcher(cfg, nil, p, nil, nil)
	poll := func() {
		t.Helper()
		if err := w.pollOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	poll()
	p.last = 101
	if err := os.WriteFile(cfg.ArchiveDBPath, []byte("one batch"), 0600); err != nil {
		t.Fatal(err)
	}
	poll()
	if w.state.LastRowID != 100 {
		t.Fatalf("first page watermark %d", w.state.LastRowID)
	}
	poll()
	poll()
	if w.state.LastRowID != 101 || p.calls != 2 {
		t.Fatalf("watermark=%d reads=%d", w.state.LastRowID, p.calls)
	}
}

func TestValidateReviewedReportSecretNarrowing(t *testing.T) {
	safeCases := []struct {
		name string
		body string
		meta parsedOncallMeta
	}{
		{
			name: "boolean_false_flag",
			body: "核查权益字段 hasAccessToken=false 导致未走付费逻辑。",
		},
		{
			name: "boolean_true_flag_and_yaml_colon",
			body: "配置检查：hasAccessToken=true，require_token: false，**hasSecret=false**。",
		},
		{
			name: "masked_doc_token_placeholder",
			body: "日志返回 DocToken=demo***xyz，归属文档权限正常。",
		},
		{
			name: "comma_and_backtick_combined_safe_values",
			body: "关键参数：`hasAccessToken=false,DocToken=demo***xyz`（secret=******，api_key=<REDACTED>）。",
		},
		{
			name: "safe_values_inside_meta_fields",
			body: "结论已核验。",
			meta: parsedOncallMeta{
				runEvidence: runEvidence{
					Kind:      "diagnosis",
					Problem:   `hasAccessToken="false" 且 DocToken="demo***xyz"`,
					RootCause: "hasAccessToken=false",
				},
				NewPitfall: "遇到 hasAccessToken=false 先核对权益状态（DocToken=demo***xyz）",
			},
		},
	}
	for _, tc := range safeCases {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			if _, err := validateReviewedReport(tc.body, "", tc.meta); err != nil {
				t.Fatalf("expected safe report allowed, got err=%v", err)
			}
		})
	}

	unsafeCases := []struct {
		name string
		body string
		meta parsedOncallMeta
	}{
		{
			name: "real_token_value",
			body: "调试参数 token=example_token_value 需脱敏",
		},
		{
			name: "real_api_key",
			body: "请求头 api_key=example_key_1234",
		},
		{
			name: "real_secret_assignment",
			body: "配置 secret: example_secret_value",
		},
		{
			name: "real_password_assignment",
			body: "连接串 password=example_password",
		},
		{
			name: "real_cookie_and_authorization",
			body: "Header authorization: Basic example_value",
		},
		{
			name: "bearer_token",
			body: "抓包看到 Bearer example_placeholder_value.payload.sig",
		},
		{
			name: "safe_flag_alongside_real_secret",
			body: "hasAccessToken=false, api_key=example_unsafe_key",
		},
		{
			name: "markdown_bold_real_secret_two_asterisks",
			body: "**token=example_value**",
		},
		{
			name: "overlong_unmasked_prefix_with_asterisks",
			body: "token=example_placeholder_value***",
		},
		{
			name: "boolean_prefix_with_real_suffix",
			body: "token=false_example_value",
		},
		{
			name: "real_secret_inside_meta_root_cause",
			body: "正文已脱敏。",
			meta: parsedOncallMeta{
				runEvidence: runEvidence{
					Kind:      "diagnosis",
					RootCause: "泄露 credential=example_key_value",
				},
			},
		},
	}
	for _, tc := range unsafeCases {
		t.Run("block_"+tc.name, func(t *testing.T) {
			if _, err := validateReviewedReport(tc.body, "", tc.meta); err == nil || !strings.Contains(err.Error(), "unsafe_output_secret") {
				t.Fatalf("expected unsafe_output_secret rejection for %q, got err=%v", tc.body, err)
			}
		})
	}

	// Verify parseAndStripOncallMeta also keeps safe pitfall notes while stripping real secrets.
	_, safeMeta := parseAndStripOncallMeta(`正文<ONCALL_META>{"new_pitfall":"排查 hasAccessToken=false 时核对 DocToken=demo***xyz"}</ONCALL_META>`)
	if safeMeta.NewPitfall == "" {
		t.Fatal("expected safe new_pitfall preserved")
	}
	_, unsafeMeta := parseAndStripOncallMeta(`正文<ONCALL_META>{"new_pitfall":"排查时误填 api_key=example_unsafe_key"}</ONCALL_META>`)
	if unsafeMeta.NewPitfall != "" {
		t.Fatalf("expected unsafe new_pitfall stripped, got %q", unsafeMeta.NewPitfall)
	}
}
