package channelroute

import (
	"fmt"
	"log"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

var (
	channelObserveMu   sync.RWMutex
	channelObserveLogf = log.Printf
)

// SendPieces delivers the answer in the pieces the channel can hold, attaches images to the last text piece,
// and emits each outbound file in its own follow-up channel.send frame (ref#file-1, ref#file-2, ...) so each
// large attachment stays below RPC frame limits and gets its own upload timeout and idempotent retry budget.
func SendPieces(view channel.View, reply channel.SendParams, card proto.ToneCardRef, collectMedia func(string) (string, []channel.Blob, []channel.Blob), send func(map[string]any) error) error {
	text := channel.TrimAnswer(reply.Text)
	var images, files []channel.Blob
	if collectMedia != nil && (reply.Kind == channel.OutAnswer || reply.Kind == channel.OutPush) {
		text, images, files = collectMedia(text)
	}
	if !view.Capabilities.ImagesOut {
		images = nil
	}
	if !view.Capabilities.FilesOut || reply.Kind != channel.OutAnswer || view.Kind == channel.KindMention {
		files = nil
	}
	if text == "" && len(images) == 0 && len(files) == 0 {
		return nil
	}
	// Evaluate Layer 1 visible-write observation once on the full unsplit text before channel.Split
	// so cross-piece tokens, code fences, and URLs are never broken across piece boundaries.
	// KindMention replies are recorded and observed with connector metadata via extmgr.recordMentionSent.
	var obsPrep visiblewrite.PreparedWrite
	if view.Kind != channel.KindMention && reply.Kind == channel.OutAnswer && text != "" {
		obsPrep = ObserveReplyEnvelope(text, nil, nil)
	}
	if text != "" || len(images) > 0 {
		pieces := channel.Split(text, view.Capabilities.MaxText)
		for index, piece := range pieces {
			ref := reply.Ref
			if len(pieces) > 1 {
				ref = fmt.Sprintf("%s#%d", ref, index)
			}
			params := map[string]any{"channel": view.ID, "ref": ref, "text": piece, "kind": reply.Kind, "reply_to": reply.ReplyTo, "tone_card": card}
			if index == len(pieces)-1 && len(images) > 0 {
				params["images"] = images
			}
			if err := send(params); err != nil {
				return err
			}
		}
	}
	for index, file := range files {
		params := map[string]any{
			"channel":   view.ID,
			"ref":       fmt.Sprintf("%s#file-%d", reply.Ref, index+1),
			"text":      "",
			"kind":      reply.Kind,
			"reply_to":  reply.ReplyTo,
			"tone_card": card,
			"files":     []channel.Blob{file},
		}
		if err := send(params); err != nil {
			return err
		}
	}
	if obsPrep.Result().HasFindings() {
		logChannelObservation(obsPrep)
	}
	return nil
}

func logChannelObservation(prep visiblewrite.PreparedWrite) {
	channelObserveMu.RLock()
	logf := channelObserveLogf
	channelObserveMu.RUnlock()
	if logf == nil {
		return
	}
	obs := prep.Observations()
	codes := make([]string, 0, len(obs))
	for _, o := range obs {
		codes = append(codes, fmt.Sprintf("%s:%d", o.Code, o.Count))
	}
	summary := prep.TelemetrySummary("")
	var extra []string
	if h := summary.ShortDraftHash(); h != "" {
		extra = append(extra, "draft_hash="+h)
	}
	if n := summary.UnresolvedEntities(); n > 0 {
		extra = append(extra, fmt.Sprintf("unresolved_entities=%d", n))
	}
	if len(extra) > 0 {
		logf("visiblewrite: surface=channel_reply tool=%s observations=%s %s", ReplyTool, strings.Join(codes, ","), strings.Join(extra, " "))
		return
	}
	logf("visiblewrite: surface=channel_reply tool=%s observations=%s", ReplyTool, strings.Join(codes, ","))
}
