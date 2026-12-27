package main

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

type conversationTarget struct {
	chatID, threadID, runID string
}

type assistantEventSender interface {
	sendEvent(context.Context, conversationTarget, wire.AssistantEventParams) (wire.AssistantEventResult, error)
}

// mainAgentEventSender delivers all feishu-oncall extension events directly to the
// Persona Main Agent (leaving ConversationID empty so Hub routes to main).
type mainAgentEventSender struct {
	hub assistantEventHub
}

func newMainAgentEventSender(hub assistantEventHub) *mainAgentEventSender {
	return &mainAgentEventSender{hub: hub}
}

func (s *mainAgentEventSender) sendEvent(ctx context.Context, _ conversationTarget, ev wire.AssistantEventParams) (wire.AssistantEventResult, error) {
	if s == nil || s.hub == nil {
		return wire.AssistantEventResult{}, errors.New("missing assistant event hub")
	}
	ev.ConversationID = ""
	if ev.Replace == wire.AssistantEventReplaceDefault {
		ev.Replace = wire.AssistantEventReplaceFalse
	}
	eventCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := s.hub.AssistantEvent(eventCtx, ev)
	if err == nil && !slices.Contains(wire.AssistantEventDeliveries, res.Delivery) {
		err = errors.New("assistant event acknowledgement missing")
	}
	return res, err
}
