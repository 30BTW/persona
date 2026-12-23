package extmgr

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// hubEventWords is the field of each of the hub's events that has words of the assistant, which may name a to-do.
var hubEventWords = map[string]string{"agent.finished": "title", "agent.needs_you": "summary"}

// hubEvent tells the extensions what the hub saw, in the order it saw it (sendEvents), without the words that name a to-do they are
// not shown. The assistant is asked at once, so that neither it nor a slow extension makes the events wait for one another's answers.
func (ps *extensions) hubEvent(topic string, payload map[string]any) {
	n := extensionNotice{topic: topic, payload: payload, words: hubEventWords[topic]}
	if text, _ := payload[n.words].(string); text != "" {
		card, _ := payload["interaction_id"].(string)
		n.told = ps.wordsTold(topic, assistantwire.ExtensionText{Text: text, InteractionID: wireids.InteractionID(card)})
	}
	ps.queueOn(&ps.hubEvents, n)
}

// withoutUntoldWords takes the words of n out unless the assistant said that the extensions are told them.
func (n extensionNotice) withoutUntoldWords() {
	if n.told != nil && !<-n.told {
		n.payload[n.words] = ""
	}
}

// wordsTold gives the assistant's answer about words of an event of topic: no when it does not know, and when it has not said within
// assistantGateRulesTimeout.
func (ps *extensions) wordsTold(topic string, words assistantwire.ExtensionText) <-chan bool {
	told := make(chan bool, 2) // the answer and the end of its time: the first one counts
	if ps == nil || ps.h == nil || !ps.todoWanted(topic) {
		told <- false
		return told
	}
	ctx, cancel := context.WithTimeout(context.Background(), assistantGateRulesTimeout)
	context.AfterFunc(ctx, func() { told <- false })
	go func() { // in this process: it need not end with ctx
		defer cancel()
		defer ps.h.containPanic()
		answer, err := buswire.Call(ctx, ps.h.kbCaller(), assistantwire.ExtensionTextMethod, words)
		told <- err == nil && answer.Told
	}()
	return told
}
