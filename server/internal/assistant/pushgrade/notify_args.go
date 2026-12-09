package pushgrade

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Args is what notify_user is called with. It is an alias of the anonymous shape, not a new record: the fields mirror
// the tool's JSON arguments, so nothing here is a concept the domain model should own.
type Args = struct {
	Title      string `json:"title"`
	Body       string `json:"body"`
	PushLevel  string `json:"push_level"`
	RelatedKey string `json:"related_key"`
	OwnerQuote string `json:"owner_quote"`
}

// ParseArgs reads and checks a notify_user call. An empty level is passed through, not normalised to P1: with push
// grading on the hub decides by conversation (the main conversation's ordinary notices still interrupt,
// fleet_link.go pushGradingNotifyLevel); with it off the hub derives P1 for a NotifyPush anyway (hub/push_grading.go
// levelFor), so delivery there is unchanged. The notify judgment evaluation reads the model's calls with it too.
func ParseArgs(raw json.RawMessage) (Args, error) {
	var a Args
	if err := json.Unmarshal(raw, &a); err != nil || strings.TrimSpace(a.Title+a.Body) == "" {
		return a, fmt.Errorf("title and body are required")
	}
	switch a.PushLevel {
	case "", assistantwire.LevelP0, assistantwire.LevelP1:
	default:
		return a, fmt.Errorf("push_level must be P0 or P1")
	}
	return a, nil
}
