package proposalbrief

import (
	"encoding/json"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestDocPrecheckCodeClosedEnum(t *testing.T) {
	for _, code := range AllDocPrecheckCodes() {
		if !code.Valid() || code.String() == "" {
			t.Fatalf("invalid code %+v", code)
		}
		parsed, ok := ParseDocPrecheckCode(code.String())
		if !ok || parsed != code {
			t.Fatalf("ParseDocPrecheckCode(%q) = (%v, %v)", code.String(), parsed, ok)
		}
		raw, err := json.Marshal(code)
		if err != nil {
			t.Fatalf("marshal %q: %v", code.String(), err)
		}
		var dec DocPrecheckCode
		if err := json.Unmarshal(raw, &dec); err != nil || dec != code {
			t.Fatalf("unmarshal %q: (%v, %v)", code.String(), dec, err)
		}
	}
	if _, ok := ParseDocPrecheckCode("bogus_code"); ok {
		t.Fatal("expected unknown DocPrecheckCode to fail parsing")
	}
	var invalid DocPrecheckCode
	if _, err := json.Marshal(invalid); err == nil {
		t.Fatal("expected invalid DocPrecheckCode marshal to fail")
	}
}

func TestPrecheckBareIDInBackgroundAndExclusions(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	doc := `# Settlement Reconciliation Proposal

## 背景
本次改造解决 73829104 与工单 89102345 的对账异常。
合法日期 20261216、版本号 1.20261216、延迟 1500000 ms、吞吐 2000000 条、大小 1048576 KB 均不应误报。
带业务名标注的 结算工单（66554433） 与 55443322（退款批次） 也不应误报。
链接 [Ticket 99887766](https://docs.example.org/issues/99887766) 和 https://docs.example.org/doc/44332211 以及行内代码 ` + "`91234567`" + ` 均应跳过。

` + "```go\nconst rawID = 88776655\n```" + `

## 详细设计
正文里的 11223344 不属于背景段，不应在背景规则误报。
`
	rep := PrecheckProposalDoc(doc, nil, nil, now)
	wantBare := []string{"73829104", "89102345"}
	if !slices.Equal(rep.FlaggedBareIDs(), wantBare) {
		t.Fatalf("FlaggedBareIDs = %v, want %v (findings=%+v)", rep.FlaggedBareIDs(), wantBare, rep.Findings())
	}
	if !slices.Contains(rep.Codes(), DocPrecheckBareIDInBackground.String()) {
		t.Fatalf("expected %s in codes %v", DocPrecheckBareIDInBackground, rep.Codes())
	}
}

func TestPrecheckBareIDUnicodeByteOffsetSafety(t *testing.T) {
	// Include Turkish İ (expands in UTF-8 under strings.ToLower) and Ⱥ (changes byte length under Unicode folding)
	// before an HTTP URL and a bare ID to verify 1:1 asciiLower never panics or mis-slices.
	doc := "## Background\nPrefix İİİ ȺȺȺ https://docs.example.org/doc/99988877 and bare 77665544 in opening.\n## Details\nBody."
	rep := PrecheckProposalDoc(doc, nil, nil, time.Now().UTC())
	if !slices.Equal(rep.FlaggedBareIDs(), []string{"77665544"}) {
		t.Fatalf("Unicode byte-offset test FlaggedBareIDs = %v, want [77665544]", rep.FlaggedBareIDs())
	}
}

func TestPrecheckUndefinedCodename(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	doc := `# Rollout Proposal

## Background
Migrate traffic from Chain 1 to Track B and 链路 1, while keeping Region-A and KRONOS enabled.
Module X（实时对账模块） is already defined inline.
Pipeline A: handles async settlement batches.
Cohort B refers to new enterprise tenants.
HTTP, HTTPS, JSON, GRPC, SQLITE, POSTGRES, REDIS, KAFKA, P95, P99, UUID, HMAC, ASCII, OOM are standard.

| Name | Meaning |
| --- | --- |
| Tier 2 | Secondary archive storage |
| VORTEX | Internal batch scheduler |

## Plan
Keep Cluster A running (already discussed in human chat).
`
	humanCorpus := []string{
		"Yesterday we agreed Cluster A stays online during Q4.",
		"Let's verify Region-A failover next week.",
	}
	rep := PrecheckProposalDoc(doc, humanCorpus, nil, now)
	got := rep.UndefinedCodenames()
	want := []string{"Chain 1", "Track B", "链路 1", "KRONOS"}
	if !slices.Equal(got, want) {
		t.Fatalf("UndefinedCodenames = %v, want %v", got, want)
	}
	// Verify defined terms and human-corpus terms were NOT flagged.
	for _, excluded := range []string{"Module X", "Pipeline A", "Cohort B", "Tier 2", "VORTEX", "Cluster A", "Region-A", "HTTP", "POSTGRES"} {
		if slices.Contains(got, excluded) {
			t.Fatalf("codename %q should NOT be flagged (got %v)", excluded, got)
		}
	}
}

func TestPrecheckUndefinedCodenameRequiresCorpus(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	doc := "# Rollout Proposal\n\n## Background\nMigrate KRONOS and Track Z9 this quarter.\n"

	// Nil corpus = history unavailable: the rule must not fire, because it cannot
	// distinguish "never mentioned" from "corpus not supplied".
	noCorpus := PrecheckProposalDoc(doc, nil, nil, now)
	if got := noCorpus.UndefinedCodenames(); len(got) != 0 {
		t.Fatalf("nil corpus must skip undefined_codename, got %v", got)
	}
	if slices.Contains(noCorpus.Codes(), DocPrecheckUndefinedCodename.String()) {
		t.Fatalf("nil corpus must not emit undefined_codename code: %v", noCorpus.Codes())
	}

	// A supplied but empty corpus is available: genuinely undefined codenames fire.
	emptyCorpus := PrecheckProposalDoc(doc, []string{}, nil, now)
	if got := emptyCorpus.UndefinedCodenames(); !slices.Contains(got, "KRONOS") || !slices.Contains(got, "Track Z9") {
		t.Fatalf("empty-but-present corpus should still detect codenames, got %v", got)
	}

	// A real corpus that mentions the codename suppresses it (existing behavior).
	withHistory := PrecheckProposalDoc(doc, []string{"KRONOS was discussed last week."}, nil, now)
	if got := withHistory.UndefinedCodenames(); slices.Contains(got, "KRONOS") {
		t.Fatalf("codename present in corpus must not be flagged, got %v", got)
	}
}

func TestPrecheckDecisionMissingRationale(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	doc := `# Migration Plan

## Overview
Switching settlement batch window.

## 待拍板
- 默认采用 24 小时回溯窗口
- 是否开启双写灰度：建议采用双写 7 天
  - 理由：可对比新旧链路差异，否则回滚代价过高
- 确认是否下线旧版导出接口

## 实施计划
- 建议采用自动重试 3 次，无异议则周四上线。
- Recommend keeping fallback enabled because rollback cost is high if partner latency spikes.
`
	rep := PrecheckProposalDoc(doc, nil, nil, now)
	if rep.MissingRationaleCount() != 3 {
		t.Fatalf("MissingRationaleCount = %d, want 3 (findings=%+v)", rep.MissingRationaleCount(), rep.Findings())
	}
	if !slices.Contains(rep.Codes(), DocPrecheckDecisionMissingRationale.String()) {
		t.Fatalf("expected %s in codes %v", DocPrecheckDecisionMissingRationale, rep.Codes())
	}
}

func TestPrecheckStaleAgentDocOnlyFlagsAgentGt7Days(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	doc := "## Background\nClean business overview.\n"

	// 1. Nil local record: never false-positive.
	if rep := PrecheckProposalDoc(doc, nil, nil, now); rep.StaleAgentDoc() || rep.HasFindings() {
		t.Fatalf("nil record flagged stale: %+v", rep.Findings())
	}

	// 2. Human-authored doc older than 30 days: NEVER false-positive.
	humanRec := NewDocWriteRecord("feishu:docx/doc_human", now.Add(-30*24*time.Hour), "rev1", DocOriginHuman, "human")
	if rep := PrecheckProposalDoc(doc, nil, &humanRec, now); rep.StaleAgentDoc() || rep.HasFindings() {
		t.Fatalf("human doc falsely flagged stale: %+v", rep.Findings())
	}

	// 3. Agent-authored doc updated exactly 7 days ago: NOT stale (strictly > 7d).
	exact7d := NewDocWriteRecord("feishu:docx/doc_7d", now.Add(-7*24*time.Hour), "rev2", DocOriginAgent, "lark.docx.write")
	if rep := PrecheckProposalDoc(doc, nil, &exact7d, now); rep.StaleAgentDoc() {
		t.Fatalf("agent doc at exact 7d should not be flagged stale: %+v", rep.Findings())
	}

	// 4. Agent-authored doc unchanged for 8 days: flagged!
	stale8d := NewDocWriteRecord("feishu:docx/doc_8d", now.Add(-8*24*time.Hour), "rev3", DocOriginAgent, "lark.docx.write")
	rep := PrecheckProposalDoc(doc, nil, &stale8d, now)
	if !rep.StaleAgentDoc() || rep.StaleDays() != 8 {
		t.Fatalf("expected stale 8d, got stale=%v days=%d", rep.StaleAgentDoc(), rep.StaleDays())
	}
	if !slices.Contains(rep.Codes(), DocPrecheckStaleAgentDoc.String()) {
		t.Fatalf("missing stale code in %v", rep.Codes())
	}
	if len(rep.Findings()) != 1 || rep.Findings()[0].Token() != "8d" {
		t.Fatalf("unexpected stale findings: %+v", rep.Findings())
	}
}

func TestPrecheckPass1HardeningRegressions(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	t.Run("sentence_ending_bare_id_and_cjk_boundaries", func(t *testing.T) {
		doc := "## Background\n" +
			"Resolve reconciliation mismatch on 73829104.\n" +
			"Keep decimals 1.20261217 and 20261217.5 excluded.\n" +
			"背景，结算工单（66554433）已补充业务名称，但背景，ID（77889900）仍无业务名。\n" +
			"针对 88991122 分析与 88991133 人工复核以及 88991144 行为异常都需要翻译为业务名。\n" +
			"允许 1500000 分钟 与 2000000 条、正常计数。\n" +
			"```inline_code_not_fence``` 后续正文里的 99112233 必须仍然被检出。\n" +
			"## Details\nBody.\n"
		rep := PrecheckProposalDoc(doc, nil, nil, now)
		want := []string{"73829104", "77889900", "88991122", "88991133", "88991144", "99112233"}
		if !slices.Equal(rep.FlaggedBareIDs(), want) {
			t.Fatalf("FlaggedBareIDs = %v, want %v", rep.FlaggedBareIDs(), want)
		}
	})

	t.Run("codename_false_positive_reductions", func(t *testing.T) {
		doc := "## Background\n" +
			"Services MUST and SHOULD NEVER expose PROD or STAGE secrets; ONLY MTLS, OIDC, JWKS, GDPR, MTTR, RTO, RPO, FIFO, LIFO apply.\n" +
			"Track RISKS, OPTION, DECISION, and METRIC carefully.\n" +
			"Timeout stays at chain 5s and lane 2s; compare track A/B and stream I/O with the model I tested and the track I'm running.\n" +
			"Still flag genuine undefined codenames like Track 2B and ZORRO.\n"
		// An explicitly supplied (even empty) corpus means history is available;
		// nil is the separate "corpus unavailable" case covered below.
		rep := PrecheckProposalDoc(doc, []string{}, nil, now)
		want := []string{"Track 2B", "ZORRO"}
		if !slices.Equal(rep.UndefinedCodenames(), want) {
			t.Fatalf("UndefinedCodenames = %v, want %v", rep.UndefinedCodenames(), want)
		}
	})

	t.Run("structured_sibling_decision_bullets_and_past_tense_and_table", func(t *testing.T) {
		doc := "## Background\n" +
			"- 上周已拍板采用异步重试方案。\n" +
			"- 财务团队已签字确认发布窗口。\n" +
			"- Security gave sign-off on TLS settings last Friday.\n" +
			"- The rollout schedule was approved in Q3.\n" +
			"- We kept the recommended default timeout for partners.\n\n" +
			"## Decisions\n" +
			"- Question: Enable 7-day dual-write?\n" +
			"- **Options**: Dual-write vs direct switch.\n" +
			"- **Recommendation**: Enable 7-day dual-write.\n" +
			"- **Rationale**: Daily parity diff avoids expensive manual backfill.\n" +
			"- Question: Drop legacy CSV export?\n" +
			"- Options: Keep 30 days vs drop immediately.\n" +
			"- Recommendation: Drop immediately.\n\n" +
			"| Decision | Options | Rationale |\n" +
			"| --- | --- | --- |\n" +
			"| Window | Night vs Weekend | Lower peak impact |\n" +
			"| Cleanup | Now vs Later | tbd |\n" +
			"| Alerting | Slack vs Feishu | n/a |\n" +
			"| Retention | 7d vs 30d | 待定 |\n" +
			"| Archive | Cold vs Warm | 暂无 |\n"
		rep := PrecheckProposalDoc(doc, nil, nil, now)
		// Expected missing rationale: 1 sibling bullet group ("Drop legacy CSV export") + 4 empty-placeholder table rows (tbd, n/a, 待定, 暂无) = 5.
		if rep.MissingRationaleCount() != 5 {
			t.Fatalf("MissingRationaleCount = %d, want 5 (findings=%+v)", rep.MissingRationaleCount(), rep.Findings())
		}
	})
}

func TestPrecheckSiblingDecisionItemsDoNotMergeAcrossRepeatedLabels(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	t.Run("consecutive Decision bullets split cleanly", func(t *testing.T) {
		doc := "## Decisions\n" +
			"- Decision: Use Postgres for primary storage\n" +
			"- Rationale: Strong ACID guarantees for billing transactions\n" +
			"- Decision: Switch search backend to Elasticsearch\n"
		rep := PrecheckProposalDoc(doc, nil, nil, now)
		if rep.MissingRationaleCount() != 1 {
			t.Fatalf("MissingRationaleCount = %d, want 1 (findings=%+v)", rep.MissingRationaleCount(), rep.Findings())
		}
	})

	t.Run("consecutive Options/Recommendation groups split cleanly", func(t *testing.T) {
		doc := "## Decisions\n" +
			"- **Options**: Postgres vs SQLite\n" +
			"- **Recommendation**: Use Postgres\n" +
			"- **Rationale**: ACID transactions for billing\n" +
			"- **Options**: Redis vs Memcached\n" +
			"- **Recommendation**: Use Redis\n"
		rep := PrecheckProposalDoc(doc, nil, nil, now)
		if rep.MissingRationaleCount() != 1 {
			t.Fatalf("MissingRationaleCount = %d, want 1 (findings=%+v)", rep.MissingRationaleCount(), rep.Findings())
		}
	})

	t.Run("consecutive CJK decision bullets split cleanly", func(t *testing.T) {
		doc := "## 待拍板\n" +
			"- 结论：启用 7 天双写\n" +
			"- 理由：便于对比新旧链路差异\n" +
			"- 结论：下线旧版导出接口\n"
		rep := PrecheckProposalDoc(doc, nil, nil, now)
		if rep.MissingRationaleCount() != 1 {
			t.Fatalf("MissingRationaleCount = %d, want 1 (findings=%+v)", rep.MissingRationaleCount(), rep.Findings())
		}
	})

	t.Run("distinct attributes including Risk and Cost stay in one decision block", func(t *testing.T) {
		doc := "## Decisions\n" +
			"- Question: Enable 7-day dual-write?\n" +
			"- Options: Dual-write vs direct cutover\n" +
			"- Decision: Enable 7-day dual-write\n" +
			"- Risk: Extra database write load\n" +
			"- Cost: 15% temporary write overhead\n"
		rep := PrecheckProposalDoc(doc, nil, nil, now)
		if rep.MissingRationaleCount() != 0 {
			t.Fatalf("MissingRationaleCount = %d, want 0 (findings=%+v)", rep.MissingRationaleCount(), rep.Findings())
		}
	})
}

func TestPrecheckDecisionBulletFollowedDirectlyByTable(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	doc := "## Decisions\n" +
		"- Default to 24h backfill window\n" +
		"| Decision | Options | Rationale |\n" +
		"| --- | --- | --- |\n" +
		"| Cutoff | 00:00 vs 06:00 | TBD |\n" +
		"| Rollout | Canary vs All | Limits blast radius |\n"
	rep := PrecheckProposalDoc(doc, nil, nil, now)
	if rep.MissingRationaleCount() != 2 {
		t.Fatalf("MissingRationaleCount = %d, want 2 (bullet + TBD row); findings=%+v", rep.MissingRationaleCount(), rep.Findings())
	}
}

func TestPrecheckInlineCodeSpanBacktickParityDoesNotHideLiveProse(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	t.Run("double_backtick_span_containing_triple_backticks", func(t *testing.T) {
		doc := "## Background\nEscape `` ``` `` in markdown, then resolve 73829104 and KRONOS before ``done``.\n## Details\nBody.\n"
		rep := PrecheckProposalDoc(doc, []string{}, nil, now)
		if !slices.Equal(rep.FlaggedBareIDs(), []string{"73829104"}) {
			t.Fatalf("FlaggedBareIDs = %v, want [73829104]", rep.FlaggedBareIDs())
		}
		if !slices.Equal(rep.UndefinedCodenames(), []string{"KRONOS"}) {
			t.Fatalf("UndefinedCodenames = %v, want [KRONOS]", rep.UndefinedCodenames())
		}
	})

	t.Run("unmatched_single_backtick_before_double_backtick_spans", func(t *testing.T) {
		doc := "## Background\nKeep a literal ` in prose, use ``code1`` here, resolve 73829104 and KRONOS before ``code2`` finishes.\n## Details\nBody.\n"
		rep := PrecheckProposalDoc(doc, []string{}, nil, now)
		if !slices.Equal(rep.FlaggedBareIDs(), []string{"73829104"}) {
			t.Fatalf("FlaggedBareIDs = %v, want [73829104]", rep.FlaggedBareIDs())
		}
		if !slices.Equal(rep.UndefinedCodenames(), []string{"KRONOS"}) {
			t.Fatalf("UndefinedCodenames = %v, want [KRONOS]", rep.UndefinedCodenames())
		}
	})

	t.Run("inline_code_still_masks_ids_inside_exact_matching_span", func(t *testing.T) {
		doc := "## Background\nIgnore `` 99887766 ` 88776655 `` and flag 73829104.\n## Details\nBody.\n"
		rep := PrecheckProposalDoc(doc, nil, nil, now)
		if !slices.Equal(rep.FlaggedBareIDs(), []string{"73829104"}) {
			t.Fatalf("FlaggedBareIDs = %v, want [73829104]", rep.FlaggedBareIDs())
		}
	})
}

func TestPrecheckPathologicalInputsStayLinearTime(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name        string
		doc         string
		forbidID    string
		expectTrail bool
	}{
		{"unclosed_markdown_links", "## Background\n" + strings.Repeat("[a](", 24000) + " 73829104\n", "", true},
		{"repeated_parenthesized_ids", "## Background\n" + strings.Repeat("abc (1234567) ", 6500) + " 73829104\n", "1234567", true},
		{"many_bare_ids_single_line", "## Background\n" + strings.Repeat("1234567 ", 12000) + "\n", "", false},
		{"giant_parenthesized_digit_group", "## Background\n(" + strings.Repeat("1234567 ", 11000) + ")\n", "", false},
		{"paren_long_leading_whitespace_repeated_ids", "## Background\n(" + strings.Repeat(" ", 120000) + "Billing " + strings.Repeat("1234567 ", 16000) + ") 73829104\n", "1234567", true},
		{"paren_long_outside_whitespace_repeated_ids", "## Background\nBilling" + strings.Repeat(" ", 120000) + "(" + strings.Repeat("1234567 ", 16000) + ") 73829104\n", "1234567", true},
		{"repeated_unmatched_backtick_runs", "## Background\n" + strings.Repeat("`a``b```c", 10000) + " 73829104\n", "", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			rep := PrecheckProposalDoc(tc.doc, nil, nil, now)
			elapsed := time.Since(start)
			if elapsed > time.Second {
				t.Fatalf("pathological input %q took %v (quadratic blowup), want linear (<1s)", tc.name, elapsed)
			}
			if tc.expectTrail && !slices.Contains(rep.FlaggedBareIDs(), "73829104") {
				t.Fatalf("pathological input %q missed trailing bare ID 73829104: %v", tc.name, rep.FlaggedBareIDs())
			}
			if tc.forbidID != "" && slices.Contains(rep.FlaggedBareIDs(), tc.forbidID) {
				t.Fatalf("pathological input %q falsely flagged labeled ID %s: %v", tc.name, tc.forbidID, rep.FlaggedBareIDs())
			}
		})
	}
}

func TestPrecheckLongParenthesisTrailingBusinessLabel(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	t.Run("long_generic_prefix_before_trailing_business_label_not_flagged", func(t *testing.T) {
		doc := "## Background\n(" + strings.Repeat("id ref ", 120) + "Billing 73829104)\n"
		rep := PrecheckProposalDoc(doc, nil, nil, now)
		if len(rep.FlaggedBareIDs()) != 0 {
			t.Fatalf("FlaggedBareIDs = %v, want empty when trailing business label precedes ID", rep.FlaggedBareIDs())
		}
	})

	t.Run("long_generic_prefix_before_trailing_cjk_label_not_flagged", func(t *testing.T) {
		doc := "## Background\n(" + strings.Repeat("number ref ", 80) + "结算工单 73829104)\n"
		rep := PrecheckProposalDoc(doc, nil, nil, now)
		if len(rep.FlaggedBareIDs()) != 0 {
			t.Fatalf("FlaggedBareIDs = %v, want empty when trailing CJK label precedes ID", rep.FlaggedBareIDs())
		}
	})

	t.Run("earlier_bare_id_does_not_mask_later_trailing_business_label", func(t *testing.T) {
		doc := "## Background\n(" + strings.Repeat("id ref ", 120) + "1111111 Billing 73829104)\n"
		rep := PrecheckProposalDoc(doc, nil, nil, now)
		if !slices.Equal(rep.FlaggedBareIDs(), []string{"1111111"}) {
			t.Fatalf("FlaggedBareIDs = %v, want [1111111]", rep.FlaggedBareIDs())
		}
	})

	t.Run("long_pure_generic_tags_do_not_split_word_into_false_business_label", func(t *testing.T) {
		for pad := 0; pad < 8; pad++ {
			doc := "## Background\n(" + strings.Repeat(" ", pad) + strings.Repeat("number ", 110) + "73829104)\n"
			rep := PrecheckProposalDoc(doc, nil, nil, now)
			if !slices.Equal(rep.FlaggedBareIDs(), []string{"73829104"}) {
				t.Fatalf("pad=%d FlaggedBareIDs = %v, want [73829104] (generic tags must not split into fake label)", pad, rep.FlaggedBareIDs())
			}
		}
	})

	t.Run("long_leading_business_label_still_covers_far_trailing_id", func(t *testing.T) {
		doc := "## Background\n(Billing " + strings.Repeat("id ref ", 120) + "73829104)\n"
		rep := PrecheckProposalDoc(doc, nil, nil, now)
		if len(rep.FlaggedBareIDs()) != 0 {
			t.Fatalf("FlaggedBareIDs = %v, want empty when leading business label precedes long generic tags", rep.FlaggedBareIDs())
		}
	})

	t.Run("multibyte_utf8_prefix_before_trailing_label_safe_boundary", func(t *testing.T) {
		// Use non-Han multibyte runes (arrows) so the prefix itself has no business label,
		// ensuring slicing at a 512-byte tail boundary crosses a 3-byte UTF-8 rune cleanly.
		for pad := 0; pad < 3; pad++ {
			doc := "## Background\n(" + strings.Repeat(" ", pad) + strings.Repeat("→", 220) + " Billing 73829104)\n"
			rep := PrecheckProposalDoc(doc, nil, nil, now)
			if len(rep.FlaggedBareIDs()) != 0 {
				t.Fatalf("pad=%d FlaggedBareIDs = %v, want empty", pad, rep.FlaggedBareIDs())
			}
		}
	})
}

func referenceStripInlineCodeLine(line string) string {
	var b strings.Builder
	n := len(line)
	for i := 0; i < n; {
		if line[i] != '`' {
			b.WriteByte(line[i])
			i++
			continue
		}
		j := i
		for j < n && line[j] == '`' {
			j++
		}
		runLen := j - i
		closeStart := -1
		for k := j; k < n; {
			if line[k] != '`' {
				k++
				continue
			}
			m := k
			for m < n && line[m] == '`' {
				m++
			}
			if m-k == runLen {
				closeStart = k
				break
			}
			k = m
		}
		if closeStart >= 0 {
			b.WriteByte(' ')
			i = closeStart + runLen
			continue
		}
		b.WriteString(line[i:j])
		i = j
	}
	return b.String()
}

// TestPrecheckInlineCodeSpanSeededParity cross-checks the linear backtick-run
// stripper against an independent CommonMark reference implementation across 16
// deterministic seeds with anti-vacuity coverage counters.
func TestPrecheckInlineCodeSpanSeededParity(t *testing.T) {
	seeds := []uint64{
		101, 202, 303, 404, 505, 606, 707, 808,
		909, 1010, 1111, 1212, 1313, 1414, 1515, 1616,
	}
	tokens := []string{"`", "``", "```", "````", "abc", " 73829104 ", " KRONOS ", "x"}

	var (
		matchedCount      int
		unmatchedCount    int
		mixedLengthsCount int
	)

	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed^0x517cc1b727220a95))
		for iter := 0; iter < 60; iter++ {
			parts := 3 + rng.IntN(14)
			var sb strings.Builder
			sawLen := map[int]int{}
			for p := 0; p < parts; p++ {
				tok := tokens[rng.IntN(len(tokens))]
				sb.WriteString(tok)
				if tok[0] == '`' {
					sawLen[len(tok)]++
				}
			}
			line := sb.String()
			got := stripInlineCodeSpans(line)
			want := referenceStripInlineCodeLine(line)
			if got != want {
				t.Fatalf("seed=%d iter=%d stripInlineCodeSpans(%q) = %q, want %q", seed, iter, line, got, want)
			}
			if len(sawLen) >= 2 {
				mixedLengthsCount++
			}
			if got != line {
				matchedCount++
			} else if strings.ContainsRune(line, '`') {
				unmatchedCount++
			}
		}
	}

	for _, c := range []struct {
		name  string
		count int
	}{
		{"matchedCount", matchedCount},
		{"unmatchedCount", unmatchedCount},
		{"mixedLengthsCount", mixedLengthsCount},
	} {
		if c.count == 0 {
			t.Fatalf("anti-vacuity failure: %s never executed", c.name)
		}
	}
}

func referenceStripMarkdownLinksLine(line string) string {
	var b strings.Builder
	n := len(line)
	for i := 0; i < n; {
		if line[i] == '[' {
			closeBracket := findSameLineCloseBracket(line, i+1)
			if closeBracket > i && closeBracket+1 < n && line[closeBracket+1] == '(' {
				closeParen := findBalancedSameLineParen(line, closeBracket+2)
				if closeParen > closeBracket+1 {
					inner := strings.TrimSpace(line[closeBracket+2 : closeParen])
					if inner != "" && !strings.ContainsAny(inner, "\n\r") {
						b.WriteByte(' ')
						i = closeParen + 1
						continue
					}
				}
			}
		}
		b.WriteByte(line[i])
		i++
	}
	return b.String()
}

func referenceHasParenthesizedBusinessLabel(line string, start, end int) bool {
	p := end
	for p < len(line) && (line[p] == ' ' || line[p] == '\t') {
		p++
	}
	if p < len(line) {
		openR, openSz := utf8.DecodeRuneInString(line[p:])
		if openR == '(' || openR == '（' {
			closeChar := ')'
			if openR == '（' {
				closeChar = '）'
			}
			innerStart := p + openSz
			if rel := strings.IndexRune(line[innerStart:], closeChar); rel > 0 {
				if looksLikeBusinessLabelBounded(line[innerStart:innerStart+rel], 512) {
					return true
				}
			}
		}
	}

	before := line[:start]
	openIdx := -1
	var closeWant rune
	for idx := len(before); idx > 0; {
		r, sz := utf8.DecodeLastRuneInString(before[:idx])
		idx -= sz
		if r == ')' || r == '）' {
			break
		}
		if r == '(' {
			openIdx = idx
			closeWant = ')'
			break
		}
		if r == '（' {
			openIdx = idx
			closeWant = '）'
			break
		}
	}
	if openIdx >= 0 {
		tail := line[end:]
		if closeRel := strings.IndexRune(tail, closeWant); closeRel >= 0 && !strings.ContainsAny(tail[:closeRel], "(（") {
			_, openSz := utf8.DecodeRuneInString(line[openIdx:])
			if looksLikeBusinessLabelBounded(line[openIdx+openSz:start], 512) {
				return true
			}
			prefixOutside := strings.TrimRight(line[:openIdx], " \t")
			if tailLabelHasBusinessName(prefixOutside) {
				return true
			}
		}
	}
	return false
}

func referenceFindBareIDsInLine(line string) []string {
	var out []string
	seen := make(map[string]struct{})
	n := len(line)
	for i := 0; i < n; {
		if line[i] < '0' || line[i] > '9' {
			i++
			continue
		}
		j := i
		for j < n && line[j] >= '0' && line[j] <= '9' {
			j++
		}
		digits := line[i:j]
		if len(digits) < 7 {
			i = j
			continue
		}
		if _, dup := seen[digits]; dup {
			i = j
			continue
		}
		dotBefore := i >= 2 && line[i-1] == '.' && line[i-2] >= '0' && line[i-2] <= '9'
		dotAfter := j+1 < n && line[j] == '.' && line[j+1] >= '0' && line[j+1] <= '9'
		if dotBefore || dotAfter {
			i = j
			continue
		}
		if i > 0 && isASCIILetter(line[i-1]) && j < n && isASCIILetter(line[j]) {
			i = j
			continue
		}
		if isValid8DigitDate(digits) || hasMetricUnitAfter(line, j) {
			i = j
			continue
		}
		if referenceHasParenthesizedBusinessLabel(line, i, j) {
			i = j
			continue
		}
		seen[digits] = struct{}{}
		out = append(out, digits)
		i = j
	}
	return out
}

// TestPrecheckParenAndLinkScannerSeededParity cross-checks balanced-paren lookup
// tables, Markdown link stripping, and cached lineParenTracker bare-ID checks
// against independent reference implementations across 16 deterministic seeds.
func TestPrecheckParenAndLinkScannerSeededParity(t *testing.T) {
	seeds := []uint64{
		101, 202, 303, 404, 505, 606, 707, 808,
		909, 1010, 1111, 1212, 1313, 1414, 1515, 1616,
	}
	linkTokens := []string{"[", "]", "(", ")", "](", "a", " ", "url", "1234567"}
	parenTokens := []string{
		"(", ")", "（", "）", " ", "   ", "\t", "Billing", "结算工单",
		"ID:", "ref", "73829104", "84930215", "95041326", "1234567", ";", ",",
	}

	var (
		balancedMatched         int
		balancedUnclosed        int
		multiLinkTablePath      int
		linksStripped           int
		parenLabeledExcluded    int
		longParenTailExcluded   int
		longParenGenericFlagged int
		bareIDsFlagged          int
	)

	genericPadding := strings.Repeat("id ref number ", 48) // > 512 bytes of pure generic tags

	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		for iter := 0; iter < 50; iter++ {
			var lb strings.Builder
			lParts := 4 + rng.IntN(16)
			for p := 0; p < lParts; p++ {
				lb.WriteString(linkTokens[rng.IntN(len(linkTokens))])
			}
			linkLine := lb.String()
			tbl := buildBalancedParenTable(linkLine)
			if len(tbl) != len(linkLine) {
				t.Fatalf("seed=%d iter=%d table len=%d want %d", seed, iter, len(tbl), len(linkLine))
			}
			for i := 0; i < len(linkLine); i++ {
				if linkLine[i] != '(' {
					if tbl[i] != -1 {
						t.Fatalf("seed=%d iter=%d non-open index %d has match %d", seed, iter, i, tbl[i])
					}
					continue
				}
				wantClose := findBalancedSameLineParen(linkLine, i+1)
				if tbl[i] != wantClose {
					t.Fatalf("seed=%d iter=%d buildBalancedParenTable(%q)[%d]=%d, want %d", seed, iter, linkLine, i, tbl[i], wantClose)
				}
				if wantClose >= 0 {
					balancedMatched++
				} else {
					balancedUnclosed++
				}
			}
			if strings.Count(linkLine, "](") >= 2 {
				multiLinkTablePath++
			}
			gotLinks := stripMarkdownLinks(linkLine)
			wantLinks := referenceStripMarkdownLinksLine(linkLine)
			if gotLinks != wantLinks {
				t.Fatalf("seed=%d iter=%d stripMarkdownLinks(%q)=%q, want %q", seed, iter, linkLine, gotLinks, wantLinks)
			}
			if gotLinks != linkLine {
				linksStripped++
			}

			var pb strings.Builder
			if iter%5 == 0 {
				// Long parenthesized span (>512 bytes) with random trailing label or pure generic tags.
				pb.WriteByte('(')
				pb.WriteString(strings.Repeat(" ", rng.IntN(7)))
				pb.WriteString(genericPadding)
				if rng.IntN(2) == 0 {
					if rng.IntN(2) == 0 {
						pb.WriteString("Billing ")
					} else {
						pb.WriteString("结算工单 ")
					}
				}
				pb.WriteString("73829104)")
			} else {
				pParts := 4 + rng.IntN(14)
				for p := 0; p < pParts; p++ {
					pb.WriteString(parenTokens[rng.IntN(len(parenTokens))])
				}
			}
			parenLine := pb.String()
			gotIDs := findBareIDsInBackground(parenLine)
			wantIDs := referenceFindBareIDsInLine(parenLine)
			if !slices.Equal(gotIDs, wantIDs) {
				t.Fatalf("seed=%d iter=%d findBareIDsInBackground(%q)=%v, want %v", seed, iter, parenLine, gotIDs, wantIDs)
			}
			if len(gotIDs) > 0 {
				bareIDsFlagged++
			}
			if iter%5 == 0 {
				if len(gotIDs) == 0 {
					longParenTailExcluded++
				} else {
					longParenGenericFlagged++
				}
			}
			for _, id := range []string{"73829104", "84930215", "95041326", "1234567"} {
				if strings.Contains(parenLine, id) && !slices.Contains(gotIDs, id) {
					parenLabeledExcluded++
					break
				}
			}
		}
	}

	for _, c := range []struct {
		name  string
		count int
	}{
		{"balancedMatched", balancedMatched},
		{"balancedUnclosed", balancedUnclosed},
		{"multiLinkTablePath", multiLinkTablePath},
		{"linksStripped", linksStripped},
		{"parenLabeledExcluded", parenLabeledExcluded},
		{"longParenTailExcluded", longParenTailExcluded},
		{"longParenGenericFlagged", longParenGenericFlagged},
		{"bareIDsFlagged", bareIDsFlagged},
	} {
		if c.count == 0 {
			t.Fatalf("anti-vacuity failure: %s never executed", c.name)
		}
	}
}

var (
	benchStringSink string
	benchSliceSink  []string
	benchIntSink    int
)

func BenchmarkStripInlineCodeSpansPathological(b *testing.B) {
	input := strings.Repeat("`a``b```c", 10000) + " 73829104"
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchStringSink = stripInlineCodeSpans(input)
	}
}

func BenchmarkStripMarkdownLinksPathological(b *testing.B) {
	input := strings.Repeat("[a](", 24000) + " 73829104"
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchStringSink = stripMarkdownLinks(input)
	}
}

func BenchmarkBuildBalancedParenTablePathological(b *testing.B) {
	b.Run("unclosed_prefix", func(b *testing.B) {
		input := strings.Repeat("(", 24000)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			tbl := buildBalancedParenTable(input)
			benchIntSink = len(tbl)
		}
	})

	b.Run("deep_nested_balanced", func(b *testing.B) {
		input := strings.Repeat("(", 12000) + "x" + strings.Repeat(")", 12000)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			tbl := buildBalancedParenTable(input)
			benchIntSink = tbl[0]
		}
	})
}

func BenchmarkFindBareIDsInBackgroundParenPathological(b *testing.B) {
	cases := []struct {
		name  string
		input string
	}{
		{
			name:  "repeated_parenthesized_ids",
			input: strings.Repeat("abc (1234567) ", 6500) + " 73829104",
		},
		{
			name:  "long_leading_whitespace_repeated_ids",
			input: "(" + strings.Repeat(" ", 120000) + "Billing " + strings.Repeat("1234567 ", 16000) + ") 73829104",
		},
		{
			name:  "long_generic_prefix_trailing_label",
			input: "(" + strings.Repeat("id ref ", 12000) + "Billing 73829104)",
		},
		{
			name:  "long_outside_whitespace_repeated_ids",
			input: "Billing" + strings.Repeat(" ", 120000) + "(" + strings.Repeat("1234567 ", 16000) + ") 73829104",
		},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				benchSliceSink = findBareIDsInBackground(tc.input)
			}
		})
	}
}
