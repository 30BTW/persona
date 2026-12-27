package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

var printfVerbRe = regexp.MustCompile(`%[%a-zA-Z]`)

func extractPrintfVerbs(s string) []string {
	raw := printfVerbRe.FindAllString(s, -1)
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if v == "%%" {
			continue
		}
		out = append(out, v)
	}
	return out
}

func containsJapaneseRune(s string) bool {
	for _, r := range s {
		if unicode.In(r, unicode.Hiragana, unicode.Katakana, unicode.Han) {
			return true
		}
	}
	return false
}

func TestTextsForLocaleResolutionAndCompleteness(t *testing.T) {
	zh := textsFor("zh-Hans")
	en := textsFor("en")
	ja := textsFor("ja")

	cases := []struct {
		locale string
		want   uiTexts
	}{
		{"", zh},
		{"   ", zh},
		{"zh", zh},
		{"zh-CN", zh},
		{"zh-Hans", zh},
		{"zh_TW", zh},
		{"ZH-hant", zh},
		{"ja", ja},
		{"ja-JP", ja},
		{"ja_JP", ja},
		{"JA-jp", ja},
		{" ja-JP ", ja},
		{"en", en},
		{"en-US", en},
		{"fr-FR", en},
		{"ko", en},
		{"jam", en},
	}
	for _, tc := range cases {
		got := textsFor(tc.locale)
		if got != tc.want {
			t.Errorf("textsFor(%q) resolved to title=%q, want title=%q", tc.locale, got.title, tc.want.title)
		}
	}
	if got := safePageTaskTitle("", "ja-JP", 120); got != "（無題）" {
		t.Errorf("safePageTaskTitle empty ja-JP = %q, want （無題）", got)
	}
	if got := safePageListTitle("", "ja-JP", 120); got != "（無題リスト）" {
		t.Errorf("safePageListTitle empty ja-JP = %q, want （無題リスト）", got)
	}
	if got := safePageListTitle("", "jam", 120); got != "(untitled list)" {
		t.Errorf("safePageListTitle empty jam = %q, want (untitled list)", got)
	}

	vZH := reflect.ValueOf(zh)
	vEN := reflect.ValueOf(en)
	vJA := reflect.ValueOf(ja)
	typ := vJA.Type()

	for i := 0; i < typ.NumField(); i++ {
		name := typ.Field(i).Name
		sZH := vZH.Field(i).String()
		sEN := vEN.Field(i).String()
		sJA := vJA.Field(i).String()

		if strings.TrimSpace(sZH) == "" || strings.TrimSpace(sEN) == "" || strings.TrimSpace(sJA) == "" {
			t.Errorf("field %s has empty translation (zh=%q en=%q ja=%q)", name, sZH, sEN, sJA)
		}
		// Only the JSON template placeholder is identical across locales.
		if name != "personalStep2Ph" {
			if sJA == sEN {
				t.Errorf("field %s in ja fell back to English: %q", name, sJA)
			}
			if !containsJapaneseRune(sJA) {
				t.Errorf("field %s in ja has no Japanese characters: %q", name, sJA)
			}
		}

		enVerbs := extractPrintfVerbs(sEN)
		zhVerbs := extractPrintfVerbs(sZH)
		jaVerbs := extractPrintfVerbs(sJA)
		if !reflect.DeepEqual(jaVerbs, enVerbs) {
			t.Errorf("field %s format verbs mismatch: ja=%v en=%v (ja=%q)", name, jaVerbs, enVerbs, sJA)
		}
		if !reflect.DeepEqual(zhVerbs, enVerbs) {
			t.Errorf("field %s format verbs mismatch: zh=%v en=%v (zh=%q)", name, zhVerbs, enVerbs, sZH)
		}
	}
}

func TestPageJapaneseLocalizationAndViewBounds(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-ja-page", "expires_in": 3600})
	}))
	defer oauthSrv.Close()

	allLists := make([]taskList, 0, 65)
	for i := 0; i < 65; i++ {
		allLists = append(allLists, taskList{
			ID:    fmt.Sprintf("list-%03d", i),
			Title: fmt.Sprintf("List %03d", i),
		})
	}

	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/users/@me/lists" {
			_ = json.NewEncoder(w).Encode(map[string]any{"items": allLists})
			return
		}
		if strings.HasPrefix(r.URL.Path, "/lists/") && strings.HasSuffix(r.URL.Path, "/tasks") {
			listID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/lists/"), "/tasks")
			title := "Task in " + listID
			if listID == "list-055" {
				title = "Omitted List 55 Task"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []task{{
					ID:     "task-" + listID,
					Title:  title,
					Status: "needsAction",
				}},
			})
			return
		}
		if strings.Contains(r.URL.Path, "/tasks/") {
			_ = json.NewEncoder(w).Encode(task{
				ID:     "task-list-000",
				Title:  "Sample Task",
				Notes:  "Memo",
				Status: "needsAction",
				Due:    "2026-12-30T00:00:00.000Z",
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer tasksSrv.Close()

	a, _ := newTestApp(t, oauthSrv.URL, tasksSrv.URL)
	ctx := context.Background()

	// 1. "all" view in ja and ja-JP discloses partial 50/65 scan in Japanese and passes wire.CheckView.
	for _, loc := range []string{"ja", "ja-JP"} {
		vAll, err := a.render(ctx, &ext.UIRequest{UIParams: wire.UIParams{
			Locale: loc, TZ: "Asia/Tokyo", State: ext.EncodeState(pageState{View: "all"}),
		}})
		if err != nil {
			t.Fatalf("render %s all: %v", loc, err)
		}
		if err := wire.CheckView(vAll); err != nil {
			t.Fatalf("%s all failed wire.CheckView: %v", loc, err)
		}
		rawBytes, _ := json.Marshal(vAll)
		raw := string(rawBytes)
		for _, want := range []string{
			"Google タスク",
			"すべて (50+)",
			"今日 (0+)",
			"期限超過 (0+)",
			"近日 (0+)",
			"先頭50/65件",
			"15件を省略",
			"すべてのリストを表示（65）",
			"新規タスク",
			"注：Google Tasks API v1",
		} {
			if !strings.Contains(raw, want) {
				t.Fatalf("%s all view missing Japanese text %q:\n%s", loc, want, raw)
			}
		}
		for _, forbidden := range []string{"Partial results:", "Browse all lists", "All (50+)", "New task", "Disconnect"} {
			if strings.Contains(raw, forbidden) {
				t.Fatalf("%s all view leaked English fallback %q:\n%s", loc, forbidden, raw)
			}
		}
	}

	// 2. Paginated "lists" view under ja-JP renders Japanese titles, pagination buttons, and loads omitted list-055.
	vLists0, err := a.render(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "ja-JP", TZ: "Asia/Tokyo", State: ext.EncodeState(pageState{View: "lists"}),
	}})
	if err != nil {
		t.Fatalf("render ja-JP lists page 0: %v", err)
	}
	if err := wire.CheckView(vLists0); err != nil {
		t.Fatalf("ja-JP lists page 0 failed wire.CheckView: %v", err)
	}
	rawLists0Bytes, _ := json.Marshal(vLists0)
	rawLists0 := string(rawLists0Bytes)
	for _, want := range []string{"リスト（1〜50/65件）", "次のリスト →"} {
		if !strings.Contains(rawLists0, want) {
			t.Fatalf("ja-JP lists page 0 missing %q:\n%s", want, rawLists0)
		}
	}
	for _, forbidden := range []string{"Lists (", "Next lists"} {
		if strings.Contains(rawLists0, forbidden) {
			t.Fatalf("ja-JP lists page 0 leaked English %q:\n%s", forbidden, rawLists0)
		}
	}

	resLists1, err := a.action(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "ja-JP", TZ: "Asia/Tokyo", State: vLists0.State,
		Action: "list-page", Values: map[string]string{"page": "1"},
	}})
	if err != nil {
		t.Fatalf("action ja-JP list-page 1: %v", err)
	}
	if err := wire.CheckView(resLists1.View); err != nil {
		t.Fatalf("ja-JP lists page 1 failed wire.CheckView: %v", err)
	}
	rawLists1Bytes, _ := json.Marshal(resLists1.View)
	rawLists1 := string(rawLists1Bytes)
	for _, want := range []string{"リスト（51〜65/65件）", "← 前のリスト", "list-055"} {
		if !strings.Contains(rawLists1, want) {
			t.Fatalf("ja-JP lists page 1 missing %q:\n%s", want, rawLists1)
		}
	}
	if strings.Contains(rawLists1, "Previous lists") {
		t.Fatalf("ja-JP lists page 1 leaked English:\n%s", rawLists1)
	}

	resSelect55, err := a.action(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "ja-JP", TZ: "Asia/Tokyo", State: resLists1.View.State,
		Action: "select-list", Values: map[string]string{"id": "list-055"},
	}})
	if err != nil {
		t.Fatalf("action ja-JP select-list list-055: %v", err)
	}
	if err := wire.CheckView(resSelect55.View); err != nil {
		t.Fatalf("ja-JP select-list list-055 failed wire.CheckView: %v", err)
	}
	rawSelect55Bytes, _ := json.Marshal(resSelect55.View)
	if !strings.Contains(string(rawSelect55Bytes), "Omitted List 55 Task") {
		t.Fatalf("ja-JP select-list list-055 missing task:\n%s", rawSelect55Bytes)
	}

	// 3. Secondary modes (create, review, detail, confirm-delete, setup-personal, reauth) in ja pass wire.CheckView.
	modes := []struct {
		name      string
		st        pageState
		want      string
		forbidden string
	}{
		{"create", pageState{Mode: "create", ListID: "list-000"}, "新規タスク", "New task"},
		{"review", pageState{Mode: "review", ActionSeed: "seed-ja-1", Draft: createArgs{Title: "確認テスト", TaskListID: "list-000", Due: "2026-12-30"}}, "作成を確定", "Confirm create"},
		{"detail", pageState{Mode: "detail", ListID: "list-000", TaskID: "task-list-000", ActionSeed: "seed-ja-2"}, "完了にする", "Mark complete"},
		{"confirm-delete", pageState{Mode: "confirm-delete", ListID: "list-000", TaskID: "task-list-000", ActionSeed: "seed-ja-3"}, "完全に削除", "Confirm delete"},
		{"setup-personal", pageState{Mode: "setup-personal"}, "ステップ1：", "Step 1:"},
		{"reauth", pageState{Mode: "reauth"}, "ステップ3：", "Step 3:"},
	}
	for _, tc := range modes {
		v, err := a.render(ctx, &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "ja", TZ: "Asia/Tokyo", State: ext.EncodeState(tc.st),
		}})
		if err != nil {
			t.Fatalf("render ja mode %s: %v", tc.name, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("ja mode %s failed wire.CheckView: %v", tc.name, err)
		}
		rawBytes, _ := json.Marshal(v)
		raw := string(rawBytes)
		if !strings.Contains(raw, tc.want) {
			t.Fatalf("ja mode %s missing %q:\n%s", tc.name, tc.want, raw)
		}
		if strings.Contains(raw, tc.forbidden) {
			t.Fatalf("ja mode %s leaked English %q:\n%s", tc.name, tc.forbidden, raw)
		}
	}

	// 4. Error diagnostic views in ja render Japanese copy and pass wire.CheckView.
	jaTexts := textsFor("ja")
	diagCases := []struct {
		name string
		err  error
		want string
	}{
		{"service_disabled", fmt.Errorf("%w: disabled", errServiceDisabled), jaTexts.errTitleServiceDisabled},
		{"insufficient_scope", fmt.Errorf("%w: scope", errInsufficientScope), jaTexts.errTitleInsufficientScope},
		{"auth_expired", fmt.Errorf("%w: revoked", errAuth), jaTexts.errTitleAuthExpired},
		{"upstream", errors.New("boom"), jaTexts.errTitleUpstream},
	}
	for _, tc := range diagCases {
		v := a.errorDiagnosticView(a.snapshotClient(), jaTexts, pageState{View: "all"}, tc.err)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("ja diagnostic view %s failed wire.CheckView: %v", tc.name, err)
		}
		rawBytes, _ := json.Marshal(v)
		if !strings.Contains(string(rawBytes), tc.want) {
			t.Fatalf("ja diagnostic view %s missing %q:\n%s", tc.name, tc.want, rawBytes)
		}
	}

	// 5. Upstream list pagination cap (both <=50 lists and >50 lists), 2-page task cap, and >100 display cap in ja.
	var listPages atomic.Int32
	var taskPages atomic.Int32
	manyTasks := make([]task, 110)
	for i := range manyTasks {
		manyTasks[i] = task{
			ID:     fmt.Sprintf("mt-%03d", i),
			Title:  fmt.Sprintf("Many Task %03d", i),
			Status: "needsAction",
		}
	}
	cappedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/users/@me/lists" {
			n := listPages.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items":         []taskList{{ID: fmt.Sprintf("p%d", n), Title: fmt.Sprintf("Paged %d", n)}},
				"nextPageToken": fmt.Sprintf("tok-%d", n+1),
			})
			return
		}
		if r.URL.Path == "/lists/p1/tasks" {
			tn := taskPages.Add(1)
			items := manyTasks
			if tn > 1 {
				items = []task{{ID: fmt.Sprintf("mt-p%d", tn), Title: "Page 2 Task", Status: "needsAction"}}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items":         items,
				"nextPageToken": fmt.Sprintf("more-tasks-%d", tn+1),
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []task{}})
	}))
	defer cappedSrv.Close()

	aCapped, _ := newTestApp(t, oauthSrv.URL, cappedSrv.URL)
	vCapped, err := aCapped.render(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "ja", TZ: "Asia/Tokyo", State: ext.EncodeState(pageState{View: "all"}),
	}})
	if err != nil {
		t.Fatalf("render ja capped view: %v", err)
	}
	if err := wire.CheckView(vCapped); err != nil {
		t.Fatalf("ja capped view failed wire.CheckView: %v", err)
	}
	rawCappedBytes, _ := json.Marshal(vCapped)
	rawCapped := string(rawCappedBytes)
	for _, want := range []string{
		"上位リストのページ取得は6件で上限に達しました",
		"2ページの取得上限を超えた",
		"一致するタスクの先頭100/",
	} {
		if !strings.Contains(rawCapped, want) {
			t.Fatalf("ja capped view missing Japanese notice %q:\n%s", want, rawCapped)
		}
	}
	if strings.Contains(rawCapped, "Partial results:") || strings.Contains(rawCapped, "Showing the first") {
		t.Fatalf("ja capped view leaked English notices:\n%s", rawCapped)
	}

	// Also verify >50 lists AND upstream pagination truncation together (partialListsMoreNoteFmt) in ja.
	var bigPages atomic.Int32
	bigCappedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/users/@me/lists" {
			n := bigPages.Add(1)
			chunk := make([]taskList, 10)
			for i := range chunk {
				id := fmt.Sprintf("bp%d-%02d", n, i)
				chunk[i] = taskList{ID: id, Title: "Big " + id}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items":         chunk,
				"nextPageToken": fmt.Sprintf("big-tok-%d", n+1),
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []task{}})
	}))
	defer bigCappedSrv.Close()

	aBigCapped, _ := newTestApp(t, oauthSrv.URL, bigCappedSrv.URL)
	vBigCapped, err := aBigCapped.render(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "ja-JP", TZ: "Asia/Tokyo", State: ext.EncodeState(pageState{View: "all"}),
	}})
	if err != nil {
		t.Fatalf("render ja-JP big capped view: %v", err)
	}
	if err := wire.CheckView(vBigCapped); err != nil {
		t.Fatalf("ja-JP big capped view failed wire.CheckView: %v", err)
	}
	rawBigBytes, _ := json.Marshal(vBigCapped)
	rawBig := string(rawBigBytes)
	for _, want := range []string{"先頭50/60+件", "10+件を省略", "すべてのリストを表示（60+）"} {
		if !strings.Contains(rawBig, want) {
			t.Fatalf("ja-JP big capped view missing %q:\n%s", want, rawBig)
		}
	}
	// Also verify createView shows Japanese upstreamListsTruncatedFmt and passes wire.CheckView.
	vCreateCapped, err := aBigCapped.render(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "ja", TZ: "Asia/Tokyo", State: ext.EncodeState(pageState{Mode: "create"}),
	}})
	if err != nil {
		t.Fatalf("render ja create capped view: %v", err)
	}
	if err := wire.CheckView(vCreateCapped); err != nil {
		t.Fatalf("ja create capped view failed wire.CheckView: %v", err)
	}
	rawCreateCappedBytes, _ := json.Marshal(vCreateCapped)
	if !strings.Contains(string(rawCreateCappedBytes), "上位リストのページ取得は60件で上限に達しました") {
		t.Fatalf("ja create capped view missing Japanese upstream truncation notice:\n%s", rawCreateCappedBytes)
	}
}
