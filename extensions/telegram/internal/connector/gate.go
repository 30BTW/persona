package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"reflect"
	"strings"
	"unicode"

	"github.com/nwverse/persona-extensions/extensions/telegram/internal/proto"
)

// Decisions of the write gate.
const (
	Allow   = "allow"   // run it
	Confirm = "confirm" // the user allows it on the phone first (the default)
	Deny    = "deny"    // refuse, and tell the model why
)

// Rule is one rule of the write gate (hub.json connector_gate): an action of a connector — both path.Match
// patterns, "*" for any — whose arguments' top-level fields equal Match when it is set (a string value is a pattern
// too) gets Decision. The first matching rule decides; when none matches, the user confirms.
type Rule struct {
	Connector string         `json:"connector"`
	Action    string         `json:"action"`
	Match     map[string]any `json:"match,omitempty"`
	Decision  string         `json:"decision"`
}

// Lark is the connector id whose rules are the assistant's Feishu writes (larkintegration's ol, lark-cli). Those run on
// the assistant's machine, where node/larkgate.go reads the command: they are not the Registry's actions, so a rule
// of connector "lark" goes there instead (LarkRules) and its action is "<METHOD> <path>" in lark_gate's terms —
// "POST /conversations/*/messages", "CLI /im/+messages-send", "*" for any call.
const Lark = "lark"

// ValidateRules reports a rule the gate could not use, so a typo in hub.json stops the start instead of quietly
// asking (or worse, quietly allowing) something else.
func ValidateRules(rules []Rule) error {
	for i, r := range rules {
		switch r.Decision {
		case Allow, Confirm, Deny:
		default:
			return fmt.Errorf("connector_gate[%d]: decision %q is not allow, confirm or deny", i, r.Decision)
		}
		for _, p := range []string{r.Connector, r.Action} {
			if _, err := path.Match(p, ""); err != nil || p == "" {
				return fmt.Errorf("connector_gate[%d]: bad pattern %q", i, p)
			}
		}
		if r.Connector == Lark {
			if _, ok := larkRule(r); !ok {
				return fmt.Errorf("connector_gate[%d]: a lark action is \"<METHOD> <path>\" or \"*\", not %q", i, r.Action)
			}
		}
	}
	return nil
}

// LarkRules are the rules the assistant's Feishu gate gets (proto.AssistantLark.Rules): connector_gate's rules of
// connector "lark" first, then hub.json's older lark_gate ones, which keep working as they are; the node puts its
// built-in rules after them.
func LarkRules(rules []Rule, larkGate []proto.LarkRule) []proto.LarkRule {
	var out []proto.LarkRule
	for _, r := range rules {
		if r.Connector != Lark {
			continue
		}
		if lr, ok := larkRule(r); ok {
			out = append(out, lr)
		}
	}
	return append(out, larkGate...)
}

// GateRules are connector_gate's rules of connector id written as HTTP calls ("<METHOD> <path>" or "*"), for a
// plugin's command gate whose calls go to that connector's service (the host's assistant command-gate contract): the user's say first.
func GateRules(rules []Rule, id string) []proto.LarkRule {
	var out []proto.LarkRule
	for _, r := range rules {
		if r.Connector != id {
			continue
		}
		if lr, ok := larkRule(r); ok {
			out = append(out, lr)
		}
	}
	return out
}

// larkRule is r in lark_gate's terms: the action's method and path, Match as the body's fields.
func larkRule(r Rule) (proto.LarkRule, bool) {
	lr := proto.LarkRule{Method: "*", Path: "**", Body: r.Match, Action: r.Decision}
	if r.Action == "*" {
		return lr, true
	}
	method, p, ok := strings.Cut(strings.TrimSpace(r.Action), " ")
	p = strings.TrimSpace(p)
	if !ok || method == "" || !strings.HasPrefix(p, "/") {
		return lr, false
	}
	lr.Method, lr.Path = strings.ToUpper(method), p
	return lr, true
}

const maxGateJSONDepth = 128

// canonicalFoldKey maps each rune to the smallest code point in its
// unicode.SimpleFold equivalence orbit so any two keys that encoding/json
// considers equivalent (ASCII case, U+017F, U+212A, etc.) fold identically.
func canonicalFoldKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		minR := r
		for cur := unicode.SimpleFold(r); cur != r; cur = unicode.SimpleFold(cur) {
			if cur < minR {
				minR = cur
			}
		}
		b.WriteRune(minR)
	}
	return b.String()
}

// validGateArgs reports whether trimmed is a single JSON object with no
// duplicate or case/Unicode-SimpleFold colliding keys at the top level or in
// any nested object, and no trailing tokens.
func validGateArgs(trimmed []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return false
	}
	if !validGateObject(dec, 0) {
		return false
	}
	_, err = dec.Token()
	return err == io.EOF
}

func validGateObject(dec *json.Decoder, depth int) bool {
	if depth > maxGateJSONDepth {
		return false
	}
	seen := make(map[string]struct{})
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return false
		}
		key, ok := keyTok.(string)
		if !ok {
			return false
		}
		folded := canonicalFoldKey(key)
		if _, dup := seen[folded]; dup {
			return false
		}
		seen[folded] = struct{}{}
		valTok, err := dec.Token()
		if err != nil || !validGateValue(dec, valTok, depth+1) {
			return false
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return false
	}
	endDelim, ok := endTok.(json.Delim)
	return ok && endDelim == '}'
}

func validGateValue(dec *json.Decoder, tok json.Token, depth int) bool {
	if depth > maxGateJSONDepth {
		return false
	}
	if delim, ok := tok.(json.Delim); ok {
		switch delim {
		case '{':
			return validGateObject(dec, depth)
		case '[':
			for dec.More() {
				elemTok, err := dec.Token()
				if err != nil || !validGateValue(dec, elemTok, depth+1) {
					return false
				}
			}
			endTok, err := dec.Token()
			if err != nil {
				return false
			}
			endDelim, ok := endTok.(json.Delim)
			return ok && endDelim == ']'
		default:
			return false
		}
	}
	return true
}

// Decide is what the gate says about the action name of connector id (whose manifest is m) with args: the first
// matching rule's decision, Confirm when none matches. An action the manifest lists in ConfirmAlways is never
// Allow: a rule that allows it (a "*" one, say) still has the user confirm on the phone. Deny stays Deny.
func Decide(rules []Rule, m Manifest, id, name string, args json.RawMessage) string {
	var fields map[string]any
	validArgs := true
	if trimmed := bytes.TrimSpace(args); len(trimmed) > 0 {
		if !validGateArgs(trimmed) || json.Unmarshal(trimmed, &fields) != nil {
			validArgs = false
		}
	}
	for _, r := range rules {
		if !matches(r.Connector, id) || !matches(r.Action, name) {
			continue
		}
		if !validArgs {
			// Malformed, non-object, or duplicate-key arguments cannot be trusted
			// against field matchers: unconditional Deny still denies, never Allow.
			if len(r.Match) == 0 && r.Decision == Deny {
				return Deny
			}
			continue
		}
		if matchFields(r.Match, fields) {
			if r.Decision == Allow && m.AlwaysConfirms(name) {
				return Confirm
			}
			return r.Decision
		}
	}
	return Confirm
}

// cardMost is the most of Describe's words the card shows (a program's could be any length): more than a Telegram
// message or a long comment, and the card says when it was cut.
const cardMost = 16000

func isBiDiControl(r rune) bool {
	return r == 0x061C || r == 0x200E || r == 0x200F ||
		(r >= 0x202A && r <= 0x202E) ||
		(r >= 0x2066 && r <= 0x2069)
}

func sanitizeMultiline(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r == '\u2028' || r == '\u2029':
			b.WriteByte('\n')
		case isBiDiControl(r) || r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			// Strip BiDi overrides and C0/C1 control characters.
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func sanitizeInline(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	space := false
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\t' || r == '\u0085' || r == '\u2028' || r == '\u2029':
			if !space && b.Len() > 0 {
				b.WriteByte(' ')
				space = true
			}
		case isBiDiControl(r) || r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			// Strip BiDi overrides and C0/C1 control characters.
		default:
			b.WriteRune(r)
			space = false
		}
	}
	return strings.TrimSpace(b.String())
}

// card is Describe's words as the card shows them: at most cardMost runes, saying how much was left out.
func card(summary string) string {
	summary = sanitizeMultiline(summary)
	r := []rune(summary)
	if len(r) <= cardMost {
		return summary
	}
	return string(r[:cardMost]) + fmt.Sprintf("\n\n（后面还有 %d 字，卡片只显示前 %d 字）", len(r)-cardMost, cardMost)
}

// gate lets the action name of c through or answers instead of it: Deny refuses, Confirm asks the user with the
// card's words (Describe, and who will see it) and refuses unless they allow it, Allow says nothing. A nil result
// means run it, with the very args the card was made from.
func gate(ctx context.Context, rules []Rule, c Connector, a Actions, name string, args json.RawMessage, ask Ask) *proto.ToolResult {
	switch Decide(rules, c.Manifest(), c.ID(), name, args) {
	case Deny:
		res := proto.TextResult("The hub's rules (connector_gate) do not allow "+name+".", true)
		return &res
	case Confirm:
		act, summary, err := a.Describe(ctx, name, args)
		if err != nil {
			res := proto.TextResult(err.Error(), true)
			return &res
		}
		summary = card(summary)
		if visible := sanitizeInline(act.Visible); visible != "" {
			summary += "\n\n谁会看到：" + visible
		}
		if ask == nil || !ask(ctx, summary, args) {
			res := proto.TextResult("The user declined "+name+".", true)
			return &res
		}
	}
	return nil
}

func matches(pattern, s string) bool {
	ok, err := path.Match(pattern, s)
	return err == nil && ok
}

func matchFields(want, got map[string]any) bool {
	for k, w := range want {
		g, ok := got[k]
		if !ok {
			return false
		}
		if ws, isStr := w.(string); isStr {
			if gs, ok := g.(string); !ok || !matches(ws, gs) {
				return false
			}
		} else if !reflect.DeepEqual(w, g) {
			return false
		}
	}
	return true
}
