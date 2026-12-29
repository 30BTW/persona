package channelpace

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/pushrefuse"
)

// AnswerSend delivers one composed answer piece to a channel owner. The root supplies the channelSendFrom boundary,
// which owns image collection, the send-once current check and the hub map call. A piece that into takes is not sent.
type AnswerSend func(ctx context.Context, p channel.SendParams, machine string, card proto.ToneCardRef, into func(params map[string]any) bool) error

// turnRef names what a run sends for the turn it is at.
func turnRef(r *channel.Run) string {
	ref := r.ID + ":" + fmt.Sprint(r.Base)
	if r.Held && !r.HeldAt.IsZero() {
		ref += ":" + fmt.Sprint(r.HeldAt.UnixNano())
	}
	return ref
}

// AnswerSink composes a run's answer and note into the pieces the channel takes, each by its ref, and sends it once.
// A send that can never succeed (cannot_send, the channel is gone) is logged and swallowed, matching the sink contract;
// any other error is returned so the run can try again with the same refs. exts are the run's channel values read
// under the book lock by the root. progress is the run's progress message, which the answer replaces or closes.
func AnswerSink(ctx context.Context, id string, r *channel.Run, answer, note string, took time.Duration, quiet bool, exts map[string]string, progress Progress, send AnswerSend, logf func(format string, args ...any)) error {
	if quiet {
		progress.End(ctx, took)
		return nil
	}
	text := channel.TrimAnswer(channel.TrimAnswer(answer) + "\n\n" + note)
	machine := "" // files on its computer only in an answer the owner alone sees
	if channel.PrivateReply(exts) {
		machine = r.MachineID
	}
	params := channel.SendParams{Ref: turnRef(r), Text: text, Kind: channel.OutAnswer, ReplyTo: r.ReplyTo}
	err := send(ctx, params, machine, r.ToneCard, progress.Into(ctx, params.Ref, took))
	if errors.Is(err, pushrefuse.ErrCannotSend) || errors.Is(err, pushrefuse.ErrNoChannel) {
		logf("channels: %s: an answer could not be sent: %v", id, err)
		return nil
	}
	return err
}

// AnswerExtKeys are the run extension keys that decide whether an answer may reference the owner's machine files.
var AnswerExtKeys = []string{"public", "chat_kind", "chat", "chat_id", "thread", "topic_id", "reply_scope"}
