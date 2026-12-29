package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/cards"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/i18n"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/store"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/weigh"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestReadChatReevaluatesCollectAfterResDaySnap(t *testing.T) {
	t.Run("incremental_snap_to_floor_does_not_recollect", func(t *testing.T) {
		hub := stubCallerFunc(func(_ context.Context, method string, params, out any) error {
			if method != "kb.day" {
				return fmt.Errorf("unexpected method %s", method)
			}
			p := params.(wire.KBDayParams)
			if p.Day == "2026-12-10" {
				// Metadata updated on Dec 10, but latest message day snapped back to already-read floor Dec 8.
				*out.(*wire.KBDayResult) = wire.KBDayResult{
					Day:        "2026-12-08",
					Prev:       "2026-12-07",
					SentOrigin: "available",
					Messages:   []wire.KBDayMessage{{N: 1, Text: "10:00 我: 已经读过的话"}},
				}
				return nil
			}
			return fmt.Errorf("unexpected day %s", p.Day)
		})
		s := state{hub: hub, tz: time.UTC, now: func() time.Time { return testNow }}
		c := wire.KBEntry{Kind: "chats", ID: "chat-1", Source: "lark", Extra: "dm", Updated: at("2026-12-10", 9)}
		rep := &scanReport{}
		lines, newest, _, complete := readChat(context.Background(), s, c, "dm", "2026-12-08", true, rep)
		if !complete {
			t.Fatalf("expected complete read")
		}
		if len(lines) != 0 || newest != "" {
			t.Fatalf("snapped floor day was re-collected: lines=%+v newest=%q", lines, newest)
		}
	})

	t.Run("full_scan_snap_before_since_floor_is_skipped", func(t *testing.T) {
		hub := stubCallerFunc(func(_ context.Context, method string, params, out any) error {
			if method != "kb.day" {
				return fmt.Errorf("unexpected method %s", method)
			}
			*out.(*wire.KBDayResult) = wire.KBDayResult{
				Day:        "2026-10-15",
				Prev:       "",
				SentOrigin: "available",
				Messages:   []wire.KBDayMessage{{N: 1, Text: "10:00 我: 窗口外的旧消息"}},
			}
			return nil
		})
		s := state{hub: hub, tz: time.UTC, now: func() time.Time { return testNow }}
		c := wire.KBEntry{Kind: "chats", ID: "chat-2", Source: "lark", Extra: "dm", Updated: at("2026-11-02", 9)}
		rep := &scanReport{}
		lines, newest, _, complete := readChat(context.Background(), s, c, "dm", "2026-11-01", false, rep)
		if !complete {
			t.Fatalf("expected complete read")
		}
		if len(lines) != 0 || newest != "" {
			t.Fatalf("pre-window snapped day was collected: lines=%+v newest=%q", lines, newest)
		}
	})
}

func TestReadChatPaginationAnomaliesDoNotAdvanceWatermark(t *testing.T) {
	newState := func(hub caller) state {
		return state{
			hub:     hub,
			tz:      time.UTC,
			cfg:     Config{MaxChats: 10, InternalSources: []string{"lark"}},
			granted: map[string]bool{"kb.read": true, "sent.read": true},
			now:     func() time.Time { return testNow },
		}
	}

	t.Run("res_day_revisits_seen_day_marks_incomplete_and_keeps_watermark", func(t *testing.T) {
		hub := stubCallerFunc(func(_ context.Context, method string, params, out any) error {
			switch method {
			case "kb.list":
				*out.(*wire.KBListResult) = wire.KBListResult{
					Items: []wire.KBEntry{{Kind: "chats", ID: "chat-loop-day", Source: "lark", Extra: "dm", Updated: at("2026-12-10", 9)}},
				}
				return nil
			case "kb.day":
				p := params.(wire.KBDayParams)
				switch p.Day {
				case "2026-12-10":
					*out.(*wire.KBDayResult) = wire.KBDayResult{
						Day: "2026-12-10", Prev: "2026-12-09", SentOrigin: "available",
						Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 我: 好的我看下哈"}},
					}
					return nil
				case "2026-12-09":
					// Broken hub snaps back to an already visited day before reaching floor.
					*out.(*wire.KBDayResult) = wire.KBDayResult{
						Day: "2026-12-10", Prev: "2026-12-08", SentOrigin: "available",
						Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 我: 重复返回的一天"}},
					}
					return nil
				default:
					return fmt.Errorf("unexpected day %s", p.Day)
				}
			default:
				return fmt.Errorf("unexpected method %s", method)
			}
		})
		s := newState(hub)
		c := wire.KBEntry{Kind: "chats", ID: "chat-loop-day", Source: "lark", Extra: "dm", Updated: at("2026-12-10", 9)}
		_, newest, _, complete := readChat(context.Background(), s, c, "dm", "2026-12-05", true, &scanReport{})
		if complete {
			t.Fatalf("readChat returned complete=true on repeated res.Day (newest=%q)", newest)
		}

		wm := watermarks{Chats: map[string]string{"chat-loop-day": "2026-12-05"}}
		_, allComplete, err := collectAsOwner(context.Background(), s, at("2026-12-01", 0), &wm, true, &scanReport{})
		if err != nil {
			t.Fatalf("collectAsOwner: %v", err)
		}
		if allComplete {
			t.Fatalf("collectAsOwner returned complete=true despite repeated res.Day")
		}
		if wm.Chats["chat-loop-day"] != "2026-12-05" {
			t.Fatalf("watermark advanced on repeated res.Day: got %q, want %q", wm.Chats["chat-loop-day"], "2026-12-05")
		}
	})

	for _, tc := range []struct {
		name  string
		pages map[string]wire.KBDayResult
	}{
		{
			name: "res_prev_equals_day_self_loop",
			pages: map[string]wire.KBDayResult{
				"2026-12-10": {
					Day: "2026-12-10", Prev: "2026-12-10", SentOrigin: "available",
					Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 我: 好的我看下哈"}},
				},
			},
		},
		{
			name: "res_prev_greater_than_day_non_monotonic",
			pages: map[string]wire.KBDayResult{
				"2026-12-10": {
					Day: "2026-12-10", Prev: "2026-12-11", SentOrigin: "available",
					Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 我: 好的我看下哈"}},
				},
			},
		},
		{
			name: "res_prev_revisits_seen_day_cycle",
			pages: map[string]wire.KBDayResult{
				"2026-12-10": {
					Day: "2026-12-10", Prev: "2026-12-09", SentOrigin: "available",
					Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 我: 第一天消息"}},
				},
				"2026-12-09": {
					// Suppose res.Day unexpectedly jumps forward to 2026-12-12 and res.Prev points back to already-seen 2026-12-10,
					// exercising the seenDays[res.Prev] branch even though res.Prev < day.
					Day: "2026-12-12", Prev: "2026-12-10", SentOrigin: "available",
					Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 我: 环形分页消息"}},
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := stubCallerFunc(func(_ context.Context, method string, params, out any) error {
				switch method {
				case "kb.list":
					*out.(*wire.KBListResult) = wire.KBListResult{
						Items: []wire.KBEntry{{Kind: "chats", ID: "chat-prev-bad", Source: "lark", Extra: "dm", Updated: at("2026-12-10", 9)}},
					}
					return nil
				case "kb.day":
					p := params.(wire.KBDayParams)
					res, ok := tc.pages[p.Day]
					if !ok {
						return fmt.Errorf("unexpected day %s", p.Day)
					}
					*out.(*wire.KBDayResult) = res
					return nil
				default:
					return fmt.Errorf("unexpected method %s", method)
				}
			})
			s := newState(hub)
			c := wire.KBEntry{Kind: "chats", ID: "chat-prev-bad", Source: "lark", Extra: "dm", Updated: at("2026-12-10", 9)}
			_, newest, _, complete := readChat(context.Background(), s, c, "dm", "2026-12-05", true, &scanReport{})
			if complete {
				t.Fatalf("readChat returned complete=true on %s (newest=%q)", tc.name, newest)
			}

			wm := watermarks{Chats: map[string]string{"chat-prev-bad": "2026-12-05"}}
			_, allComplete, err := collectAsOwner(context.Background(), s, at("2026-12-01", 0), &wm, true, &scanReport{})
			if err != nil {
				t.Fatalf("collectAsOwner: %v", err)
			}
			if allComplete {
				t.Fatalf("collectAsOwner returned complete=true despite %s", tc.name)
			}
			if wm.Chats["chat-prev-bad"] != "2026-12-05" {
				t.Fatalf("watermark advanced on %s: got %q, want %q", tc.name, wm.Chats["chat-prev-bad"], "2026-12-05")
			}
		})
	}

	t.Run("normal_empty_prev_marks_complete_and_advances_watermark", func(t *testing.T) {
		hub := stubCallerFunc(func(_ context.Context, method string, params, out any) error {
			switch method {
			case "kb.list":
				*out.(*wire.KBListResult) = wire.KBListResult{
					Items: []wire.KBEntry{{Kind: "chats", ID: "chat-ok", Source: "lark", Extra: "dm", Updated: at("2026-12-10", 9)}},
				}
				return nil
			case "kb.day":
				p := params.(wire.KBDayParams)
				switch p.Day {
				case "2026-12-10":
					*out.(*wire.KBDayResult) = wire.KBDayResult{
						Day: "2026-12-10", Prev: "2026-12-09", SentOrigin: "available",
						Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 我: 今天先这样"}},
					}
					return nil
				case "2026-12-09":
					*out.(*wire.KBDayResult) = wire.KBDayResult{
						Day: "2026-12-09", Prev: "", SentOrigin: "available",
						Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 我: 昨天最早一条"}},
					}
					return nil
				default:
					return fmt.Errorf("unexpected day %s", p.Day)
				}
			default:
				return fmt.Errorf("unexpected method %s", method)
			}
		})
		s := newState(hub)
		c := wire.KBEntry{Kind: "chats", ID: "chat-ok", Source: "lark", Extra: "dm", Updated: at("2026-12-10", 9)}
		lines, newest, _, complete := readChat(context.Background(), s, c, "dm", "2026-12-05", true, &scanReport{})
		if !complete || newest != "2026-12-10" || len(lines) != 2 {
			t.Fatalf("readChat normal end = (lines=%d, newest=%q, complete=%v), want (2, 2026-12-10, true)", len(lines), newest, complete)
		}

		wm := watermarks{Chats: map[string]string{"chat-ok": "2026-12-05"}}
		out, allComplete, err := collectAsOwner(context.Background(), s, at("2026-12-01", 0), &wm, true, &scanReport{})
		if err != nil {
			t.Fatalf("collectAsOwner: %v", err)
		}
		if !allComplete || len(out) != 2 {
			t.Fatalf("collectAsOwner normal end = (lines=%d, complete=%v), want (2, true)", len(out), allComplete)
		}
		if wm.Chats["chat-ok"] != "2026-12-10" {
			t.Fatalf("watermark did not advance on normal archive end: got %q, want %q", wm.Chats["chat-ok"], "2026-12-10")
		}
	})
}

func TestCollectAsOwnerPropagatesContextCancelWithoutMisclassifying(t *testing.T) {
	t.Run("cancel_during_readChat_on_last_chat", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		dayCalls := 0
		hub := stubCallerFunc(func(callCtx context.Context, method string, params, out any) error {
			switch method {
			case "kb.list":
				*out.(*wire.KBListResult) = wire.KBListResult{
					Items: []wire.KBEntry{{Kind: "chats", ID: "chat-dm", Source: "lark", Extra: "dm", Updated: at("2026-12-10", 9)}},
				}
				return nil
			case "kb.day":
				dayCalls++
				if dayCalls == 1 {
					*out.(*wire.KBDayResult) = wire.KBDayResult{
						Day: "2026-12-10", Prev: "2026-12-09", SentOrigin: "available",
						Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 我: 好的我看下哈"}},
					}
					return nil
				}
				cancel()
				return callCtx.Err()
			case "style.resolve":
				return callCtx.Err()
			default:
				return fmt.Errorf("unexpected method %s", method)
			}
		})
		s := state{
			hub:     hub,
			tz:      time.UTC,
			cfg:     Config{MaxChats: 10, InternalSources: []string{"lark"}},
			granted: map[string]bool{"kb.read": true, "sent.read": true, "style.read": true},
			styleOK: true,
			now:     func() time.Time { return testNow },
		}
		wm := watermarks{Chats: map[string]string{}}
		rep := &scanReport{}
		_, _, err := collectAsOwner(ctx, s, at("2026-12-01", 0), &wm, false, rep)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("collectAsOwner after cancel in readChat = %v, want context.Canceled", err)
		}
		if rep.Counts["days_unreadable"] != 0 {
			t.Fatalf("canceled kb.day inflated days_unreadable=%d", rep.Counts["days_unreadable"])
		}
	})

	t.Run("cancel_during_chatSetting_on_last_chat", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		hub := stubCallerFunc(func(callCtx context.Context, method string, params, out any) error {
			switch method {
			case "kb.list":
				*out.(*wire.KBListResult) = wire.KBListResult{
					Items: []wire.KBEntry{{Kind: "chats", ID: "chat-dm", Source: "lark", Extra: "dm", Updated: at("2026-12-10", 9)}},
				}
				return nil
			case "kb.day":
				*out.(*wire.KBDayResult) = wire.KBDayResult{
					Day: "2026-12-10", Prev: "", SentOrigin: "available",
					Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 我: 好的我看下哈"}},
				}
				return nil
			case "style.resolve":
				cancel()
				return callCtx.Err()
			default:
				return fmt.Errorf("unexpected method %s", method)
			}
		})
		s := state{
			hub:     hub,
			tz:      time.UTC,
			cfg:     Config{MaxChats: 10, InternalSources: []string{"lark"}},
			granted: map[string]bool{"kb.read": true, "sent.read": true, "style.read": true},
			styleOK: true,
			now:     func() time.Time { return testNow },
		}
		wm := watermarks{Chats: map[string]string{}}
		_, _, err := collectAsOwner(ctx, s, at("2026-12-01", 0), &wm, false, &scanReport{})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("collectAsOwner after cancel in style.resolve = %v, want context.Canceled", err)
		}
	})
}

func TestPreviewAndBlindAbortCleanlyOnContextCancel(t *testing.T) {
	t.Run("previewCard_returns_cancel_even_after_one_success", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var once sync.Once
		hub := stubCallerFunc(func(callCtx context.Context, method string, _, out any) error {
			first := false
			once.Do(func() {
				first = true
				cancel()
			})
			if first {
				*out.(*wire.ModelCompleteResult) = wire.ModelCompleteResult{Text: "ok"}
				return nil
			}
			return callCtx.Err()
		})
		s := state{hub: hub, lang: i18n.En, tz: time.UTC}
		_, err := previewCard(ctx, s, tried{name: "To me", rules: "- brief"}, false, "Persona")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("previewCard after cancel = %v, want context.Canceled", err)
		}
	})

	t.Run("startBlind_does_not_persist_partial_test_on_cancel", func(t *testing.T) {
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		pl := New(nil)
		pl.now = func() time.Time { return testNow }
		ctx, cancel := context.WithCancel(context.Background())
		var once sync.Once
		hub := stubCallerFunc(func(callCtx context.Context, method string, _, out any) error {
			first := false
			once.Do(func() {
				first = true
				cancel()
			})
			if first {
				*out.(*wire.ModelCompleteResult) = wire.ModelCompleteResult{Text: "generated reply"}
				return nil
			}
			return callCtx.Err()
		})
		s := state{hub: hub, st: st, lang: i18n.En, tz: time.UTC, granted: map[string]bool{"models": true}}
		reals := []holdLine{
			{Text: "sounds good", Kind: "dm", Setting: "familiar", Lang: "en", Date: "2026-12-01"},
			{Text: "on it", Kind: "dm", Setting: "familiar", Lang: "en", Date: "2026-12-02"},
		}
		_, err = pl.startBlind(ctx, s, tried{name: "My voice", rules: "- short", outward: true, tier: "familiar"}, reals, 2)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("startBlind after cancel = %v, want context.Canceled", err)
		}
		if entries, _ := os.ReadDir(filepath.Join(dir, "blind")); len(entries) != 0 {
			t.Fatalf("startBlind persisted partial test files on cancel: %v", entries)
		}
	})
}

func TestToolScanReturnsContextErrOnCancelAndRejectsNegativeMonths(t *testing.T) {
	oldWait := scanWait
	scanWait = 50 * time.Millisecond
	t.Cleanup(func() { scanWait = oldWait })

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pl := New(nil)
	pl.now = func() time.Time { return testNow }
	pl.mu.Lock()
	pl.job = &scanJob{done: make(chan struct{}), report: scanReport{Phase: "classifying"}}
	pl.mu.Unlock()
	s := state{ctx: context.Background(), st: st, lang: i18n.En, tz: time.UTC, cfg: Config{Months: 3}}

	if _, err := pl.toolScan(context.Background(), s, json.RawMessage(`{"months":-2}`), ""); errCode(err) != "invalid_params" {
		t.Fatalf("negative months = %v, want invalid_params", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := pl.toolScan(ctx, s, json.RawMessage(`{"action":"status"}`), ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled toolScan = %v, want context.Canceled", err)
	}
}

func TestCheckBlindRejectsMalformedIDsAndUsesValidatedIDForRemoval(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := state{st: st, lang: i18n.En, tz: time.UTC}
	for _, bad := range []string{"bt_", "bt_bad\nline", "bt_bad\x00nul", "bt_bad:colon", "bt_a b", "bt_" + strings.Repeat("a", 80)} {
		if _, err := checkBlind(s, blindCheck{Test: bad, Picks: []int{1}}); errCode(err) != "invalid_params" {
			t.Errorf("checkBlind(%q) = %v, want invalid_params", bad, err)
		}
	}

	// Even if a stored blind test JSON carries a tampered internal ID, checkBlind removes the validated file only.
	if err := st.Save(store.Versions, []versionEntry{{Revision: 1, At: testNow, How: "save"}}); err != nil {
		t.Fatal(err)
	}
	tampered := blindTest{
		ID:      "../versions",
		Created: testNow,
		Setting: "familiar",
		Items:   []blindItem{{Text: "a", Real: true}, {Text: "b", Real: false}},
	}
	if err := st.Save(store.Blind("bt_abcdef012345"), tampered); err != nil {
		t.Fatal(err)
	}
	if _, err := checkBlind(s, blindCheck{Test: "bt_abcdef012345", Picks: []int{1}}); err != nil {
		t.Fatalf("checkBlind: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, store.Versions)); err != nil {
		t.Fatalf("versions.json was deleted via tampered blindTest.ID: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "blind", "bt_abcdef012345.json")); !os.IsNotExist(err) {
		t.Fatalf("validated blind test file was not removed: %v", err)
	}
}

func TestSaveValidationSanitizationAndOutwardBaseline(t *testing.T) {
	t.Run("rejects_invisible_only_and_oversized_fields", func(t *testing.T) {
		s := start(t, newWorld(t))
		for _, tc := range []struct {
			name string
			card map[string]any
		}{
			{"invisible_rules", map[string]any{"id": "to_owner", "rules": "\u200b\u202e\u3164"}},
			{"invisible_name", map[string]any{"id": "to_owner", "name": "\u200b\u2028", "rules": "- brief"}},
			{"oversized_rules", map[string]any{"id": "to_owner", "rules": strings.Repeat("a", cards.MaxRulesRunes+1)}},
			{"oversized_name", map[string]any{"id": "to_owner", "name": strings.Repeat("n", cards.MaxNameRunes+1), "rules": "- brief"}},
		} {
			_, err := s.try(ToolSave, map[string]any{"cards": []map[string]any{tc.card}, "reason": tc.name})
			if errCode(err) != "invalid_params" {
				t.Errorf("%s: got %v, want invalid_params", tc.name, err)
			}
		}
		if len(s.w.proposed) != 0 {
			t.Fatalf("invalid save inputs reached hub: %+v", s.w.proposed)
		}
	})

	t.Run("new_hand_written_outward_card_keeps_baseline_and_sanitizes_local_draft", func(t *testing.T) {
		s := start(t, newWorld(t))
		s.call(t, ToolSave, map[string]any{
			"cards": []map[string]any{{
				"id":    cards.AsOwnerCasual,
				"name":  "熟人\u200b卡",
				"rules": "- 简短\u202e直接",
				"examples": []map[string]string{
					{"lang": "zh-Hans", "text": "好的\u200b我看下"},
				},
			}},
			"reason": "手写熟人卡",
		})
		if len(s.w.proposed) != 1 || len(s.w.proposed[0].Cards) != 1 {
			t.Fatalf("proposed: %+v", s.w.proposed)
		}
		proposed := s.w.proposed[0].Cards[0]
		if !strings.Contains(proposed.Rules, "熟人场合写法底线") {
			t.Fatalf("hand-written outward card dropped outward baseline:\n%s", proposed.Rules)
		}
		var d cards.Draft
		s.load(t, store.Card(cards.AsOwnerCasual), &d)
		if strings.Contains(d.RulesText, "\u202e") || strings.Contains(d.Name, "\u200b") {
			t.Fatalf("local draft stored unsanitized control characters: name=%q rules=%q", d.Name, d.RulesText)
		}
		if len(d.Examples) != 1 || strings.Contains(d.Examples[0].Text, "\u200b") {
			t.Fatalf("local draft stored unsanitized example: %+v", d.Examples)
		}
	})
}

func TestDescribeDraftUsesOwnerTimezone(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	// 2026-12-09 20:00 UTC is 2026-12-10 04:00 in UTC+8.
	d := &cards.Draft{
		Key:  cards.ToOwner,
		Name: "To me",
		At:   time.Date(2026, 12, 9, 20, 0, 0, 0, time.UTC),
	}
	got := describeDraft(i18n.En, loc, d)
	if !strings.Contains(got, "2026-12-10") {
		t.Fatalf("describeDraft formatted UTC date instead of owner timezone: %s", got)
	}
}

func TestFindProposals180DayWindowUsesOwnerCalendarDay(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	// Owner local time: 2026-12-10 01:00 +0800 (which is 2026-12-09 17:00 UTC).
	// Calendar day 2026-06-13 is exactly 180 calendar days before 2026-12-10 (must be dropped),
	// whereas UTC comparison now.Sub(2026-06-13T00:00Z) is 179.7 days and wrongly keeps it.
	nowLocal := time.Date(2026, 12, 10, 1, 0, 0, 0, loc)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(store.Watermarks, watermarks{
		FirstScan:         nowLocal.AddDate(0, -1, 0),
		LastAssistantScan: nowLocal.Add(-24 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(store.Evidence(cards.ToOwner), toOwnerEvidence{Items: []weigh.Item{
		{ID: "edge-180", Date: "2026-06-13", Label: weigh.StyleCorrection, Text: "old item"},
		{ID: "keep-179", Date: "2026-06-14", Label: weigh.StyleCorrection, Text: "recent item"},
	}}); err != nil {
		t.Fatal(err)
	}
	hub := stubCallerFunc(func(_ context.Context, method string, _, out any) error {
		switch method {
		case "assistant.conversations":
			*out.(*wire.AssistantConversationsResult) = wire.AssistantConversationsResult{}
			return nil
		default:
			return fmt.Errorf("unexpected method %s", method)
		}
	})
	pl := New(nil)
	pl.now = func() time.Time { return nowLocal }
	s := state{
		ctx:     context.Background(),
		hub:     hub,
		st:      st,
		lang:    i18n.En,
		tz:      loc,
		cfg:     Config{MaxBatches: 10},
		granted: map[string]bool{"assistant.read": true, "models": true},
		now:     pl.now,
	}
	if _, err := pl.findProposals(context.Background(), s); err != nil {
		t.Fatalf("findProposals: %v", err)
	}
	var ev toOwnerEvidence
	if err := st.Load(store.Evidence(cards.ToOwner), &ev); err != nil {
		t.Fatal(err)
	}
	for _, it := range ev.Items {
		if it.ID == "edge-180" {
			t.Fatalf("180-calendar-day-old item was wrongly kept due to UTC clock drift: %+v", ev.Items)
		}
	}
	if len(ev.Items) != 1 || ev.Items[0].ID != "keep-179" {
		t.Fatalf("expected only keep-179 to remain, got %+v", ev.Items)
	}
}

func TestCorruptStateQuarantinedAndOversizedFailsClosed(t *testing.T) {
	t.Run("corrupt_proposals_json_is_quarantined_not_wiped", func(t *testing.T) {
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		corruptBytes := []byte(`{"items":[{"id":"p1",`)
		if err := os.WriteFile(filepath.Join(dir, store.Proposals), corruptBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		pl := New(nil)
		pl.now = func() time.Time { return testNow }
		n, err := pl.mergeProposals(st, []proposal{{
			Card: cards.ToOwner, Kind: "add", Rule: cards.Rule{Text: "Keep it brief"}, Created: testNow, Status: "pending",
		}}, testNow)
		if err != nil || n != 1 {
			t.Fatalf("mergeProposals after corrupt JSON = (%d, %v), want (1, nil)", n, err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		foundQuarantine := false
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "proposals.json.corrupt.") {
				foundQuarantine = true
				raw, _ := os.ReadFile(filepath.Join(dir, e.Name()))
				if string(raw) != string(corruptBytes) {
					t.Fatalf("quarantined bytes mismatch: got %q", raw)
				}
			}
		}
		if !foundQuarantine {
			t.Fatalf("corrupt proposals.json was silently overwritten without quarantine: entries=%v", entries)
		}
	})

	t.Run("oversized_pending_json_fails_closed", func(t *testing.T) {
		w := newWorld(t)
		s := start(t, w)
		pendingPath := filepath.Join(s.data, store.Pending)
		if err := os.WriteFile(pendingPath, []byte("[]"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(pendingPath, (64<<20)+1); err != nil {
			t.Skipf("sparse truncate unsupported: %v", err)
		}
		_, err := s.try(ToolSave, map[string]any{
			"cards":  []map[string]any{{"id": "to_owner", "rules": "- brief"}},
			"reason": "should fail closed on unreadable pending.json",
		})
		if err == nil {
			t.Fatal("ToolSave succeeded despite oversized pending.json (bypassed maxWaiting and overwrote file)")
		}
		if len(w.proposed) != 0 {
			t.Fatalf("oversized pending.json should not reach hub: %+v", w.proposed)
		}
	})
}

func TestConcurrentScanAndAppliedPreserveDraftAndSavedID(t *testing.T) {
	// Exercise repeated concurrent runScan draft commits and applied() updates against the same draft key.
	// Without draft RMW serialization (cardMu), concurrent loadDraft/Save interleavings lose d.Saved or overwrite
	// the freshly scanned draft with the stale pre-scan copy.
	for iter := 0; iter < 30; iter++ {
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Save(store.Card(cards.ToOwner), &cards.Draft{
			Key: cards.ToOwner, Name: "To me", Lang: "en", Source: "from_history",
			DefaultUse: "owner", Rules: []cards.Rule{{ID: "old", Text: "old rule"}}, At: testNow,
		}); err != nil {
			t.Fatal(err)
		}
		baseHub := newPropHub()
		hub := stubCallerFunc(func(ctx context.Context, method string, params, out any) error {
			switch method {
			case "assistant.conversations":
				*out.(*wire.AssistantConversationsResult) = wire.AssistantConversationsResult{
					Items: []wire.AssistantConversation{{ID: "conv-1", Origin: "user", Updated: testNow}},
				}
				return nil
			case "assistant.messages":
				*out.(*wire.AssistantMessagesResult) = wire.AssistantMessagesResult{
					Messages: []wire.AssistantMessage{
						{Seq: 1, At: testNow.Add(-time.Hour), Role: "user", Text: "always keep replies concise"},
					},
				}
				return nil
			case "model.complete":
				p := params.(wire.ModelCompleteParams)
				if p.Label == "persona.classify" {
					raw := `{"items":[{"id":"c0","label":"explicit_style","surface":"any","language":"en","dimension":"length","generalizer":true,"emotional":false}]}`
					*out.(*wire.ModelCompleteResult) = wire.ModelCompleteResult{Text: raw, JSON: json.RawMessage(raw)}
					return nil
				}
				raw := `{"groups":[{"rule":"fresh scanned rule","dimension":"length","surface":"any","language":"en","evidence":["e0"],"opposes":[],"question":"","existing":-1,"against":-1}],"examples":[]}`
				*out.(*wire.ModelCompleteResult) = wire.ModelCompleteResult{Text: raw, JSON: json.RawMessage(raw)}
				return nil
			default:
				return baseHub.Call(ctx, method, params, out)
			}
		})
		pl := New(nil)
		pl.now = func() time.Time { return testNow }
		s := state{
			ctx:     context.Background(),
			hub:     hub,
			st:      st,
			lang:    i18n.En,
			tz:      time.UTC,
			cfg:     Config{Months: 3, MaxBatches: 5},
			granted: map[string]bool{"assistant.read": true, "models": true, "style.read": true, "style.write": true},
			styleOK: true,
			now:     pl.now,
		}
		ps := pendingSave{
			ApprovalID: "ix_1",
			Revision:   1,
			How:        "save",
			Summary:    "initial",
			Drafts:     []string{cards.ToOwner},
			Status:     "applied",
		}

		startGate := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-startGate
			_ = pl.runScan(context.Background(), s, &scanJob{done: make(chan struct{})}, 3, []string{cards.ToOwner})
		}()
		go func() {
			defer wg.Done()
			<-startGate
			pl.pendingMu.Lock()
			_ = pl.applied(context.Background(), s, ps)
			pl.pendingMu.Unlock()
		}()
		close(startGate)
		wg.Wait()

		got, err := loadDraft(st, cards.ToOwner)
		if err != nil || got == nil {
			t.Fatalf("iter %d: loadDraft: %v %+v", iter, err, got)
		}
		if got.Saved != "tc_0000000000000001" {
			t.Fatalf("iter %d: concurrent scan clobbered Saved ID (got %q)", iter, got.Saved)
		}
		if len(got.Rules) != 1 || got.Rules[0].Text != "fresh scanned rule" {
			t.Fatalf("iter %d: concurrent applied() clobbered fresh scanned draft (got %+v)", iter, got.Rules)
		}
	}
}
