package orcahost

import (
	"cmp"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A bot whose folder a rule of the computer's blocks is handled in Orca alone (#51007, docs/protocol/protocol.md "A bot in a
// blocked folder"). The roster still says that it is there and what it is doing. Every call that reads, opens, starts or
// writes for it is refused (proto.CodeBotBlocked), and the bridge gives Orca no answer for it.

// bot: a rule blocks folder, a bot's. Of one that lives nobody knows where that is not known.
func (blocked BlocksChat) bot(folder string) bool {
	return blocked != nil && folder != "" && blocked("", folder)
}

func botBlocked(ctx context.Context) error {
	return proto.BotBlockedRefusal(i18n.T(i18n.From(ctx), "rpc-errors.bot_blocked"))
}

// refuse is why method, a call about one bot, is not answered. What a roster and agentbot.describe say of a blocked bot is no word of
// its chats (withoutBlocked): they are. The bot's folder is looked up in Orca when no roster has said it since the node started, and
// only while some folder is blocked.
func (n *NodeBots) refuse(ctx context.Context, method string, raw json.RawMessage, client func() *Runtime, chats map[string]string,
	kept []orcawire.BotQuestion, blocked BlocksChat) error {
	if method == "agentbot.roster" || blocked == nil || !blocked("", "") {
		return nil
	}
	var req struct {
		BotID     proto.OrcaRef `json:"bot_id"`
		SessionID string        `json:"session_id"`
	}
	_ = json.Unmarshal(raw, &req) // a call that cannot be read is refused as such
	bot := cmp.Or(req.BotID, n.owner(req.SessionID))
	if bot != "" && n.roster.folder(bot) == "" {
		_, _ = n.roster.Read(ctx, client(), chats, kept) // which notes it
	}
	if method == "agentbot.describe" {
		return nil
	}
	refused := blocked.bot(n.roster.folder(bot))
	if !refused && req.BotID == "" && req.SessionID != "" { // the chat may be of a bot nobody knows yet, or work elsewhere
		page, err := agentBotRead(ctx, client(), req.SessionID, "", 1)
		refused = err == nil && blocked.bot(page.folder)
	}
	if refused {
		return botBlocked(ctx)
	}
	return nil
}

// owner is the bot whose chat the Orca session is, as Orca lists the chats of each; "" while the bridge has not read that.
func (n *NodeBots) owner(session string) proto.OrcaRef {
	if b := n.bridge.Load(); b != nil && session != "" {
		return b.bots.botMeta().botIDFor(session)
	}
	return ""
}

// Folders are the home folders of the bots the bridge knows.
func (h *BotHomes) Folders() (folders []string) {
	if h != nil {
		for _, home := range h.homes {
			if home.folder != "" {
				folders = append(folders, home.folder)
			}
		}
	}
	return folders
}

// Lists: the bridge lists session as the open Home Chat of the bot that lives in home.
func (h *BotHomes) Lists(session, home string) bool {
	return h != nil && slices.ContainsFunc(h.homes, func(b orcaBotHome) bool { return b.session == session && b.folder == home })
}

// UnderBot: folder is a bot's home folder, home, or in it.
func UnderBot(folder, home string) bool {
	return home != "" && underFolder(folder, filepath.Clean(home))
}

// rulesUnknown is how long a bridge that has just started waits for a manager to ask about the bots, and so for the rules, before
// it sends an answer that was on its way when the last one ended.
const rulesUnknown = time.Minute

// refusesBot: Orca gets no answer for bot from here, as a rule blocks its folder. known is false while no call has told the rules
// yet and one still may.
func (b *Bridge) refusesBot(bot proto.OrcaRef) (refuses, known bool) {
	n := b.of.Load()
	if n == nil {
		return false, true // no node around it (tests)
	}
	blocks := n.blocks.Load()
	if blocks == nil {
		return false, b.now().Sub(b.began) >= rulesUnknown
	}
	folder := ""
	if meta := b.bots.botMeta(); meta != nil {
		_, folder = meta.bot(bot)
	}
	return blocks.bot(folder) || blocks.bot(n.roster.folder(bot)), true
}

// refusesChat is refusesBot for the bot whose chat the Orca session is; no other chat is refused.
func (b *Bridge) refusesChat(orca string) bool {
	bot := b.bots.botMeta().botIDFor(orca)
	if bot == "" {
		return false
	}
	refuses, _ := b.refusesBot(bot)
	return refuses
}
