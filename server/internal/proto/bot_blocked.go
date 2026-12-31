package proto

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A bot whose folder is blocked on its computer is handled in the app it runs in alone (#51007, docs/protocol/protocol.md
// "A bot in a blocked folder"): Persona lists it, and refuses to read, open, start, write or answer for it. The manager
// refuses, and the bot's computer does again.

// CodeBotBlocked is what every such refusal says. Nothing was delivered of the request that gets it. Of an earlier try of
// the same request it says nothing.
const CodeBotBlocked = "bot_blocked"

// BotBlockedRefusal is the refusal, in message's words.
func BotBlockedRefusal(message string) *rpc.Error {
	return &rpc.Error{Code: CodeBotBlocked, Message: message, Data: json.RawMessage(`{"delivered":"none","retryable":false}`)}
}

// RefusedForBlockedBot: method, a call about one session, is refused when the session is a chat of such a bot. That is every
// call but those that let go of something and tell nothing of the chat: a stop, taking back what has not gone out yet, the end
// of a watch, a read mark, and whether a message that is not certain has arrived.
func RefusedForBlockedBot(method string) bool {
	switch method {
	case "session.interrupt", nodeproto.OwnerInterrupt, "session.queue.withdraw", "session.unwatch", "session.unfollow", "terminal.unwatch",
		"session.seen", MethodSessionEchoStatus:
		return false
	}
	// The assistant's own conversations are no bot's, and a call about a bot itself is refused where the bot is known (agents,
	// orcahost): one that only asks how it is doing keeps its row.
	return !strings.HasPrefix(method, "assistant.") && !strings.HasPrefix(method, "agentbot.")
}

// SessionsOfCall are the sessions the parameters of a call name: the one it is about, and the one a start goes on with.
func SessionsOfCall(params any) []string {
	raw, ok := params.(json.RawMessage)
	if !ok {
		raw, _ = json.Marshal(params)
	}
	var named struct {
		Session string `json:"session_id"`
		Resume  string `json:"resume_session_id"`
	}
	if json.Unmarshal(raw, &named) != nil {
		return nil
	}
	var sessions []string
	for _, id := range []string{named.Session, named.Resume} {
		if id != "" {
			sessions = append(sessions, id)
		}
	}
	return sessions
}
