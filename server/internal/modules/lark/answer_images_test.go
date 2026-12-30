package lark

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func testPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 40, G: 100, B: 180, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestFeishuAnswerImagesOwnerDMUploadsAndEmbedsCardImg(t *testing.T) {
	f, posts := feishuHub("ou_a", time.Unix(100, 0))
	pngBytes := testPNGBytes(t)
	var uploads atomic.Int32
	f.answerApp(AppFeishu, assistantwire.FeishuUploadImage, func(json.RawMessage) (any, error) {
		n := uploads.Add(1)
		return map[string]any{"image_key": "img_v3_answer_" + string(rune('0'+n))}, nil
	})
	s := newTestService(t, f)
	var gotAllowLocal []bool
	s.resolveAnswerImage = func(_ context.Context, machine string, allowLocal bool, addr string) (channel.Blob, bool) {
		gotAllowLocal = append(gotAllowLocal, allowLocal)
		if machine != "mac-local" {
			return channel.Blob{}, false
		}
		if addr == "https://pics.example/arch.png" || (allowLocal && addr == "/home/owner/.persona/assistant/chart.png") {
			return channel.Blob{MIME: "image/png", Data: pngBytes}, true
		}
		return channel.Blob{}, false
	}

	r := &channel.Run{
		ID:         "fb_img_dm",
		Channel:    channel.Feishu,
		ReplyTo:    "om_user_1",
		MachineID:  "mac-local",
		SessionID:  "sess_1",
		TargetKind: targetPersona,
		Label:      "Persona",
		Ext:        map[string]string{},
	}
	answer := "Here are the diagrams:\n\n![Architecture](https://pics.example/arch.png)\n\n![Local Chart](/home/owner/.persona/assistant/chart.png)\n\nAll good."
	if _, err := s.layer.TurnAnswer(t.Context(), r, answer, "", time.Second, true, false, channel.EndDone, false); err != nil {
		t.Fatal(err)
	}
	if uploads.Load() != 2 {
		t.Fatalf("feishu.upload_image called %d times, want 2", uploads.Load())
	}
	if len(gotAllowLocal) != 2 || !gotAllowLocal[0] || !gotAllowLocal[1] {
		t.Fatalf("owner DM allowLocal flags = %v, want [true true]", gotAllowLocal)
	}
	if len(*posts) == 0 {
		t.Fatal("expected answer card post")
	}
	cardJSON, _ := (*posts)[0]["card"].(string)
	if !strings.Contains(cardJSON, `"tag":"img"`) || !strings.Contains(cardJSON, "img_v3_answer_1") || !strings.Contains(cardJSON, "img_v3_answer_2") {
		t.Fatalf("card missing native img blocks: %s", cardJSON)
	}
	if err := botcard.ValidateCardNesting(cardJSON); err != nil {
		t.Fatalf("ValidateCardNesting: %v", err)
	}
}

func TestFeishuAnswerImagesScopeBoundaries(t *testing.T) {
	pngBytes := testPNGBytes(t)

	t.Run("group topic denies local images but allows public http(s)", func(t *testing.T) {
		f, posts := feishuHub("ou_a", time.Unix(100, 0))
		var uploads atomic.Int32
		f.answerApp(AppFeishu, assistantwire.FeishuUploadImage, func(json.RawMessage) (any, error) {
			uploads.Add(1)
			return map[string]any{"image_key": "img_v3_topic_ok"}, nil
		})
		s := newTestService(t, f)
		s.resolveAnswerImage = func(_ context.Context, _ string, allowLocal bool, addr string) (channel.Blob, bool) {
			if strings.HasPrefix(addr, "/") {
				if allowLocal {
					t.Errorf("group topic passed allowLocal=true for %q", addr)
				}
				return channel.Blob{}, false
			}
			return channel.Blob{MIME: "image/png", Data: pngBytes}, true
		}

		r := &channel.Run{
			ID:         "fb_topic_img",
			Channel:    channel.Feishu,
			ReplyTo:    "om_topic_1",
			MachineID:  "mac-local",
			SessionID:  "sess_1",
			TargetKind: targetPersona,
			Label:      "Persona",
			Ext:        map[string]string{"chat": testChat, "thread": testThread},
		}
		answer := "![Public](https://pics.example/pub.png)\n\n![Secret](/home/owner/.persona/assistant/secret.png)"
		if _, err := s.layer.TurnAnswer(t.Context(), r, answer, "", time.Second, true, false, channel.EndDone, false); err != nil {
			t.Fatal(err)
		}
		if uploads.Load() != 1 {
			t.Fatalf("uploads = %d, want 1", uploads.Load())
		}
		cardJSON, _ := (*posts)[0]["card"].(string)
		if !strings.Contains(cardJSON, "img_v3_topic_ok") || strings.Contains(cardJSON, "/home/owner") {
			t.Fatalf("topic card = %s", cardJSON)
		}
	})

	t.Run("/read disables all answer image resolution", func(t *testing.T) {
		f, _ := feishuHub("ou_a", time.Unix(100, 0))
		var uploads atomic.Int32
		f.answerApp(AppFeishu, assistantwire.FeishuUploadImage, func(json.RawMessage) (any, error) {
			uploads.Add(1)
			return map[string]any{"image_key": "img_v3_never"}, nil
		})
		s := newTestService(t, f)
		s.resolveAnswerImage = func(_ context.Context, _ string, _ bool, addr string) (channel.Blob, bool) {
			t.Errorf("/read unexpectedly resolved image %q", addr)
			return channel.Blob{MIME: "image/png", Data: pngBytes}, true
		}
		r := &channel.Run{
			ID:         "fb_read_img",
			Channel:    channel.Feishu,
			ReplyTo:    "om_read_1",
			MachineID:  "mac-local",
			SessionID:  "sess_1",
			TargetKind: targetPersona,
			Label:      "Persona",
			Ext:        map[string]string{readChatKey: testChat, readDirectKey: "1"},
		}
		answer := "![Injected](https://pics.example/evil.png)\n\n![Local](/home/owner/.persona/assistant/a.png)"
		if _, err := s.layer.TurnAnswer(t.Context(), r, answer, "", time.Second, true, false, channel.EndDone, false); err != nil {
			t.Fatal(err)
		}
		if uploads.Load() != 0 {
			t.Fatalf("/read uploaded %d images, want 0", uploads.Load())
		}
	})

	t.Run("coding agent turn denies local images", func(t *testing.T) {
		f, _ := feishuHub("ou_a", time.Unix(100, 0))
		f.answerApp(AppFeishu, assistantwire.FeishuUploadImage, func(json.RawMessage) (any, error) {
			return map[string]any{"image_key": "img_v3_agent"}, nil
		})
		s := newTestService(t, f)
		s.resolveAnswerImage = func(_ context.Context, _ string, allowLocal bool, _ string) (channel.Blob, bool) {
			if allowLocal {
				t.Errorf("agent turn passed allowLocal=true")
			}
			return channel.Blob{}, false
		}
		r := &channel.Run{
			ID:         "fb_agent_img",
			Channel:    channel.Feishu,
			ReplyTo:    "om_agent_1",
			MachineID:  "mac-local",
			SessionID:  "sess_agent",
			TargetKind: targetAgent,
			Label:      "Agent",
			Ext:        map[string]string{},
		}
		if _, err := s.layer.TurnAnswer(t.Context(), r, "![Shot](/tmp/shot.png)", "", time.Second, true, false, channel.EndDone, false); err != nil {
			t.Fatal(err)
		}
	})
}

func TestFeishuUnifiedCotSkipsTextFoldingForImageAnswerAndUploadsOnce(t *testing.T) {
	s, posts, _ := cotHub(t, false)
	cotFeatures(s, "dm_cot", "cot_answer")
	pngBytes := testPNGBytes(t)
	var uploads atomic.Int32
	s.hub.(*fakeHub).answerApp(AppFeishu, assistantwire.FeishuUploadImage, func(json.RawMessage) (any, error) {
		uploads.Add(1)
		return map[string]any{"image_key": "img_v3_cot_once"}, nil
	})
	s.resolveAnswerImage = func(_ context.Context, _ string, _ bool, _ string) (channel.Blob, bool) {
		return channel.Blob{MIME: "image/png", Data: pngBytes}, true
	}

	r, _ := cotRun(s)
	topicCotProgress(t, s, r, time.Second, []string{"Run `ls`"}, "")
	finishTopicCot(t, s, r, &channel.Result{Answer: "Done.\n\n![Chart](https://pics.example/chart.png)"})

	// Unified mode must send the Card 2.0 card (not flatten into text-only CoT) and memoize the single upload.
	if uploads.Load() != 1 {
		t.Fatalf("feishu.upload_image called %d times across layout passes, want 1", uploads.Load())
	}
	if len(*posts) == 0 {
		t.Fatal("expected Card 2.0 post for answer carrying an image")
	}
	cardJSON, _ := (*posts)[0]["card"].(string)
	if !strings.Contains(cardJSON, "img_v3_cot_once") || !strings.Contains(cardJSON, "Done.") {
		t.Fatalf("posted card = %s", cardJSON)
	}
	types, _ := appendedBodies(s)
	if strings.Contains(strings.Join(types, " "), "TEXT_MESSAGE") {
		t.Fatalf("image answer was unexpectedly folded into text-only CoT: %v", types)
	}
}

func TestFeishuAnswerImagesMissingScopeShortCircuitsAndFallsBackToText(t *testing.T) {
	f, posts := feishuHub("ou_a", time.Unix(100, 0))
	pngBytes := testPNGBytes(t)
	var uploads atomic.Int32
	f.answerApp(AppFeishu, assistantwire.FeishuUploadImage, func(json.RawMessage) (any, error) {
		uploads.Add(1)
		return nil, feishuAPIError(feishuScopeMissingCode)
	})
	s := newTestService(t, f)
	s.resolveAnswerImage = func(_ context.Context, _ string, _ bool, _ string) (channel.Blob, bool) {
		return channel.Blob{MIME: "image/png", Data: pngBytes}, true
	}

	r := &channel.Run{
		ID:         "fb_scope_missing",
		Channel:    channel.Feishu,
		ReplyTo:    "om_scope_1",
		MachineID:  "mac-local",
		SessionID:  "sess_1",
		TargetKind: targetPersona,
		Label:      "Persona",
		Ext:        map[string]string{},
	}
	answer := "Summary text.\n\n![Pic1](https://pics.example/1.png?token=secret)\n\n![Pic2](https://pics.example/2.png)"
	if _, err := s.layer.TurnAnswer(t.Context(), r, answer, "", time.Second, true, false, channel.EndDone, false); err != nil {
		t.Fatal(err)
	}
	// Missing im:resource short-circuits after the first 99991672 error rather than retrying every image.
	if uploads.Load() != 1 {
		t.Fatalf("uploads = %d, want 1 (short-circuited on 99991672)", uploads.Load())
	}
	if len(*posts) == 0 {
		t.Fatal("text answer was dropped on upload failure")
	}
	cardJSON, _ := (*posts)[0]["card"].(string)
	if strings.Contains(cardJSON, `"tag":"img"`) {
		t.Fatalf("card should not contain img when upload failed: %s", cardJSON)
	}
	if !strings.Contains(cardJSON, "Summary text.") || !strings.Contains(cardJSON, "[Pic1](https://pics.example/1.png?token=secret)") {
		t.Fatalf("card missing text or link fallback: %s", cardJSON)
	}
	// Logs mention missing im:resource and never leak query tokens.
	logs := strings.Join(s.logs, "\n")
	if !strings.Contains(logs, "missing im:resource") || strings.Contains(logs, "token=secret") {
		t.Fatalf("unexpected log output: %q", logs)
	}
}

func TestFeishuPushAndMirrorImagesPublicOnly(t *testing.T) {
	f, posts := feishuHub("ou_a", time.Unix(100, 0))
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_a", PairedAt: time.Unix(100, 0),
			Features: FeishuFeatures{Main: true, Cards: true, Pushes: true, Sync: true}}, nil
	})
	pngBytes := testPNGBytes(t)
	var uploads atomic.Int32
	f.answerApp(AppFeishu, assistantwire.FeishuUploadImage, func(json.RawMessage) (any, error) {
		n := uploads.Add(1)
		return map[string]any{"image_key": "img_v3_push_" + string(rune('0'+n))}, nil
	})
	s := newTestService(t, f)
	s.resolveAnswerImage = func(_ context.Context, _ string, allowLocal bool, addr string) (channel.Blob, bool) {
		if allowLocal {
			t.Errorf("push/mirror passed allowLocal=true for %q", addr)
		}
		if strings.HasPrefix(addr, "https://") {
			return channel.Blob{MIME: "image/png", Data: pngBytes}, true
		}
		return channel.Blob{}, false
	}

	ref := assistantwire.SessionRef{MachineID: "mac-local", SessionID: "sess_push"}
	body := "Update:\n\n![Graph](https://pics.example/graph.png)\n\n![Local](/home/owner/.persona/assistant/local.png)"
	if err := s.layer.PushKeyed(t.Context(), ref, "Report", body, "k1", assistantwire.LarkPushCopy{}); err != nil {
		t.Fatal(err)
	}
	s.layer.Mirror(t.Context(), assistantwire.LarkMirror{SessionRef: ref, Label: "Daily"}, i18n.En, assistantwire.LarkMirrorTurn{
		Turn:   "t1",
		Answer: "Synced:\n\n![Chart](https://pics.example/sync.png)",
	})
	if uploads.Load() != 2 {
		t.Fatalf("uploads = %d, want 2 (1 push + 1 mirror)", uploads.Load())
	}
	if len(*posts) < 2 {
		t.Fatalf("posts = %d, want >= 2", len(*posts))
	}
	pushCard, _ := (*posts)[0]["card"].(string)
	mirrorCard, _ := (*posts)[1]["card"].(string)
	if !strings.Contains(pushCard, "img_v3_push_1") || strings.Contains(pushCard, "/home/owner") {
		t.Fatalf("push card = %s", pushCard)
	}
	if !strings.Contains(mirrorCard, "img_v3_push_2") {
		t.Fatalf("mirror card = %s", mirrorCard)
	}
}

func TestFeishuMessagePromptImageCapabilities(t *testing.T) {
	run := func(t *testing.T, target botTarget, topic *feishuTopic, canLocal bool) string {
		t.Helper()
		f, _ := feishuHub("ou_a", time.Unix(100, 0))
		s := newTestService(t, f)
		s.canSendLocalImage = func(context.Context, string, string, bool) bool { return canLocal }
		rt := resolvedTarget{Machine: "mac-local", Session: proto.Session{SessionID: "s1", Cwd: "/home/owner/.persona/assistant"}}
		ev := &botcard.MessageEvent{}
		ev.Message.MessageID = "om_in_1"
		ev.Message.ChatType = "p2p"
		if err := s.layer.chat().sendResolved(t.Context(), ev, botcard.Content{Text: "show me"}, target, topic, rt, nil); err != nil {
			t.Fatal(err)
		}
		if len(s.ch().started) != 1 {
			t.Fatalf("started = %d, want 1", len(s.ch().started))
		}
		return s.ch().started[0].text
	}

	dmLocal := run(t, botTarget{Kind: targetMain}, nil, true)
	if !strings.Contains(dmLocal, "![说明](https://…)") || !strings.Contains(dmLocal, "![说明](/绝对路径.png)") {
		t.Fatalf("owner DM local prompt missing image instructions: %q", dmLocal)
	}

	dmRemote := run(t, botTarget{Kind: targetMain}, nil, false)
	if !strings.Contains(dmRemote, "![说明](https://…)") || strings.Contains(dmRemote, "![说明](/绝对路径.png)") {
		t.Fatalf("owner DM remote prompt unexpected: %q", dmRemote)
	}

	topicPrompt := run(t, botTarget{Kind: targetPersona}, &feishuTopic{Chat: testChat, Thread: testThread}, true)
	if !strings.Contains(topicPrompt, "![说明](https://…)") || strings.Contains(topicPrompt, "![说明](/绝对路径.png)") {
		t.Fatalf("topic prompt should allow web images only: %q", topicPrompt)
	}

	agentPrompt := run(t, botTarget{Kind: targetAgent}, nil, true)
	if strings.Contains(agentPrompt, "![说明]") {
		t.Fatalf("coding agent prompt should not include Persona bot card note: %q", agentPrompt)
	}
}
