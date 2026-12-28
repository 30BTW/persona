package conversationhistory

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// StripUntrustedParams removes hub-only provenance keys from user-supplied send params so callers cannot forge
// automated or verified origins.
func StripUntrustedParams(params map[string]any) {
	delete(params, "source")
	delete(params, "message_source")
	delete(params, "origin")
	delete(params, "sender_kind")
}

// ClassifyOrigin derives the structured origin and sender_kind of a conversation item strictly from facts recorded
// by the hub when the message was accepted (Item.Source, verified message-source JSON envelopes, Item.From,
// Item.Injected, Item.NativeLoopID, Item.Botmux, and Role="assistant").
//
// It never guesses from message body prose and never defaults an uncertain user item to human_direct or human.
// Role="assistant" never emits a user-side origin, MessageSource.Origin only accepts automated origins, and
// human_direct is granted exclusively through durable OwnerReceipts verification in MessageWithReceipts.
func ClassifyOrigin(it proto.Item) (assistantwire.AssistantMessageOrigin, assistantwire.AssistantMessageSenderKind) {
	if it.Role == "assistant" {
		if it.RuntimePlaceholder {
			return "", assistantwire.AssistantMessageSenderSystem
		}
		return "", assistantwire.AssistantMessageSenderAgent
	}
	if it.Role != "user" {
		return "", ""
	}
	src := prompts.StructuredItemSource(it)
	if src != nil {
		if origin, kind, ok := automatedSourceOrigin(src.Origin); ok {
			return origin, kind
		}
		switch src.Kind {
		case proto.SourceConversation, proto.SourceSideConversation:
			return assistantwire.AssistantMessageOriginA2ARelay, assistantwire.AssistantMessageSenderAgent
		case proto.SourcePatrol, proto.SourceFollowup, proto.SourceScheduledTask:
			return assistantwire.AssistantMessageOriginCron, assistantwire.AssistantMessageSenderSystem
		case proto.SourceExtension:
			return assistantwire.AssistantMessageOriginAssistantEvent, assistantwire.AssistantMessageSenderSystem
		case proto.SourceSupervision, proto.SourceNotice, proto.SourceAutoContinue,
			proto.SourceReaction, proto.SourceWeeklyReview, proto.SourceOwnerWordsProgress:
			return assistantwire.AssistantMessageOriginSystemSnapshot, assistantwire.AssistantMessageSenderSystem
		}
	}
	if it.From != "" {
		return assistantwire.AssistantMessageOriginA2ARelay, assistantwire.AssistantMessageSenderAgent
	}
	if it.Injected != nil {
		switch it.Injected.Kind {
		case proto.InjectedFollowup:
			return assistantwire.AssistantMessageOriginCron, assistantwire.AssistantMessageSenderSystem
		case proto.InjectedExtensionEvent:
			return assistantwire.AssistantMessageOriginAssistantEvent, assistantwire.AssistantMessageSenderSystem
		case proto.InjectedSystem, proto.InjectedTaskNotice:
			return assistantwire.AssistantMessageOriginSystemSnapshot, assistantwire.AssistantMessageSenderSystem
		}
	}
	if it.NativeLoopID != "" {
		return assistantwire.AssistantMessageOriginCron, assistantwire.AssistantMessageSenderSystem
	}
	if it.Botmux != nil {
		switch it.Botmux.Kind {
		case proto.BotmuxMessage:
			switch it.Botmux.SenderType {
			case proto.BotmuxSenderUser:
				// channel_human identifies a human sender on an external channel (which in a group chat may be
				// someone other than the owner and must not be equated with human_direct).
				return assistantwire.AssistantMessageOriginChannelHuman, assistantwire.AssistantMessageSenderHuman
			case proto.BotmuxSenderBot:
				return assistantwire.AssistantMessageOriginChannelBot, assistantwire.AssistantMessageSenderBot
			default:
				return "", ""
			}
		case proto.BotmuxTrigger:
			return assistantwire.AssistantMessageOriginSystemSnapshot, assistantwire.AssistantMessageSenderSystem
		default:
			return "", ""
		}
	}
	return "", ""
}

func automatedSourceOrigin(o proto.MessageOrigin) (assistantwire.AssistantMessageOrigin, assistantwire.AssistantMessageSenderKind, bool) {
	switch o {
	case proto.MessageOriginAlert:
		return assistantwire.AssistantMessageOriginAlert, assistantwire.AssistantMessageSenderSystem, true
	case proto.MessageOriginAssistantEvent:
		return assistantwire.AssistantMessageOriginAssistantEvent, assistantwire.AssistantMessageSenderSystem, true
	case proto.MessageOriginA2ARelay:
		return assistantwire.AssistantMessageOriginA2ARelay, assistantwire.AssistantMessageSenderAgent, true
	case proto.MessageOriginSystemSnapshot:
		return assistantwire.AssistantMessageOriginSystemSnapshot, assistantwire.AssistantMessageSenderSystem, true
	case proto.MessageOriginCron:
		return assistantwire.AssistantMessageOriginCron, assistantwire.AssistantMessageSenderSystem, true
	case proto.MessageOriginChannelBot:
		return assistantwire.AssistantMessageOriginChannelBot, assistantwire.AssistantMessageSenderBot, true
	default:
		return "", "", false
	}
}

func isAutomatedOrigin(origin assistantwire.AssistantMessageOrigin) bool {
	switch origin {
	case assistantwire.AssistantMessageOriginChannelBot,
		assistantwire.AssistantMessageOriginAssistantEvent,
		assistantwire.AssistantMessageOriginAlert,
		assistantwire.AssistantMessageOriginA2ARelay,
		assistantwire.AssistantMessageOriginSystemSnapshot,
		assistantwire.AssistantMessageOriginCron:
		return true
	default:
		return false
	}
}

func applyUserText(msg *assistantwire.AssistantMessage, it proto.Item) bool {
	text := transcript.StripInjected(it.Text)
	if text == "" || SlashCommandRe.MatchString(text) {
		return false
	}
	msg.Role, msg.Text = "user", text
	if spoken, voice := prompts.ParseVoiceMessage(it.Text); voice {
		msg.Via, msg.Spoken = assistantwire.AssistantMessageViaVoice, spoken
	}
	return true
}
