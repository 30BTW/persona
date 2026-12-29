package undeliveredbg

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestIsCompactionRefusal(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantCode   string
		wantReason assistantwire.BusyReason
		wantOK     bool
	}{
		{
			name:   "nil error",
			err:    nil,
			wantOK: false,
		},
		{
			name:     "direct compacting code",
			err:      &rpc.Error{Code: assistantwire.CodeConversationCompacting, Message: "still compacting"},
			wantCode: assistantwire.CodeConversationCompacting,
			wantOK:   true,
		},
		{
			name:     "wrapped compacting code",
			err:      fmt.Errorf("send failed: %w", &rpc.Error{Code: assistantwire.CodeConversationCompacting, Message: "still compacting"}),
			wantCode: assistantwire.CodeConversationCompacting,
			wantOK:   true,
		},
		{
			name: "busy with compacting reason",
			err: &rpc.Error{
				Code:    assistantwire.CodeConversationBusy,
				Message: "busy",
				Data:    json.RawMessage(`{"delivered":"none","reason":"compacting"}`),
			},
			wantCode:   assistantwire.CodeConversationBusy,
			wantReason: assistantwire.BusyReasonCompacting,
			wantOK:     true,
		},
		{
			name: "busy with non-compacting reason",
			err: &rpc.Error{
				Code:    assistantwire.CodeConversationBusy,
				Message: "busy",
				Data:    json.RawMessage(`{"delivered":"none","reason":"background_tasks"}`),
			},
			wantOK: false,
		},
		{
			name:   "unrelated rpc refusal",
			err:    &rpc.Error{Code: "machine_offline", Message: "offline"},
			wantOK: false,
		},
		{
			name:   "plain error",
			err:    errors.New("compacting"),
			wantOK: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, reason, ok := IsCompactionRefusal(tc.err)
			if ok != tc.wantOK || code != tc.wantCode || reason != tc.wantReason {
				t.Fatalf("IsCompactionRefusal(%v) = (%q, %q, %v), want (%q, %q, %v)",
					tc.err, code, reason, ok, tc.wantCode, tc.wantReason, tc.wantOK)
			}
		})
	}
}

func TestChannelKeepParams(t *testing.T) {
	t.Run("text only omits images", func(t *testing.T) {
		p := ChannelKeepParams("hello", "feishu-om_1", nil)
		if p["text"] != "hello" || p["client_msg_id"] != "feishu-om_1" {
			t.Fatalf("unexpected params: %#v", p)
		}
		if _, exists := p["images"]; exists {
			t.Fatalf("unexpected images key: %#v", p["images"])
		}
		filtered, err := FilterParams(p, 4096, assistantwire.CodeBadRequest)
		if err != nil {
			t.Fatalf("FilterParams: %v", err)
		}
		if filtered["text"] != "hello" || filtered["client_msg_id"] != "feishu-om_1" {
			t.Fatalf("filtered = %#v", filtered)
		}
	})

	t.Run("normalizes proto.Image slice to JSON-compatible maps", func(t *testing.T) {
		p := ChannelKeepParams("with pic", "feishu-om_2", []proto.Image{{Mime: "image/png", Data: "AAAA"}})
		imgs, ok := p["images"].([]any)
		if !ok || len(imgs) != 1 {
			t.Fatalf("images = %#v, want []any of len 1", p["images"])
		}
		imgMap, ok := imgs[0].(map[string]any)
		if !ok || imgMap["mime"] != "image/png" || imgMap["data"] != "AAAA" {
			t.Fatalf("images[0] = %#v", imgs[0])
		}
		filtered, err := FilterParams(p, 4096, assistantwire.CodeBadRequest)
		if err != nil {
			t.Fatalf("FilterParams: %v", err)
		}
		if _, ok := filtered["images"].([]any); !ok {
			t.Fatalf("filtered images lost []any shape: %#v", filtered["images"])
		}
	})
}
