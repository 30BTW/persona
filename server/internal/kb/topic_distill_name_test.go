package kb

import (
	"context"
	"testing"
	"time"
)

func TestNormalizeDistillTopicName(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		// Full-width Chinese/Japanese colon explanation suffixes.
		{name: "zh full-width colon explanation", in: "知识库：主题提炼与去重机制", want: "知识库"},
		{name: "zh full-width colon with alias brackets", in: "账号安全与管理（账号安全、账号管理）：登录审计与风控规则", want: "账号安全与管理"},
		{name: "zh full-width colon with single bracket qualifier", in: "会议分身（内置版）：功能架构与使用说明", want: "会议分身（内置版）"},
		{name: "short ascii prefix with full-width colon", in: "AI：大模型路由与评测体系", want: "AI"},
		{name: "ja full-width colon explanation", in: "ナレッジベース：トピック抽出と重複排除", want: "ナレッジベース"},
		{name: "trailing full-width colon", in: "知识库：", want: "知识库"},

		// Half-width English and mixed colon subtitles/explanations.
		{name: "en colon space subtitle", in: "Account Security: login audit and session revocation", want: "Account Security"},
		{name: "en colon space with alias brackets", in: "Account Security (Auth Safety, Login Audit): login audit", want: "Account Security"},
		{name: "en short prefix colon space", in: "Go: concurrency patterns and pitfalls", want: "Go"},
		{name: "mixed ascii prefix half-width colon cjk", in: "Persona:个人助手整体架构与模块边界", want: "Persona"},
		{name: "mixed cjk prefix half-width colon ascii", in: "知识库:API设计规范", want: "知识库"},
		{name: "mixed cjk bracket prefix half-width colon", in: "知识库（KB）:API设计规范", want: "知识库（KB）"},
		{name: "long input stripped before 40-rune clip", in: "Account Security (Auth Safety, Login Audit): a very long explanatory description exceeding forty runes", want: "Account Security"},
		{name: "trailing half-width colon", in: "Persona:", want: "Persona"},

		// Time prefix before a real full-width colon still splits at the explanatory colon.
		{name: "time inside title before full-width colon", in: "10:30 晨会：架构评审与发布同步", want: "10:30 晨会"},

		// Legitimate short titles and edge inputs that must not be truncated.
		{name: "plain zh title", in: "Persona 知识库", want: "Persona 知识库"},
		{name: "plain single bracket title", in: "会议分身（内置版）", want: "会议分身（内置版）"},
		{name: "plain en title", in: "Deployment Pipeline", want: "Deployment Pipeline"},
		{name: "pure time hh:mm", in: "10:30", want: "10:30"},
		{name: "pure time hh:mm:ss", in: "09:00:00", want: "09:00:00"},
		{name: "time with title", in: "10:30 晨会", want: "10:30 晨会"},
		{name: "ratio", in: "16:9", want: "16:9"},
		{name: "image version tag", in: "postgres:16", want: "postgres:16"},
		{name: "runtime version tag", in: "node:24.22.3", want: "node:24.22.3"},
		{name: "short version pair", in: "v1:2", want: "v1:2"},
		{name: "host port", in: "localhost:8080", want: "localhost:8080"},
		{name: "double colon namespace", in: "std::vector", want: "std::vector"},
		{name: "url scheme", in: "https://example.com", want: "https://example.com"},
		{name: "compact technical key", in: "oauth:pkce", want: "oauth:pkce"},
		{name: "pure year prefix full-width colon", in: "2026：年度规划", want: "2026：年度规划"},
		{name: "version prefix full-width colon", in: "v2.0：发版清单", want: "v2.0：发版清单"},
		{name: "single rune prefix full-width colon", in: "注：不要直接删库", want: "注：不要直接删库"},
		{name: "single ascii prefix full-width colon", in: "Q：如何定位超时", want: "Q：如何定位超时"},
		{name: "leading full-width colon", in: "：仅有后缀", want: "：仅有后缀"},
		{name: "empty input", in: "", want: ""},
		{name: "whitespace input", in: "   \t\n  ", want: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := normalizeDistillTopicName(tc.in); got != tc.want {
				t.Errorf("normalizeDistillTopicName(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestResolveDistillTopicPrefersExistingMainTopics(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	topics := []*Topic{
		{Slug: "kb", Name: "知识库", Aliases: []string{"KB"}, Points: 20, Updated: now},
		{Slug: "ai", Name: "AI", Points: 15, Updated: now},
		{Slug: "account-security", Name: "Account Security", Aliases: []string{"Auth Safety"}, Points: 12, Updated: now},
		{Slug: "redis", Name: "Redis", Points: 8, Updated: now},
		{Slug: "legacy-main", Name: "调度引擎：核心状态机与超时重试", Points: 18, Updated: now},
		{Slug: "legacy-thin", Name: "调度引擎：某条零散备注", Points: 1, Updated: now},
		{Slug: "wu", Name: "无", Points: 1, Updated: now},
	}

	cases := []struct {
		name     string
		in       string
		wantSlug string
		wantName string
	}{
		{name: "zh colon matches existing topic", in: "知识库：主题提炼与去重机制", wantSlug: "kb"},
		{name: "zh shown form with alias and colon", in: "知识库（KB）：知识库怎么整理", wantSlug: "kb"},
		{name: "en shown form with alias and colon", in: "知识库（KB）: 知识库怎么整理", wantSlug: "kb"},
		{name: "short alias prefix with colon", in: "KB：热搜索缓存", wantSlug: "kb"},
		{name: "short ascii topic with full-width colon", in: "AI：模型路由与评测", wantSlug: "ai"},
		{name: "short ascii topic with half-width colon", in: "AI: model routing and evaluation", wantSlug: "ai"},
		{name: "en subtitle matches existing topic", in: "Account Security: login audit and session revocation", wantSlug: "account-security"},
		{name: "en alias subtitle matches existing topic", in: "Auth Safety: token rotation policy", wantSlug: "account-security"},
		{name: "compact colon matches existing topic", in: "Redis:cache", wantSlug: "redis"},
		{name: "converges to highest-point legacy colon topic", in: "调度引擎：新的退避策略", wantSlug: "legacy-main"},
		{name: "compact version tag does not falsely fold", in: "Redis:7.2", wantSlug: "", wantName: "Redis:7.2"},
		{name: "generic single-rune topic not stolen by bracketed label", in: "无（示例群）", wantSlug: "", wantName: "无（示例群）"},
		{name: "colon only dropped", in: "：", wantSlug: "", wantName: ""},
		{name: "half-width colon only dropped", in: ":", wantSlug: "", wantName: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, cleanName := resolveDistillTopic(tc.in, topics)
			if tc.wantSlug != "" {
				if got == nil || got.Slug != tc.wantSlug {
					t.Fatalf("resolveDistillTopic(%q) matched %+v, want slug %q", tc.in, got, tc.wantSlug)
				}
				return
			}
			if got != nil {
				t.Fatalf("resolveDistillTopic(%q) unexpectedly matched %+v", tc.in, got)
			}
			if cleanName != tc.wantName {
				t.Errorf("resolveDistillTopic(%q) cleanName = %q, want %q", tc.in, cleanName, tc.wantName)
			}
		})
	}
}

func TestDistillPreventsColonSuffixTopicSplitting(t *testing.T) {
	m := &topicModel{replies: []string{`{"points":[
		{"topic":"知识库：主题提炼与去重机制","path":["主题提炼"],"kind":"decision","text":"抽纯函数规范化主题名","when":"2026-11-09"},
		{"topic":"知识库（KB）：知识库怎么整理","path":["搜索"],"kind":"fact","text":"热搜索约 85 毫秒","when":"2026-11-09"},
		{"topic":"KB: search cache invalidation","path":["缓存"],"kind":"practice","text":"变更后失效缓存","when":"2026-11-09"},
		{"topic":"Deployment Pipeline: canary rollout rules","path":["Canary"],"kind":"practice","text":"Canary traffic starts at 5 percent","when":"2026-11-09"},
		{"topic":"Deployment Pipeline: release budget checks","path":["Budget"],"kind":"fact","text":"Release builds verify asset budgets","when":"2026-11-09"},
		{"topic":"发布治理：灰度策略与阈值","path":["灰度"],"kind":"decision","text":"灰度分三阶段推进","when":"2026-11-09"},
		{"topic":"发布治理：回滚演练清单","path":["回滚"],"kind":"practice","text":"回滚前先确认只读指标","when":"2026-11-09"},
		{"topic":"postgres:16","path":["升级"],"kind":"fact","text":"使用 postgres:16 作为基础镜像","when":"2026-11-09"},
		{"topic":"：","kind":"fact","text":"无效空主题"}
	]}`}}
	e := testEngine(t, m)
	putTopic(t, e, &Topic{Slug: "kb", Name: "知识库", Aliases: []string{"KB"}, Note: "知识库怎么整理"}, topicFile{})
	quietProject(t, e, "p", "整理知识库与发布治理约定")

	if n := e.DistillTopics(context.Background(), 1); n != 1 {
		t.Fatalf("DistillTopics = %d, want 1", n)
	}

	// Existing "kb" received all 3 colon-suffixed points without spawning new splinter topics.
	if got := len(topicFileOf(t, e, "kb").Pending); got != 3 {
		t.Fatalf("kb pending = %d, want 3", got)
	}

	// New English and Chinese topics each collapsed multiple colon-suffixed variants into one topic.
	enSlug := Slug("Deployment Pipeline")
	if got := len(topicFileOf(t, e, enSlug).Pending); got != 2 {
		t.Fatalf("Deployment Pipeline pending = %d, want 2", got)
	}
	if topic, ok := e.Store.Topic(enSlug); !ok || topic.Name != "Deployment Pipeline" {
		t.Fatalf("Deployment Pipeline topic = %+v, ok=%v", topic, ok)
	}

	zhSlug := Slug("发布治理")
	if got := len(topicFileOf(t, e, zhSlug).Pending); got != 2 {
		t.Fatalf("发布治理 pending = %d, want 2", got)
	}
	if topic, ok := e.Store.Topic(zhSlug); !ok || topic.Name != "发布治理" {
		t.Fatalf("发布治理 topic = %+v, ok=%v", topic, ok)
	}

	// Legitimate version tag title stayed intact.
	pgSlug := Slug("postgres:16")
	if topic, ok := e.Store.Topic(pgSlug); !ok || topic.Name != "postgres:16" {
		t.Fatalf("postgres:16 topic = %+v, ok=%v", topic, ok)
	}

	// Total topics: kb + Deployment Pipeline + 发布治理 + postgres:16 = 4 (no splinters, colon-only dropped).
	if topics := e.Store.Topics(); len(topics) != 4 {
		names := make([]string, 0, len(topics))
		for _, tp := range topics {
			names = append(names, tp.Slug+"("+tp.Name+")")
		}
		t.Fatalf("got %d topics %v, want 4", len(topics), names)
	}
}
