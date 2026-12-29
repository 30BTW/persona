package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// MainCodexQuestion projects only accepted async messages. The app-server
// answers blocking requestUserInput calls through the original RPC instead.
func MainCodexQuestion(ask transcript.CodexAsk, session, cwd string, now time.Time) (proto.Interaction, bool) {
	expires := ask.At.Add(codexask.AskMaxAge)
	if !ask.Async || !now.Before(expires) {
		return proto.Interaction{}, false
	}
	ix := ask.QuestionCard(session, "codex", cwd, "", expires)
	ix.CanQueueAnswer, ix.CanAnswerWorking = true, true
	return ix, true
}

// DeliverMainCodexReply runs under the session write lock. The rollout lock
// protects the parser only. Never hold it across an app-server call.
func DeliverMainCodexReply(ctx context.Context, card proto.Interaction, r proto.Resolution, poll time.Duration,
	read func(func(*transcript.CodexAsks)) bool, send func(context.Context, string) error) error {
	if !card.IsNativeCodexQuestion() {
		return &rpc.Error{Code: proto.CodexAnswerGone, Message: "The question is no longer open."}
	}
	reply := codexask.ReplyAsk{CallID: card.ToolUseID}
	for i, q := range card.Questions {
		reply.Questions = append(reply.Questions, codexask.ReplyQuestion{Index: card.NativeQuestionIndices[i], Question: q.Question})
	}
	msg, err := codexask.ReplyText(&reply, r)
	if err != nil {
		return err
	}
	// A partial answer replaces the card without changing the call or timestamp.
	open := func(asks *transcript.CodexAsks) bool {
		for _, ask := range asks.Open() {
			if ask.CallID == card.ToolUseID && ask.At.Equal(card.CreatedAt) {
				current, ok := MainCodexQuestion(ask, card.SessionID, card.Cwd, time.Now())
				return ok && current.ID == card.ID
			}
		}
		return false
	}
	var pending, seen bool
	if !read(func(asks *transcript.CodexAsks) {
		pending = open(asks)
		if pending {
			asks.ExpectReply(msg)
		}
	}) {
		return codexask.AnswerWaiting("The conversation record is temporarily unavailable.", "transcript_unavailable")
	}
	if !pending {
		return &rpc.Error{Code: proto.CodexAnswerGone, Message: "The question is no longer open."}
	}
	defer read(func(asks *transcript.CodexAsks) { asks.ExpectReply("") })
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := send(ctx, msg); err != nil {
		return err
	}
	// A successful turn/start or turn/steer acknowledges submission. Only
	// the matching UserMessage confirms the selected answers.
	tick := time.NewTicker(poll)
	defer tick.Stop()
	for {
		if read(func(asks *transcript.CodexAsks) {
			seen, pending = asks.ReplySeen(), open(asks)
		}) {
			if seen {
				return nil
			}
			if !pending {
				return &rpc.Error{Code: proto.CodexAnswerGone, Message: "The question closed before Codex confirmed the answer."}
			}
		}
		select {
		case <-ctx.Done():
			return &rpc.Error{Code: proto.AnswerUnconfirmed, Message: "Codex did not confirm delivery. Check the conversation before answering again."}
		case <-tick.C:
		}
	}
}
