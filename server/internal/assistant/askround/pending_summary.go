package askround

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	ownPendingAskUserMaxItems = 5
	ownPendingAskUserMaxBytes = 768
	ownPendingAskQuestionMax  = 80
	ownPendingAskHeader       = "Pending ask_user cards from this conversation (keep open during follow-up or clarifying questions; if the user clearly answered or decided in chat, go by their message and withdraw the stale card via ask_user_withdraw, via tool search if folded):"
)

// FormatOwnPendingAskUsers returns a compact, strictly same-origin summary of this conversation's
// still-pending wait:false / released ask_user cards for <persona-context>, or "" when none are active.
func FormatOwnPendingAskUsers(ctx context.Context, h Host, b *Book, machine, session string) string {
	if b == nil || strings.TrimSpace(machine) == "" || strings.TrimSpace(session) == "" {
		return ""
	}
	b.Lock()
	if !Load(ctx, h, b) {
		b.Unlock()
		return ""
	}
	list := slices.Clone(b.List())
	b.Unlock()
	return formatOwnPendingAskUsers(list, machine, session)
}

func formatOwnPendingAskUsers(list []AskLater, machine, session string) string {
	if strings.TrimSpace(machine) == "" || strings.TrimSpace(session) == "" || len(list) == 0 {
		return ""
	}
	var own []proto.Interaction
	for _, a := range list {
		if a.Message != "" || !a.EndedAt.IsZero() {
			continue
		}
		ix := a.Interaction
		if ix.ID == "" || ix.Kind != proto.IxQuestion || ix.ToolName != "ask_user" {
			continue
		}
		if ix.MachineID != machine || ix.SessionID != session {
			continue
		}
		own = append(own, ix)
	}
	if len(own) == 0 {
		return ""
	}
	slices.SortStableFunc(own, func(a, b proto.Interaction) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	var out strings.Builder
	out.WriteString(ownPendingAskHeader)
	shown := 0
	for _, ix := range own {
		if shown >= ownPendingAskUserMaxItems {
			break
		}
		line := formatOwnPendingAskLine(ix)
		if out.Len()+len(line) > ownPendingAskUserMaxBytes {
			break
		}
		out.WriteString(line)
		shown++
	}
	if shown == 0 {
		return ""
	}
	return out.String()
}

// Depth reads only the optional owner effort hint from preserved ask_user input.
func Depth(ix proto.Interaction) string {
	var input struct {
		Depth string `json:"depth"`
	}
	if ix.ToolName != "ask_user" || json.Unmarshal(ix.ToolInput, &input) != nil || assistantwire.ValidateDepth(input.Depth) != nil {
		return ""
	}
	return input.Depth
}

func formatOwnPendingAskLine(ix proto.Interaction) string {
	var qs []string
	for _, q := range ix.Questions {
		if s := sanitizePendingAskText(q.Question); s != "" {
			qs = append(qs, s)
		}
	}
	summary := Clip(oneLine(joinQuestions(qs)), ownPendingAskQuestionMax)
	if depth := Depth(ix); depth != "" {
		summary += " [depth=" + depth + "]"
	}
	if summary == "" {
		return "\n- " + sanitizePendingAskText(ix.ID)
	}
	return "\n- " + sanitizePendingAskText(ix.ID) + ": " + summary
}

func sanitizePendingAskText(s string) string {
	cleaned := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '<' || r == '>' {
			return ' '
		}
		return r
	}, s)
	return oneLine(cleaned)
}
