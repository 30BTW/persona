package node

import (
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/node/larkgateport"
)

// Command-family grants generalize the exact-route "Always allow" key to the binary plus its top-level
// domain reported by the gate. They are stored globally by the manager and reused across
// conversations. The outward-message boundary is absolute: a call that sends, replies to, forwards, comments
// or mails never names a family key, and a card mixing such a call with family-allowed calls names no family
// at all, so a granted family can never auto-approve a compound command that hides an outward message.

// larkDecodeBoundaryRoute best-effort percent-decodes a route for the outbound hard boundary only. It decodes up
// to a few layers to see through double encoding (`%256d`), but never cleans dot segments: ambiguous traversal
// routes are rejected earlier by parseGateCall and flagged via gateRawRouteSuspectsOutbound. On a decode error it
// returns the original spelling.
func larkDecodeBoundaryRoute(p string) string {
	out := p
	for range 3 {
		decoded, err := url.PathUnescape(out)
		if err != nil || decoded == out {
			break
		}
		out = decoded
	}
	return out
}

// larkStripRouteQuery drops a literal query string or fragment before outbound matching. Real parsed routes do
// not carry one (Cobra args and the api escape hatch split it first), but a suffix such as `?x=1` must not defeat
// an end-anchored action regex or turn the terminal noun into `comment?x=1`. Identity/grant keys keep the raw
// route; this normalization is only for the boolean outbound boundary.
func larkStripRouteQuery(p string) string {
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		return p[:i]
	}
	return p
}

// larkRouteIsOutbound runs the maintained taxonomy, the module's broad IM net and its complete emit net (comments,
// replies, reactions, mail and share-to-chat across every domain) over one route spelling, case-sensitively and then
// case-insensitively to catch case-obfuscated suffixes (`%4d` -> "Messages").
func larkRouteIsOutbound(method, p string) bool {
	p = larkStripRouteQuery(p)
	if _, boundary := classifyGateAction(method, p); boundary == larkgateport.BoundaryOutbound {
		return true
	}
	if r := larkGateRules(); r != nil {
		if r.IsMessageSend(method, p) || r.IsOutboundEmit(method, p) {
			return true
		}
	}
	if lower := strings.ToLower(p); lower != p {
		if _, boundary := classifyGateAction(method, lower); boundary == larkgateport.BoundaryOutbound {
			return true
		}
		if r := larkGateRules(); r != nil {
			if r.IsMessageSend(method, lower) || r.IsOutboundEmit(method, lower) {
				return true
			}
		}
	}
	return false
}

// larkCallOutboundMessage reports whether c emits an outward message, comment or email. It combines the
// maintained action taxonomy (which also classifies generic proto.CommandGate calls and keeps working when
// the lark module is excluded) with the module's broad send/reply/forward suffix net for renamed or unknown
// send-like shortcuts. Route-only matching means a send cannot hide inside a flag, --data body or parameter.
// The raw route is tried first (rule/grant identity stays raw elsewhere); a percent-decoded spelling is then
// tried so an encoded send suffix (`%6dessages`) cannot evade the boundary, and case-insensitive matching catches
// `%4d` -> "Messages".
func larkCallOutboundMessage(c larkCall) bool {
	if larkRouteIsOutbound(c.Method, c.Path) {
		return true
	}
	if decoded := larkDecodeBoundaryRoute(c.Path); decoded != c.Path && larkRouteIsOutbound(c.Method, decoded) {
		return true
	}
	return false
}

// larkCallBotExempt reports the single documented actor exemption: an exact im +messages-send/+messages-reply
// shortcut whose last --as value is bot. Raw API calls, mail and comments cannot claim it.
func larkCallBotExempt(c larkCall) bool {
	if !c.CLI || c.Method != "CLI" {
		return false
	}
	r := larkGateRules()
	return r != nil && r.CLIBotOutbound(c.Path, c.Args)
}

// larkCallFamilyKey returns the grantable family key for one parsed lark-cli call, or "" when the call is
// outside the family scheme or is an outward message action (which must stay per-call confirmed).
func larkCallFamilyKey(c larkCall) string {
	if !c.CLI || larkCallOutboundMessage(c) {
		return ""
	}
	r := larkGateRules()
	if r == nil {
		return ""
	}
	family := r.CommandFamily(c.Method, c.Path)
	if family == "" || strings.HasSuffix(family, ":unknown") {
		return ""
	}
	return family
}

// larkCallUserMessageSend is an outward message action acting as the owner (the default actor), not the
// documented "--as bot" shortcut the gate already exempts from confirmation.
func larkCallUserMessageSend(c larkCall) bool {
	return larkCallOutboundMessage(c) && !larkCallBotExempt(c)
}

// larkCallsHaveMessageSend reports whether any parsed call is an outward message action of any actor.
func larkCallsHaveMessageSend(calls []larkCall) bool {
	return slices.ContainsFunc(calls, larkCallOutboundMessage)
}

// larkCallsHaveUserMessageSend reports whether any parsed call is an owner-identity outward message action.
func larkCallsHaveUserMessageSend(calls []larkCall) bool {
	return slices.ContainsFunc(calls, larkCallUserMessageSend)
}

// larkFamilyKeys builds the deduplicated, ordered family keys a card may name. It returns nil when the
// command is not statically bound (dynamic/unparsed/unsure), when it contains any outward message action,
// or when none of its calls is family-grantable.
func larkFamilyKeys(calls []larkCall, static bool) []string {
	if !static || larkCallsHaveMessageSend(calls) {
		return nil
	}
	var keys []string
	for _, c := range calls {
		k := larkCallFamilyKey(c)
		if k != "" && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	return keys
}
