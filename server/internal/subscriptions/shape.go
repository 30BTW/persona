package subscriptions

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/subscriptions/shaping"
)

// What the shaping of a recipe's calls and answers (internal/subscriptions/shaping) shares with this package and its
// callers.
type (
	Problem      = shaping.Problem
	Shape        = shaping.Shape
	PathValue    = shaping.PathValue
	Item         = shaping.Item
	Continuation = shaping.Continuation
)

var (
	clip    = shaping.Clip
	oneLine = shaping.OneLine
	hashOf  = shaping.HashOf
)

// emptyObject is what a recipe's args default to.
var emptyObject = json.RawMessage(`{}`)

func cmpOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
