package feed

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// TextTold answers whether the extensions are told the words of an event. Those of a card that is pending are told as the card is:
// the ones the assistant asks about a to-do with, only when an extension is shown the to-do (proto.Interaction.WithInputTodos).
// Those of a card that is over are not. Any others are told unless they name a to-do it is not shown; said is which to-dos each text names.
func (s *Component) TextTold(said func(texts []string) [][]string) func(context.Context, assistantwire.ExtensionText) (assistantwire.ExtensionTextTold, error) {
	return func(ctx context.Context, p assistantwire.ExtensionText) (assistantwire.ExtensionTextTold, error) {
		if err := s.host.EnsureTodosLoaded(ctx); err != nil {
			return assistantwire.ExtensionTextTold{}, err
		}
		if p.InteractionID != "" {
			pending := s.host.PendingInteractions()
			i := slices.IndexFunc(pending, func(ix proto.Interaction) bool { return ix.ID == p.InteractionID.String() })
			if i < 0 { // answered already: a to-do it was about may be gone with it
				return assistantwire.ExtensionTextTold{}, nil
			}
			var todos []string
			for _, id := range pending[i].InputTodos() {
				todos = append(todos, id.String())
			}
			hidden := s.host.TodosHidden(ctx, todos)
			told, _ := pending[i].WithInputTodos(func(id wireids.TodoID) bool {
				hide, judged := hidden[id.String()]
				return judged && !hide
			})
			return assistantwire.ExtensionTextTold{Told: told.Summary == pending[i].Summary}, nil
		}
		named := said([]string{p.Text})[0]
		hidden := s.host.TodosHidden(ctx, named)
		return assistantwire.ExtensionTextTold{Told: !slices.ContainsFunc(named, func(id string) bool {
			hide, judged := hidden[id]
			return hide || !judged
		})}, nil
	}
}
