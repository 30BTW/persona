package proto

import "strings"

// card is the card's class and its secondary actions (#24104, spec/fixtures/card-actions), which MarshalJSON writes as
// its card: what the web client offers on it today, read off the card's own fields. A card its supervisor holds, and
// the cards that answer only with their own choices (an independent review, a tool loop's check, a secret's run or
// hand-off, a command's input), offer none; a kind the hub draws no card for (a module's) has neither, so no card.
func (ix Interaction) card() *PendingCard {
	c := &PendingCard{CardClass: ix.cardClass()}
	switch {
	case c.CardClass == "":
		return nil
	case ix.Delegating && ix.Kind != IxQuestion,
		ix.Kind == IxQuestion && (ix.ToolName == "persona_session_review" || ix.ToolName == "persona_tool_loop"),
		ix.Kind == IxPermission && (ix.ToolName == SecretRunTool || ix.ToolName == SecretHandoffTool || ix.ToolName == CommandInputTool):
		return c
	}
	if ix.Kind == IxQuestion && ix.CanCancel {
		c.Actions = append(c.Actions, PendingCardAction{Key: PendingCardActionKeySkip})
	}
	if !ix.NoHandBack {
		c.Actions = append(c.Actions, PendingCardAction{Key: PendingCardActionKeyHandBack})
	}
	if ix.Kind == IxQuestion {
		c.Actions = append(c.Actions, PendingCardAction{Key: PendingCardActionKeyWriteOther})
	}
	return c
}

// ReplyDraftCard is a reply draft's card (assistantwire.MessageCard; #24104): something others see once the owner
// confirms it, which they can put aside for later or not handle, as the web client offers it while the draft waits.
func ReplyDraftCard() *PendingCard {
	return &PendingCard{CardClass: PendingCardClassConfirmSend, Actions: []PendingCardAction{{Key: PendingCardActionKeyLater}, {Key: PendingCardActionKeyDismiss}}}
}

// WriteBackCard is the card a conversation's write-back makes where the user talks (#24104): something that goes out,
// or closes the item, once they confirm it. Its actions are the item's suggestion's (InboxSuggestionOffers, later
// among them), which change while the card does not.
func WriteBackCard() *PendingCard { return &PendingCard{CardClass: PendingCardClassConfirmSend} }

// cardClass is what the card asks of the owner: to answer a question, a terminal's question or a form (a command's
// input among them); to approve a plan, a tool or a terminal's command; "" for a kind the hub draws no card for.
func (ix Interaction) cardClass() PendingCardClass {
	switch ix.Kind {
	case IxQuestion, IxElicitation:
		return PendingCardClassAnswer
	case IxPlan:
		return PendingCardClassApprove
	case IxPermission:
		if ix.ToolName == CommandInputTool {
			return PendingCardClassAnswer
		}
		return PendingCardClassApprove
	case IxScreen:
		if d := ix.Dialog; d != nil && (d.Command != "" || commandHeading(d.Detail)) {
			return PendingCardClassApprove
		}
		return PendingCardClassAnswer
	}
	return ""
}

// commandHeading: detail starts with a shell command prompt's first row, "Bash command" or "PowerShell command" as a
// whole word (screen reads the same row with commandPromptRE; the web client with isCommandPrompt).
func commandHeading(detail string) bool {
	for _, heading := range []string{"Bash command", "PowerShell command"} {
		if rest, ok := strings.CutPrefix(detail, heading); ok {
			return rest == "" || !(rest[0] == '_' || rest[0] >= '0' && rest[0] <= '9' || rest[0] >= 'A' && rest[0] <= 'Z' || rest[0] >= 'a' && rest[0] <= 'z')
		}
	}
	return false
}
