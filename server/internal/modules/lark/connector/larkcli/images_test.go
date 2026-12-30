package larkcli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
)

func TestMediaVerifiesMessageResourceBeforeDownload(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "cli")
	log := filepath.Join(dir, "download")
	script := `#!/bin/sh
if [ "$2" = +messages-mget ]; then
 printf '%s' '{"messages":[{"message_id":"om_example","chat_id":"oc_example","chat_type":"p2p","msg_type":"image","content":{"image_key":"img_example"}}]}'
 exit 0
fi
if [ "$2" = +messages-resources-download ]; then
 printf called >> "$IMAGE_DOWNLOAD_LOG"
 while [ "$#" -gt 0 ]; do
  if [ "$1" = --output ]; then shift; output="$1"; fi
  shift
 done
 printf '\211PNG\r\n\032\nexample' > "$output"
 printf '{"ok":true}'
 exit 0
fi
exit 1
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("IMAGE_DOWNLOAD_LOG", log)
	c := connectorWithRunner(adapter.NewRunner(bin, "", 0))
	for _, ref := range []string{"om_example/img_other", "om_example/../../secret", "https://example.com"} {
		if _, err := c.Media(t.Context(), ref); err == nil {
			t.Fatal("unverified resource accepted", ref)
		}
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatal("invalid reference triggered download")
	}
	got, err := c.Media(t.Context(), "om_example/img_example")
	if err != nil || got.Mime != "image/png" || len(got.Data) == 0 {
		t.Fatalf("%+v %v", got, err)
	}
	setReplyVisibility(t, c, `{"inbox_exclude_direct_chats":true}`)
	if _, err := c.Media(t.Context(), "om_example/img_example"); err == nil {
		t.Fatal("excluded chat exposed")
	}
	calls, _ := os.ReadFile(log)
	if string(calls) != "called" {
		t.Fatal("excluded chat triggered another download")
	}
}

func TestThreadProjectsImageInsteadOfPlaceholder(t *testing.T) {
	c := testConnector(t, "inbox_followup")
	path := filepath.Join(t.TempDir(), "messages.json")
	if err := os.WriteFile(path, []byte(`{"messages":[{"message_id":"om_example","chat_id":"oc_example_dm","msg_type":"image","content":"[Image: img_example]"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LARKCLI_FAKE_CONTEXT", path)
	page, err := c.Thread(t.Context(), "larkcli:chat:oc_example_dm", "", 10)
	if err != nil || len(page.Messages) != 1 {
		t.Fatalf("%+v %v", page, err)
	}
	m := page.Messages[0]
	if m.Text != "" || len(m.Media) != 1 || m.Media[0].Ref != "om_example/img_example" {
		t.Fatalf("placeholder survived: %+v", m)
	}
}

func TestMediaEnforcesChatModeAndIsGroupVisibility(t *testing.T) {
	cases := []struct {
		name           string
		msgJSON        string
		invalidManaged bool
		wantAllowed    bool
	}{
		{
			name:        "group chat_type with p2p chat_mode is excluded",
			msgJSON:     `{"message_id":"om_case","chat_id":"oc_case","chat_type":"group","chat_mode":"p2p","msg_type":"image","content":{"image_key":"img_case"}}`,
			wantAllowed: false,
		},
		{
			name:        "group chat_type with is_group false is excluded",
			msgJSON:     `{"message_id":"om_case","chat_id":"oc_case","chat_type":"group","is_group":false,"msg_type":"image","content":{"image_key":"img_case"}}`,
			wantAllowed: false,
		},
		{
			name:        "private chat_type with group chat_mode is allowed",
			msgJSON:     `{"message_id":"om_case","chat_id":"oc_case","chat_type":"private","chat_mode":"group","msg_type":"image","content":{"image_key":"img_case"}}`,
			wantAllowed: true,
		},
		{
			name:        "private chat_type with is_group true is allowed",
			msgJSON:     `{"message_id":"om_case","chat_id":"oc_case","chat_type":"private","is_group":true,"msg_type":"image","content":{"image_key":"img_case"}}`,
			wantAllowed: true,
		},
		{
			name:           "invalid managed visibility still rejects group image",
			msgJSON:        `{"message_id":"om_case","chat_id":"oc_case","chat_type":"group","chat_mode":"group","is_group":true,"msg_type":"image","content":{"image_key":"img_case"}}`,
			invalidManaged: true,
			wantAllowed:    false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "cli")
			log := filepath.Join(dir, "download")
			script := `#!/bin/sh
if [ "$2" = +messages-mget ]; then
 printf '{"messages":[%s]}' "$TEST_MSG_JSON"
 exit 0
fi
if [ "$2" = +messages-resources-download ]; then
 printf called >> "$IMAGE_DOWNLOAD_LOG"
 while [ "$#" -gt 0 ]; do
  if [ "$1" = --output ]; then shift; output="$1"; fi
  shift
 done
 printf '\211PNG\r\n\032\nexample' > "$output"
 printf '{"ok":true}'
 exit 0
fi
exit 1
`
			if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("TEST_MSG_JSON", tc.msgJSON)
			t.Setenv("IMAGE_DOWNLOAD_LOG", log)
			c := connectorWithRunner(adapter.NewRunner(bin, "", 0))
			setReplyVisibility(t, c, `{"inbox_exclude_direct_chats":true}`)
			if tc.invalidManaged && c.SetManagedInboxVisibility([]string{""}, false) == nil {
				t.Fatal("invalid managed visibility was accepted")
			}

			got, err := c.Media(t.Context(), "om_case/img_case")
			if tc.wantAllowed {
				if err != nil || got.Mime != "image/png" || len(got.Data) == 0 {
					t.Fatalf("expected private group image to be allowed, got media=%+v err=%v", got, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "image unavailable") {
				t.Fatalf("expected image unavailable error, got media=%+v err=%v", got, err)
			}
			if _, statErr := os.Stat(log); !os.IsNotExist(statErr) {
				t.Fatal("excluded media still triggered DownloadImage")
			}
		})
	}
}
