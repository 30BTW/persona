package inboxread

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	cli "github.com/nwverse/persona/server/extensions/lark/larkcli"
)

func TestMessageImageSourceProjections(t *testing.T) {
	for _, raw := range []string{`{"image_key":"img_example"}`, `"{\"image_key\":\"img_example\"}"`, `"[Image: img_example]"`} {
		m := cli.Message{MessageID: "om_example", MsgType: "image", Content: json.RawMessage(raw)}
		got := MessageImage(m)
		if len(got) != 1 || got[0].Ref != "om_example/img_example" || got[0].Kind != "image" {
			t.Fatalf("%s: %+v", raw, got)
		}
		m.Deleted = true
		if len(MessageImage(m)) != 0 {
			t.Fatal("deleted image advertised")
		}
	}
	for _, raw := range []string{`{"image_key":"https://example.com/image"}`, `"[Image: img_../../secret]"`, `"[Image: img_example] extra"`, `"image"`} {
		if got := MessageImage(cli.Message{MessageID: "om_example", MsgType: "image", Content: json.RawMessage(raw)}); len(got) != 0 {
			t.Fatalf("unsafe media: %+v", got)
		}
	}
}

func TestInboxRestoresRetainedImagePreviewOnUpgrade(t *testing.T) {
	store := &inboxStateStore{}
	seed := inboxTestConnector(t, "inbox")
	seed.SetStateStore(store)
	if _, err := seed.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	var saved persistedInboxThings
	if err := json.Unmarshal(store.raw[ThingsKey], &saved); err != nil {
		t.Fatal(err)
	}
	const thread = "larkcli:chat:oc_legacy"
	saved.Things[thread] = wire.ConnectorInboxThing{Thread: thread, Last: "om_legacy", Preview: "[Image: img_legacy]"}
	saved.Things["text"] = wire.ConnectorInboxThing{Thread: "text", Last: "om_text", Preview: "An ordinary message"}
	raw, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	store.raw[ThingsKey] = raw
	c := inboxTestConnector(t, "inbox")
	c.SetStateStore(store)
	log := filepath.Join(t.TempDir(), "calls")
	t.Setenv("LARKCLI_FAKE_LOG", log)
	// All source moves are already seen: only the retained media upgrade can emit a change.
	if moved, err := c.Poll(t.Context()); err != nil || !moved {
		t.Fatalf("upgrade moved=%v err=%v", moved, err)
	}
	got := inboxThings(t, c)[thread]
	if got.Last != "om_legacy" || len(got.PreviewMedia) != 1 || got.PreviewMedia[0].Ref != "om_legacy/img_legacy" {
		t.Fatalf("retained image not upgraded: %+v", got)
	}
	var persisted persistedInboxThings
	if err := json.Unmarshal(store.raw[ThingsKey], &persisted); err != nil {
		t.Fatal(err)
	}
	if len(persisted.Things[thread].PreviewMedia) != 1 || len(persisted.Things["text"].PreviewMedia) != 0 {
		t.Fatal("upgrade not persisted or text became media")
	}
	if moved, err := c.Poll(t.Context()); err != nil || moved {
		t.Fatalf("same media re-emitted: moved=%v err=%v", moved, err)
	}
	calls, _ := os.ReadFile(log)
	if strings.Contains(string(calls), "+messages-mget") || strings.Contains(string(calls), "+messages-resources-download") {
		t.Fatal("upgrade read or downloaded historical messages")
	}
}

// The assistant-readable Inbox context names a recalled message instead of presenting its retained body as an
// ordinary message, in every shipped hub language.
func TestDeletedMessageReadsAsRecalledInContext(t *testing.T) {
	msg := cli.Message{Sender: cli.Sender{Name: "Sam"}, MsgType: "text",
		Content: json.RawMessage(`{"text":"withdrawn body"}`), Deleted: true}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		want := "[" + text(lang, "larkcli_recalled") + "]"
		if got := MessageText(msg, lang); got != want {
			t.Fatalf("MessageText(%s) = %q, want %q", lang, got, want)
		}
	}
	if got := contextLines([]cli.Message{msg}, "", 0); got != "Sam: [message recalled]" {
		t.Fatalf("context line = %q", got)
	}
}
