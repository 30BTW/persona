package briefs

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/channel"
)

// ExternalSupervisionPrefix marks an outside supervisor's message prefix. TEMPORARY stopgap.
const ExternalSupervisionPrefix = "<外部督办>" // i18n-ignore: the literal prefix of that message

// isNonIMOriginChannel reports whether id is a built-in reserved non-IM channel prefix (every entry in
// channel.Reserved other than channel.Feishu) that never identifies an external IM DM origin.
func isNonIMOriginChannel(id string) bool {
	return id != channel.Feishu && slices.Contains(channel.Reserved, id)
}

// OwnerAsked reports whether the owner themselves started the work described by b.
func OwnerAsked(b TaskBrief) bool {
	return b.StartedBy == ByOwner && b.Request != nil &&
		!strings.HasPrefix(strings.TrimSpace(b.Request.Text), ExternalSupervisionPrefix)
}

// KnownOriginChannels returns the channel-neutral allowlist of external IM channels whose client_msg_id prefixes can
// anchor an owner-asked brief: the built-in Feishu IM channel plus any registered plugin IM channels.
func KnownOriginChannels(views []channel.View) []string {
	out := []string{channel.Feishu}
	for _, v := range views {
		if v.Source != channel.SourcePlugin || v.Kind != channel.KindIM {
			continue
		}
		if !channel.ValidID(v.ID) || isNonIMOriginChannel(v.ID) || slices.Contains(out, v.ID) {
			continue
		}
		out = append(out, v.ID)
	}
	return out
}

// NeedsChannelLookup reports whether clientMsgID carries a valid non-reserved plugin channel prefix that requires
// querying the hub's channel list to confirm it is an IM channel.
func NeedsChannelLookup(clientMsgID string) bool {
	head, rest, ok := strings.Cut(strings.TrimSpace(clientMsgID), "-")
	if !ok || strings.TrimSpace(rest) == "" {
		return false
	}
	if head == channel.Feishu || !channel.ValidID(head) || slices.Contains(channel.Reserved, head) {
		return false
	}
	return true
}

// ParseOriginChannel extracts (channel, channelMessageID) from an owner message's client_msg_id when it matches one of
// known external IM channels. Non-IM channels (app, web, voice, siri, watch, lark_agent), UUIDs, and malformed IDs with
// an empty message part return ("", "").
func ParseOriginChannel(clientMsgID string, known []string) (ch, msgID string) {
	trimmed := strings.TrimSpace(clientMsgID)
	if trimmed == "" {
		return "", ""
	}
	ch = channel.FromClientMsgID(trimmed, known)
	if ch == "" || isNonIMOriginChannel(ch) {
		return "", ""
	}
	msgID = strings.TrimSpace(strings.TrimPrefix(trimmed, ch+"-"))
	if msgID == "" {
		return "", ""
	}
	return ch, msgID
}

// IsBotGroupTopicFraming reports whether rawText's leading Persona context block marks a group-topic message rather
// than a private DM. Only the leading <persona-context> header is inspected so user body text is never misclassified.
func IsBotGroupTopicFraming(rawText string) bool {
	trimmed := strings.TrimSpace(rawText)
	if !strings.HasPrefix(trimmed, "<persona-context") {
		return false
	}
	end := strings.Index(trimmed, "</persona-context>")
	if end < 0 {
		return false
	}
	head := trimmed[:end]
	return strings.Contains(head, "replied to this message in a Lark group topic") ||
		strings.Contains(head, "在飞书群里的话题里回复了这条消息") || // i18n-ignore: exact prompt framing marker from bot/message.md
		strings.Contains(head, "Lark のグループトピックでこのメッセージに返信しました") // i18n-ignore: exact prompt framing marker from bot/message.md
}

// OwnerRequest builds a BriefRequest from an owner's message, preserving verbatim text (clipped to RequestMax) and
// recording its originating external IM channel and message ID when the message came from a private IM chat.
func OwnerRequest(text string, at time.Time, conversation, id, clientMsgID, rawText string, known []string) *BriefRequest {
	req := &BriefRequest{Text: text, At: at.UTC(), Conversation: conversation, MessageID: id}
	req.LimitText()
	if !IsBotGroupTopicFraming(rawText) {
		req.Channel, req.ChannelMessageID = ParseOriginChannel(clientMsgID, known)
	}
	return req
}

// OriginChannel returns the external IM channel and source message ID recorded on an owner-asked brief.
func OriginChannel(b TaskBrief) (ch, msgID string) {
	if !OwnerAsked(b) || b.Request == nil {
		return "", ""
	}
	ch = strings.TrimSpace(b.Request.Channel)
	msgID = strings.TrimSpace(b.Request.ChannelMessageID)
	if ch == "" || isNonIMOriginChannel(ch) {
		return "", ""
	}
	return ch, msgID
}
