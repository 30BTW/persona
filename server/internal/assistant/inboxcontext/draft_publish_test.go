package inboxcontext

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestDraftPublishContextAndDecode(t *testing.T) {
	if pub, txt, by := DraftPublish(context.Background()); pub || txt != "" || by != "" {
		t.Fatalf("bare context = (%v, %q, %q), want (false, \"\", \"\")", pub, txt, by)
	}
	ctx := WithDraftPublish(context.Background(), "  I will check after lunch.  ", "work-context")
	if pub, txt, by := DraftPublish(ctx); !pub || txt != "I will check after lunch." || by != "work-context" {
		t.Fatalf("WithDraftPublish = (%v, %q, %q), want (true, trimmed, work-context)", pub, txt, by)
	}

	ins, txt, pub := DecodeDraftRequest(strings.NewReader(`{"instruction":"tell Alex later","text":"  After lunch  ","publish_suggestion":true}`))
	if ins != "tell Alex later" || txt != "After lunch" || !pub {
		t.Fatalf("DecodeDraftRequest = (%q, %q, %v)", ins, txt, pub)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/id/draft", strings.NewReader(`{"instruction":"later","text":"After lunch","publish_suggestion":true}`))
	req.Header.Set(assistantwire.RoleHeader, "extension")
	req.Header.Set(assistantwire.ExtensionHeader, "work-context")
	dctx, gotIns := DraftRequestContext(context.Background(), req)
	if gotIns != "later" {
		t.Fatalf("DraftRequestContext instruction = %q", gotIns)
	}
	if p, fb, by := DraftPublish(dctx); !p || fb != "After lunch" || by != "work-context" {
		t.Fatalf("DraftRequestContext publish = (%v, %q, %q)", p, fb, by)
	}
}

func TestCompleteOrFallbackDraftAndResponseHelpers(t *testing.T) {
	errUnconf := errors.New("unconfigured")
	isUnconf := func(err error) bool { return errors.Is(err, errUnconf) }

	// Direct fallback when no instruction is given and publish_suggestion=true.
	pctx := WithDraftPublish(context.Background(), "Will check by 2pm.", "work-context")
	got, err := CompleteOrFallbackDraft(pctx, "", false, func() (string, error) {
		t.Fatal("complete should not run when direct fallback applies")
		return "", nil
	}, isUnconf)
	if err != nil || got != "Will check by 2pm." {
		t.Fatalf("direct fallback = (%q, %v)", got, err)
	}

	// Model unconfigured falls back to supplied text when publish_suggestion=true.
	got, err = CompleteOrFallbackDraft(pctx, "tell them 2pm", false, func() (string, error) {
		return "", errUnconf
	}, isUnconf)
	if err != nil || got != "Will check by 2pm." {
		t.Fatalf("unconfigured fallback = (%q, %v)", got, err)
	}

	// WriteDraftSuccess encodes text + optional suggestion_version.
	rec := httptest.NewRecorder()
	WriteDraftSuccess(rec, "Hello", 3)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"suggestion_version":3`) {
		t.Fatalf("WriteDraftSuccess = %d %s", rec.Code, rec.Body.String())
	}

	// AIVisibleFilterConfig fails closed with 503 when config cannot be loaded.
	rec2 := httptest.NewRecorder()
	cfg, prov, ok := AIVisibleFilterConfig(rec2, context.Background(), true, func(context.Context) (*assistantwire.InboxVisibilityConfig, error) {
		return nil, errors.New("db down")
	}, nil, errors.New("inbox unavailable"))
	if ok || cfg != nil || prov != nil || rec2.Code != http.StatusServiceUnavailable {
		t.Fatalf("AIVisibleFilterConfig failure = (%v, %v, %v, %d)", cfg, prov, ok, rec2.Code)
	}
}

func TestItemMentionedAndIsExtensionRequest(t *testing.T) {
	for _, tc := range []struct {
		name   string
		kind   string
		lark   *assistantwire.InboxLark
		doc    *assistantwire.InboxDoc
		moment *assistantwire.InboxMoment
		want   bool
	}{
		{"lark_at_me", "mention", &assistantwire.InboxLark{AtMe: true}, nil, nil, true},
		{"lark_at_all_only", "mention", &assistantwire.InboxLark{AtAll: true, MentionPosition: "12"}, nil, nil, false},
		{"lark_at_all_and_at_me", "mention", &assistantwire.InboxLark{AtAll: true, AtMe: true, MentionPosition: "14"}, nil, nil, true},
		{"lark_mention_pos_without_at_all", "group", &assistantwire.InboxLark{MentionPosition: "15"}, nil, nil, true},
		{"lark_plain_group", "group", &assistantwire.InboxLark{IsGroup: true}, nil, nil, false},
		{"doc_mention", "doc", nil, &assistantwire.InboxDoc{Notice: "mention"}, nil, true},
		{"doc_comment", "doc", nil, &assistantwire.InboxDoc{Notice: "comment"}, nil, false},
		{"moment_at_in_comment", "moment", nil, nil, &assistantwire.InboxMoment{Notice: "atInComment"}, true},
		{"moment_comment", "moment", nil, nil, &assistantwire.InboxMoment{Notice: "comment"}, false},
		{"generic_connector_mention", "mention", nil, nil, nil, true},
		{"generic_connector_group", "group", nil, nil, nil, false},
	} {
		if got := ItemMentioned(tc.kind, tc.lark, tc.doc, tc.moment); got != tc.want {
			t.Errorf("%s: ItemMentioned() = %v, want %v", tc.name, got, tc.want)
		}
	}

	reqFull := httptest.NewRequest(http.MethodGet, "/api/v1/inbox", nil)
	reqFull.Header.Set(assistantwire.RoleHeader, "full")
	if IsExtensionRequest(reqFull) {
		t.Fatal("full-role request classified as extension")
	}
	reqExtRole := httptest.NewRequest(http.MethodGet, "/api/v1/inbox", nil)
	reqExtRole.Header.Set(assistantwire.RoleHeader, "extension")
	if !IsExtensionRequest(reqExtRole) {
		t.Fatal("extension-role request not classified as extension")
	}
	reqExtHeader := httptest.NewRequest(http.MethodGet, "/api/v1/inbox", nil)
	reqExtHeader.Header.Set(assistantwire.RoleHeader, "full")
	reqExtHeader.Header.Set(assistantwire.ExtensionHeader, "work-context")
	if !IsExtensionRequest(reqExtHeader) {
		t.Fatal("request with ExtensionHeader not classified as extension")
	}
}

func TestCheckExtensionSuggestionConfirmAndPartitionVisibleTargets(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/id/suggestion", nil)
	req.Header.Set(assistantwire.RoleHeader, "extension")
	rec := httptest.NewRecorder()
	if CheckExtensionSuggestionConfirm(rec, req, "confirm", "confirm") {
		t.Fatal("extension confirm should be refused")
	}
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), CodeExtensionConfirmForbidden) ||
		!strings.Contains(rec.Body.String(), "extensions cannot confirm inbox suggestions") {
		t.Fatalf("unexpected extension confirm refusal: %d %s", rec.Code, rec.Body.String())
	}

	kept, hidden, err := PartitionVisibleTargets([]string{"v1", "h1", "h1", "v2"}, func(s string) string { return s },
		func(id string) (bool, error) { return id != "h1", nil })
	if err != nil || len(kept) != 2 || kept[0] != "v1" || kept[1] != "v2" || len(hidden) != 1 || hidden[0] != "h1" {
		t.Fatalf("PartitionVisibleTargets = (%v, %v, %v)", kept, hidden, err)
	}

	visCfg := &assistantwire.InboxVisibilityConfig{Sources: []string{"lark"}}
	ctx := WithBulkVisibility(context.Background(), visCfg, map[string]bool{"lark": true})
	gotCfg, gotAllowed, ok := BulkVisibility(ctx)
	if !ok || gotCfg != visCfg || !gotAllowed["lark"] {
		t.Fatalf("BulkVisibility = (%v, %v, %v)", gotCfg, gotAllowed, ok)
	}

	type skip struct{ id string }
	skips := []skip{{id: "missing-2"}, {id: "stale-3"}, {id: "hidden-1"}, {id: "hidden-4"}}
	OrderSkips(skips, func(s skip) string { return s.id }, map[string]int{
		"hidden-1": 0, "missing-2": 1, "stale-3": 2, "hidden-4": 3,
	})
	wantOrder := []string{"hidden-1", "missing-2", "stale-3", "hidden-4"}
	for i, w := range wantOrder {
		if skips[i].id != w {
			t.Fatalf("OrderSkips[%d] = %q, want %q (all=%v)", i, skips[i].id, w, skips)
		}
	}

	// ExtensionRuleVisible enforces chat-only rules under an active boundary and fails closed on DirectChats.
	boundCfg := &assistantwire.InboxVisibilityConfig{
		Sources:     []string{"lark", "extconn"},
		Chats:       []string{"chat-hidden"},
		DirectChats: true,
	}
	allowed := map[string]bool{"lark": true, "mail": true}
	isPubGroup := func(src, id string) bool { return src == "lark" && id == "chat-public" }
	if ExtensionRuleVisible("lark", "sender", "ou_1", boundCfg, allowed, isPubGroup) {
		t.Fatal("cross-chat sender rule must be hidden while visibility boundary applies")
	}
	if ExtensionRuleVisible("lark", "repo", "org/repo", boundCfg, allowed, isPubGroup) {
		t.Fatal("cross-chat repo rule must be hidden while visibility boundary applies")
	}
	if ExtensionRuleVisible("lark", "chat", "chat-hidden", boundCfg, allowed, isPubGroup) {
		t.Fatal("explicitly hidden chat rule must be hidden")
	}
	if ExtensionRuleVisible("lark", "chat", "dm-unknown", boundCfg, allowed, isPubGroup) {
		t.Fatal("unknown chat under DirectChats=true must fail closed")
	}
	if ExtensionRuleVisible("extconn", "chat", "extchat", boundCfg, allowed, isPubGroup) {
		t.Fatal("undeclared connector rule must be hidden")
	}
	if !ExtensionRuleVisible("lark", "chat", "chat-public", boundCfg, allowed, isPubGroup) {
		t.Fatal("visible group chat rule should be visible")
	}
	if !ExtensionRuleVisible("mail", "sender", "a@example.com", boundCfg, allowed, isPubGroup) {
		t.Fatal("unbounded source sender rule should stay visible")
	}
	if errExtensionRuleForbidden.Error() == "" || errExtensionConfirmForbidden.Error() == "" {
		t.Fatal("localized extension forbidden error messages must be non-empty")
	}
}
