package lark

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/formats"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A /read's answer held for the owner (read_held.go, #14437), on the fake core: where the turn's answer goes, and
// what a press of its buttons posts. The whole pipeline, with the hub's checks and a store, is the assistant's
// feishu_read_held_test.go.

// heldPosts splits the fake hub's posts into the private chat's and the group's (edits left out).
func heldPosts(posts []map[string]any) (dm, group []map[string]any) {
	for _, p := range posts {
		switch {
		case p["update"] == true:
		case p["chat_id"] == testChat:
			group = append(group, p)
		default:
			dm = append(dm, p)
		}
	}
	return dm, group
}

// A /read's answer is held for the owner unless the run was asked with the switch to answer in the group directly:
// the private chat gets the card the group would get (no process, no web link) with the two buttons, under a key of
// its own, nothing goes into the group, and the request is marked DONE as before. With the switch the answer goes
// under the request in the group, as it did before.
func TestReadAnswerIsHeldForTheOwner(t *testing.T) {
	for _, direct := range []bool{false, true} {
		name := "held"
		if direct {
			name = "direct"
		}
		t.Run(name, func(t *testing.T) {
			s, posts, _ := cotHub(t, false)
			withWebBot(s.hub.(*fakeHub), "https://hub.example.com")
			r, _ := cotRun(s)
			s.setRunExt(r, readChatKey, testChat)
			if direct {
				s.setRunExt(r, readDirectKey, "1")
			}
			s.finishChannelRun(r, &channel.Result{Answer: "结论：同一次发布"})
			dm, group := heldPosts(*posts)
			reacts := s.hub.(*fakeHub).appParams(AppFeishu, FeishuReact)
			if len(reacts) != 1 || reacts[0]["message_id"] != "om_m1" || reacts[0]["emoji"] != "DONE" {
				t.Fatalf("reactions %v", reacts)
			}
			if direct {
				if len(dm) != 0 || len(group) != 1 || group[0]["reply_to"] != "om_m1" || group[0]["no_detour"] != true {
					t.Fatalf("private posts %v, group posts %v", dm, group)
				}
				return
			}
			if len(group) != 0 || len(dm) != 1 {
				t.Fatalf("private posts %v, group posts %v", dm, group)
			}
			key := readAnswerKey(r.ID, r.WaitFrom(), 0)
			card, _ := dm[0]["card"].(string)
			if dm[0]["reply_to"] != "" || dm[0]["uuid"] != readHeldPrivateKey(key, "card") || dm[0]["uuid"] == key {
				t.Fatalf("the private card: %v", dm[0])
			}
			if !strings.Contains(card, "同一次发布") || !strings.Contains(card, `"do":"post"`) || !strings.Contains(card, `"do":"skip"`) ||
				!strings.Contains(card, `"id":"`+key+`"`) || strings.Contains(card, "hub.example.com") || strings.Contains(card, "运行") {
				t.Fatalf("the private card lacks the answer or its buttons, or has the process or the web link: %s", card)
			}
		})
	}
}

// A held /read that works past read_working_after tells the owner once, in the private chat, that it is on it (#16808):
// nothing before that, nothing in the group, nothing more on later ticks, no buttons; and nothing at all for a /read
// answered straight in the group, whose reaction is where its owner looks.
func TestReadWorkingNoteGoesOncePrivately(t *testing.T) {
	for _, direct := range []bool{false, true} {
		name := "held"
		if direct {
			name = "direct"
		}
		t.Run(name, func(t *testing.T) {
			s, posts, _ := cotHub(t, false)
			r, _ := cotRun(s)
			s.setRunExt(r, readChatKey, testChat)
			s.setRunExt(r, readAskKey, "分析问答报错原因")
			if direct {
				s.setRunExt(r, readDirectKey, "1")
			}
			ctx := context.Background()
			s.sink().progress(ctx, r, readWorkingAfter-time.Second, nil, "")
			if len(*posts) != 0 {
				t.Fatalf("a note before read_working_after: %v", *posts)
			}
			for range 3 {
				s.sink().progress(ctx, r, readWorkingAfter+time.Second, []string{"运行 `ls`"}, "")
			}
			dm, group := heldPosts(*posts)
			if len(group) != 0 {
				t.Fatalf("the group got %v", group)
			}
			if direct {
				if len(dm) != 0 {
					t.Fatalf("a direct /read told the owner privately: %v", dm)
				}
				return
			}
			if len(dm) != 1 {
				t.Fatalf("private notes %v, want one", dm)
			}
			card, _ := dm[0]["card"].(string)
			if dm[0]["uuid"] != readHeldPrivateKey("om_m1", "working") || dm[0]["reply_to"] != "" {
				t.Fatalf("the note: %v", dm[0])
			}
			if !strings.Contains(card, "分析问答报错原因") || !strings.Contains(card, "正在读群") || strings.Contains(card, `"do":"post"`) ||
				strings.Contains(card, "运行") {
				t.Fatalf("the note lacks the ask or the words, or has buttons or the process: %s", card)
			}
		})
	}
}

// A held /read whose card could not be sent because the hub was unreachable is tried again, under the same key; once
// it went, the run ends.
func TestReadAnswerHeldRetriesWhenUnreachable(t *testing.T) {
	s, _, _ := cotHub(t, false)
	r, _ := cotRun(s)
	s.setRunExt(r, readChatKey, testChat)
	var keys []string
	s.hub.(*fakeHub).answerApp(AppFeishu, FeishuPost, func(raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		key, _ := p["uuid"].(string)
		keys = append(keys, key)
		if len(keys) == 1 {
			return nil, errOffline
		}
		return map[string]any{"message_id": "om_dm"}, nil
	})
	s.finishChannelRun(r, &channel.Result{Answer: "结论"})
	if got, _ := s.channelRunByID(r.ID); got == nil {
		t.Fatal("the run ended although its answer did not get out")
	}
	if reacts := s.hub.(*fakeHub).appParams(AppFeishu, FeishuReact); len(reacts) != 0 {
		t.Fatalf("marked done before the answer was held: %v", reacts)
	}
	s.finishChannelRun(r, &channel.Result{Answer: "结论"})
	if got, _ := s.channelRunByID(r.ID); got != nil {
		t.Fatal("the run did not end once its answer was held")
	}
	if len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] {
		t.Fatalf("keys %q", keys)
	}
}

// A recalled /read says nothing, held or not.
func TestReadAnswerHeldRecalledSaysNothing(t *testing.T) {
	s, posts, _ := cotHub(t, false)
	r, _ := cotRun(s)
	s.setRunExt(r, readChatKey, testChat)
	s.finishChannelRun(r, &channel.Result{Quiet: true, End: channel.EndRecalled})
	if len(*posts) != 0 {
		t.Fatalf("posts %v", *posts)
	}
}

// Post to group sends the held card under the request, under the key the answer would have gone into the group by,
// once: a second press posts nothing more. Don't post never posts.
func TestReadAnswerHeldPress(t *testing.T) {
	for _, do := range []string{"post", "skip"} {
		t.Run(do, func(t *testing.T) {
			s, posts, _ := cotHub(t, false)
			s.hub.(*fakeHub).answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
				return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_a", PairedAt: time.Unix(100, 0),
					Features: FeishuFeatures{Main: true, Cards: true, ReadGroup: true}}, nil
			})
			r, _ := cotRun(s)
			s.setRunExt(r, readChatKey, testChat)
			key := readAnswerKey(r.ID, r.WaitFrom(), 0)
			s.finishChannelRun(r, &channel.Result{Answer: "结论：同一次发布"})
			press := func() *botcard.CardResponse {
				var a botcard.CardAction
				a.Action.Value = map[string]any{"a": "rd", "id": key, "do": do}
				a.Context.MessageID = "om_card"
				return s.chat().botCardAction(context.Background(), &a, "")
			}
			for i := 0; i < 2; i++ {
				if resp := press(); resp == nil || resp.Toast == nil {
					t.Fatalf("press %d was not answered: %+v", i+1, resp)
				}
			}
			_, group := heldPosts(*posts)
			if do == "skip" {
				if len(group) != 0 {
					t.Fatalf("Don't post posted: %v", group)
				}
				return
			}
			if len(group) != 1 || group[0]["reply_to"] != "om_m1" || group[0]["uuid"] != key || group[0]["no_detour"] != true {
				t.Fatalf("group posts %v", group)
			}
			if card, _ := group[0]["card"].(string); !strings.Contains(card, "同一次发布") || strings.Contains(card, `"a":"rd"`) {
				t.Fatalf("the group's card: %s", card)
			}
		})
	}
}

// CodeFeishuReplyBudgetUnavailable is classified as retryable (unreachable), so both direct /read runs
// and held /read button presses retain the run/card and retry under the original delivery key.
func TestReadReplyBudgetUnavailableRetainsRunAndKey(t *testing.T) {
	budgetErr := &rpc.Error{Code: assistantwire.CodeFeishuReplyBudgetUnavailable, Message: "reply budget store unavailable"}

	t.Run("direct /read retains run and original key", func(t *testing.T) {
		s, _, _ := cotHub(t, false)
		r, _ := cotRun(s)
		s.setRunExt(r, readChatKey, testChat)
		s.setRunExt(r, readDirectKey, "1")
		var keys []string
		s.hub.(*fakeHub).answerApp(AppFeishu, FeishuPost, func(raw json.RawMessage) (any, error) {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			key, _ := p["uuid"].(string)
			keys = append(keys, key)
			if len(keys) == 1 {
				return nil, budgetErr
			}
			return map[string]any{"message_id": "om_group_direct"}, nil
		})
		s.finishChannelRun(r, &channel.Result{Answer: "结论"})
		if got, _ := s.channelRunByID(r.ID); got == nil {
			t.Fatal("direct /read run finalized on feishu_reply_budget_unavailable instead of retrying")
		}
		if reacts := s.hub.(*fakeHub).appParams(AppFeishu, FeishuReact); len(reacts) != 0 {
			t.Fatalf("marked done before retry succeeded: %v", reacts)
		}
		s.finishChannelRun(r, &channel.Result{Answer: "结论"})
		if got, _ := s.channelRunByID(r.ID); got != nil {
			t.Fatal("direct /read run did not finish after retry succeeded")
		}
		wantKey := readAnswerKey(r.ID, r.WaitFrom(), 0)
		if len(keys) != 2 || keys[0] != wantKey || keys[1] != wantKey {
			t.Fatalf("keys = %q, want %q twice", keys, wantKey)
		}
	})

	t.Run("held /read press stays retryable with original key", func(t *testing.T) {
		s, _, _ := cotHub(t, false)
		s.hub.(*fakeHub).answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
			return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_a", PairedAt: time.Unix(100, 0),
				Features: FeishuFeatures{Main: true, Cards: true, ReadGroup: true}}, nil
		})
		var groupKeys []string
		s.hub.(*fakeHub).answerApp(AppFeishu, FeishuPost, func(raw json.RawMessage) (any, error) {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			if p["chat_id"] == testChat {
				key, _ := p["uuid"].(string)
				groupKeys = append(groupKeys, key)
				if len(groupKeys) == 1 {
					return nil, budgetErr
				}
				return map[string]any{"message_id": "om_group_held"}, nil
			}
			return map[string]any{"message_id": "om_dm"}, nil
		})
		r, _ := cotRun(s)
		s.setRunExt(r, readChatKey, testChat)
		wantKey := readAnswerKey(r.ID, r.WaitFrom(), 0)
		s.finishChannelRun(r, &channel.Result{Answer: "结论"})

		press := func() *botcard.CardResponse {
			var a botcard.CardAction
			a.Action.Value = map[string]any{"a": "rd", "id": wantKey, "do": "post"}
			a.Context.MessageID = "om_dm"
			return s.chat().botCardAction(context.Background(), &a, "")
		}
		first := press()
		wantRetry := i18n.T(i18n.Default, "assistant-feishu.read_held_try_again", i18n.Args{
			"why": i18n.T(i18n.Default, "assistant-feishu.read_held_unreachable"),
		})
		if first == nil || first.Card != nil || first.Toast == nil || first.Toast.Content != wantRetry {
			t.Fatalf("first press = %+v, want retryable toast %q with buttons kept", first, wantRetry)
		}
		second := press()
		if second == nil || second.Card == nil || second.Toast == nil || second.Toast.Content != i18n.T(i18n.Default, "assistant-feishu.read_held_posted") {
			t.Fatalf("second press = %+v, want posted", second)
		}
		if len(groupKeys) != 2 || groupKeys[0] != wantKey || groupKeys[1] != wantKey {
			t.Fatalf("groupKeys = %q, want %q twice", groupKeys, wantKey)
		}
	})
}

// When a direct multi-card /read answer succeeds on card 1 and hits CodeFeishuReplyBudgetUnavailable on card 2,
// the run must stay open (no missing-pieces note, no DONE reaction) and retry with the same per-chunk keys.
func TestReadDirectMultiCardBudgetUnavailableRetriesSubsequentChunk(t *testing.T) {
	budgetErr := &rpc.Error{Code: assistantwire.CodeFeishuReplyBudgetUnavailable, Message: "reply budget store unavailable"}
	s, _, _ := cotHub(t, false)
	r, _ := cotRun(s)
	s.setRunExt(r, readChatKey, testChat)
	s.setRunExt(r, readDirectKey, "1")
	long := strings.Repeat("第一段的内容很多。\n\n", 700) + strings.Repeat("第二段的内容很多。\n\n", 700) + "最后一句"

	wantKey0 := readAnswerKey(r.ID, r.WaitFrom(), 0)
	wantKey1 := readAnswerKey(r.ID, r.WaitFrom(), 1)
	var keys []string
	failCard2 := true
	s.hub.(*fakeHub).answerApp(AppFeishu, FeishuPost, func(raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		key, _ := p["uuid"].(string)
		keys = append(keys, key)
		if key == wantKey1 && failCard2 {
			failCard2 = false
			return nil, budgetErr
		}
		return map[string]any{"message_id": "om_group_" + key}, nil
	})

	s.finishChannelRun(r, &channel.Result{Answer: long})
	if got, _ := s.channelRunByID(r.ID); got == nil {
		t.Fatal("direct multi-card /read run finalized when card 2 hit feishu_reply_budget_unavailable")
	}
	if notes := s.hub.(*fakeHub).appParams(AppFeishu, FeishuText); len(notes) != 0 {
		t.Fatalf("posted missing-pieces note before retry: %v", notes)
	}
	if reacts := s.hub.(*fakeHub).appParams(AppFeishu, FeishuReact); len(reacts) != 0 {
		t.Fatalf("marked DONE before card 2 succeeded: %v", reacts)
	}

	firstAttemptCalls := len(keys)
	if firstAttemptCalls != 2 || keys[0] != wantKey0 || keys[1] != wantKey1 {
		t.Fatalf("first attempt keys = %q, want [%q %q]", keys, wantKey0, wantKey1)
	}

	s.finishChannelRun(r, &channel.Result{Answer: long})
	if got, _ := s.channelRunByID(r.ID); got != nil {
		t.Fatal("direct multi-card /read run did not finish after retry succeeded")
	}
	if notes := s.hub.(*fakeHub).appParams(AppFeishu, FeishuText); len(notes) != 0 {
		t.Fatalf("unexpected missing-pieces note after recovery: %v", notes)
	}
	retryKeys := keys[firstAttemptCalls:]
	if len(retryKeys) < 2 || retryKeys[0] != wantKey0 || retryKeys[1] != wantKey1 {
		t.Fatalf("retry keys = %q (all=%q), want first two retry keys [%q %q]", retryKeys, keys, wantKey0, wantKey1)
	}
}

// When content moderation (230028) triggers the safe fallback card and its reservation hits
// CodeFeishuReplyBudgetUnavailable, botPostTo must surface that retryable error rather than swallowing it
// behind the original moderation refusal, so /read retains the run and retries with the same derived key.
func TestReadModerationFallbackSurfacesBudgetUnavailable(t *testing.T) {
	budgetErr := &rpc.Error{Code: assistantwire.CodeFeishuReplyBudgetUnavailable, Message: "reply budget store unavailable"}
	modErr := &botcard.APIError{Op: "reply", Code: 230028, Msg: "sensitive content"}
	s, _, _ := cotHub(t, false)
	r, _ := cotRun(s)
	s.setRunExt(r, readChatKey, testChat)
	s.setRunExt(r, readDirectKey, "1")

	baseKey := readAnswerKey(r.ID, r.WaitFrom(), 0)
	derivedKey := formats.AuditDerivedKey(baseKey, "sensitive")
	var derivedCalls int
	failFallback := true
	s.hub.(*fakeHub).answerApp(AppFeishu, FeishuPost, func(raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		key, _ := p["uuid"].(string)
		if key == baseKey {
			return nil, modErr
		}
		if key == derivedKey {
			derivedCalls++
			if failFallback {
				failFallback = false
				return nil, budgetErr
			}
			return map[string]any{"message_id": "om_safe_ok"}, nil
		}
		return map[string]any{"message_id": "om_other"}, nil
	})

	s.finishChannelRun(r, &channel.Result{Answer: "触发审核的文本"})
	if got, _ := s.channelRunByID(r.ID); got == nil {
		t.Fatal("direct /read run finalized when moderation fallback hit feishu_reply_budget_unavailable")
	}
	if reacts := s.hub.(*fakeHub).appParams(AppFeishu, FeishuReact); len(reacts) != 0 {
		t.Fatalf("marked DONE before moderation fallback retry succeeded: %v", reacts)
	}

	s.finishChannelRun(r, &channel.Result{Answer: "触发审核的文本"})
	if got, _ := s.channelRunByID(r.ID); got != nil {
		t.Fatal("direct /read run did not finish after moderation fallback retry succeeded")
	}
	if derivedCalls != 2 {
		t.Fatalf("derived fallback calls = %d (key=%q), want 2", derivedCalls, derivedKey)
	}
}
