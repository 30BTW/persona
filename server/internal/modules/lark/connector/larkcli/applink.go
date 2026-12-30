package larkcli

import (
	"github.com/nwverse/persona/server/extensions/lark/formats"
	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
)

func threadMessageChatID(m adapter.Message) string {
	return formats.ThreadMessageChatID(m.ChatID, m.MessageAppLink)
}
