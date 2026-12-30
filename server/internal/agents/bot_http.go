package agents

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/proto"
)

// BotChatCall is one of the calls about a bot's chats (docs/protocol/protocol.md "A bot's chats"): whether it changes
// something, and what it does.
type BotChatCall struct {
	writes bool
	do     func(ctx context.Context, s *Service, id string, req proto.SessionBotChatRequest, mayWrite bool) (any, error)
}

// The calls.
var (
	ReadBotChats = BotChatCall{do: func(ctx context.Context, s *Service, id string, _ proto.SessionBotChatRequest, mayWrite bool) (any, error) {
		return s.BotChats(ctx, id, mayWrite)
	}}
	StartBotChat = BotChatCall{writes: true, do: func(ctx context.Context, s *Service, id string, req proto.SessionBotChatRequest, _ bool) (any, error) {
		return s.StartBotChat(ctx, id, req)
	}}
	OpenBotChat = BotChatCall{writes: true, do: func(ctx context.Context, s *Service, id string, req proto.SessionBotChatRequest, _ bool) (any, error) {
		return s.OpenBotChat(ctx, id, req)
	}}
)

// ServeBotChats answers call for the session {id}. extension: the caller is one, which gets nothing here; owner: it is one
// of the user's own apps with full access. A bot works with its owner's rights on their computer, and a new chat is its
// owner's, so nobody else opens or starts one, and nothing of the request reaches the computer.
func (s *Service) ServeBotChats(w http.ResponseWriter, r *http.Request, call BotChatCall, extension, owner bool) {
	if extension || call.writes && !owner {
		apierr.Write(w, http.StatusForbidden, errors.New("this device cannot use a bot's chats"))
		return
	}
	var req proto.SessionBotChatRequest
	if call.writes {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&req); err != nil {
			apierr.Write(w, http.StatusBadRequest, errors.New("the request is not valid JSON"))
			return
		}
	}
	id := r.PathValue("id")
	answer, err := call.do(r.Context(), s, id, req, owner)
	if err != nil {
		code := ErrorCode(err)
		if s.logf("agents: bot chats of %s: %s (%d)", id, code, HTTPStatus(err)); code == "" {
			apierr.Write(w, HTTPStatus(err), err)
			return
		}
		apierr.WriteCode(w, HTTPStatus(err), code, err)
		return
	}
	apierr.WriteJSON(w, answer)
}
