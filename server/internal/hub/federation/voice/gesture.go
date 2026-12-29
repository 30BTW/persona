package voice

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// Voice may answer, but not act for the owner: a recognizer mishears, and anyone in the room can speak. Approving a
// high-risk card, or sending to other people, needs a pinch or gesture on screen.

// CodeGestureRequired is the 403 a spoken request gets where only a gesture may act.
const CodeGestureRequired = "voice_gesture_required"

// ErrGestureRequired is what that 403 says.
var ErrGestureRequired = errors.New("L2 high-risk actions need a pinch or gesture confirmation on screen; voice input cannot approve or send them")

// Spoken reports whether a request, or its JSON body, says that it was spoken. The mark only takes rights away, so a
// client's word is enough.
func Spoken(r *http.Request, body []byte) bool {
	is := func(s string) bool { return strings.EqualFold(strings.TrimSpace(s), Kind) }
	for _, name := range []string{"X-Persona-Input-Source", "X-Persona-Source", "X-Persona-Input-Mode"} {
		if is(r.Header.Get(name)) {
			return true
		}
	}
	if strings.TrimSpace(r.Header.Get("X-Persona-Voice-Utterance")) != "" || len(HeaderValues(r.Header)) > 0 {
		return true
	}
	q := r.URL.Query()
	for _, name := range []string{"source", "input_source", "input_mode"} {
		if is(q.Get(name)) {
			return true
		}
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil {
		return false
	}
	for _, name := range []string{"source", "input_source", "input_mode", "origin"} {
		var s string
		if json.Unmarshal(fields[name], &s) == nil && is(s) {
			return true
		}
	}
	utterance := string(bytes.TrimSpace(fields["voice_utterance"]))
	return utterance != "" && utterance != "null" && utterance != "false"
}

// NeedsGesture reports whether a spoken answer must be refused. Declining is always allowed. Always and AlwaysAllow
// never are, nor is any other answer to a high-risk card, nor approving a card the hub does not hold.
func NeedsGesture(ix proto.Interaction, pending bool, res proto.Resolution) bool {
	approves := res.Allow != nil && *res.Allow || res.Approve != nil && *res.Approve
	switch {
	case proto.SecretHandoffDeclines(res):
		return false
	case !pending:
		return approves || res.Always || res.AlwaysAllow != nil || res.Mode != "" || res.Action != ""
	case !approves && (res.Allow != nil || res.Approve != nil):
		return false
	}
	return res.Always || res.AlwaysAllow != nil || highRisk(ix)
}

// highRisk: the card is outward, about money, irreversible or in person, or approves a permission, a plan, a screen or
// a secret. A decision class this hub does not know counts as one.
func highRisk(ix proto.Interaction) bool {
	if ix.OutwardWrite || ix.Secret || ix.OwnerProposal || ix.Reversible != nil && !*ix.Reversible {
		return true
	}
	switch ix.DecisionClass {
	case "", proto.DecisionDirection, proto.DecisionOwnerKnows:
	default:
		return true
	}
	switch ix.Kind {
	case proto.IxPermission, proto.IxPlan, proto.IxScreen:
		return true
	}
	switch strings.ToLower(ix.ToolName) {
	case proto.SecretRunTool, proto.SecretHandoffTool, proto.CommandInputTool, "secret_store", "personal_unlock", "auth_relay", "ui_confirm":
		return true
	}
	return false
}
