package inboxread

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/formats"
	cli "github.com/nwverse/persona/server/extensions/lark/larkcli"
)

// MessageImage accepts the two official CLI projections, structured image_key
// content and the shortcut's [Image: key] text. No remote URL is accepted.
func MessageImage(m cli.Message) []wire.ConnectorThreadMedia {
	if m.Deleted || m.MsgType != "image" {
		return nil
	}
	raw := m.Content
	var text string
	if json.Unmarshal(raw, &text) == nil {
		raw = json.RawMessage(text)
	}
	var content struct {
		ImageKey string `json:"image_key"`
		Text     string `json:"text"`
	}
	_ = json.Unmarshal(raw, &content)
	key := content.ImageKey
	if key == "" {
		if content.Text != "" {
			text = content.Text
		}
		text = strings.TrimSpace(text)
		if strings.HasPrefix(text, "[Image: ") && strings.HasSuffix(text, "]") {
			key = text[len("[Image: ") : len(text)-1]
		}
	}
	if !ImageID(m.MessageID, "om_") || !ImageID(key, "img_") {
		return nil
	}
	return []wire.ConnectorThreadMedia{{Kind: "image", Ref: m.MessageID + "/" + key}}
}

func ImageID(value, prefix string) bool {
	if !strings.HasPrefix(value, prefix) || len(value) <= len(prefix) || len(value) > 256 {
		return false
	}
	for _, c := range value[len(prefix):] {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func MessageTime(message cli.Message) (time.Time, bool) {
	return formats.MessageTime(message.CreateTime, cli.Zone())
}

func SourceAppLink(m cli.Message) string {
	return formats.SourceAppLink(m.MessageAppLink)
}

func ValidOpaqueID(value string) bool {
	if len(value) == 0 || len(value) > 200 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}
