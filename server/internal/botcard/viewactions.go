package botcard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Feishu Card 2.0 buttons for a persona-view's reply actions.
//
// A wire Action with a non-empty Reply is an owner quick-reply: in the app it sends that text back into the same
// conversation. Feishu cards cannot run the view runtime, so the compiler draws the reply actions as native buttons
// whose callback value is an opaque, bounded reference-shaped envelope (PVactKind). The envelope carries the action
// id and the reply text the button was compiled with (the same server-generated text the view declares); the press
// path decodes and validates it and delivers it as the owner's message. Non-reply actions (open/push/set/...) have no
// safe Feishu mapping in this slice and are omitted rather than faked.

const (
	// PVactKind is the namespaced callback kind. It is also the value of the CardAction discriminator key "a", which
	// botCardAction switches on.
	PVactKind = "pvact"

	pvactKeyKind   = "a"
	pvactKeyView   = "v"
	pvactKeyAction = "id"
	pvactKeyReply  = "r"

	// PVactMaxIDRunes matches wire Action.id's schema maxLength.
	PVactMaxIDRunes = 128
	// PVactMaxViewRunes bounds the stored view/block key or content tag.
	PVactMaxViewRunes = 128
	// PVactMaxReplyRunes matches wire Action.reply's schema maxLength.
	PVactMaxReplyRunes = 2000
	// PVactMaxValueBytes bounds one callback value as JSON, keeping it well inside the card/callback budgets.
	PVactMaxValueBytes = 8192
	// PVactMaxButtons caps the reply buttons one view row carries (phone width and the component budget).
	PVactMaxButtons = 8
	// PVactLabelRunes bounds a button label; Feishu button titles do not wrap.
	PVactLabelRunes = 24
)

// viewActionRef is the decoded pvact callback envelope. View is the stored view/block key when the compiler had it
// (otherwise a stable content tag); Action is the wire action id; Reply is the bounded reply text. The type is
// unexported: botcard is an internal package and the envelope is an implementation detail of the callback contract.
type viewActionRef struct {
	View   string
	Action string
	Reply  string
}

// EncodeViewAction builds the stable callback value map for one reply action. It rejects ids/keys/replies outside the
// wire bounds or carrying control characters, and the serialized envelope must fit PVactMaxValueBytes.
func EncodeViewAction(viewKey, actionID, reply string) (map[string]any, error) {
	viewKey = strings.TrimSpace(viewKey)
	actionID = strings.TrimSpace(actionID)
	if !validPVactToken(viewKey, PVactMaxViewRunes, true) {
		return nil, ErrViewActionInvalid
	}
	if !validPVactToken(actionID, PVactMaxIDRunes, false) {
		return nil, ErrViewActionInvalid
	}
	if !validPVactReply(reply) {
		return nil, ErrViewActionInvalid
	}
	v := map[string]any{
		pvactKeyKind:   PVactKind,
		pvactKeyAction: actionID,
		pvactKeyReply:  reply,
	}
	if viewKey != "" {
		v[pvactKeyView] = viewKey
	}
	raw, err := json.Marshal(v)
	if err != nil || len(raw) > PVactMaxValueBytes {
		return nil, ErrViewActionInvalid
	}
	return v, nil
}

// ErrViewActionInvalid marks a callback envelope that fails the shared bounds/shape checks.
var ErrViewActionInvalid = errors.New("invalid view action callback")

// DecodeViewActionValue validates a raw callback value map. It accepts only the pvact kind with a known action id and
// a bounded reply (or a view reference, which the press path resolves separately).
func DecodeViewActionValue(v map[string]any) (viewActionRef, bool) {
	if v == nil {
		return viewActionRef{}, false
	}
	if anyString(v[pvactKeyKind]) != PVactKind {
		return viewActionRef{}, false
	}
	ref := viewActionRef{
		View:   strings.TrimSpace(anyString(v[pvactKeyView])),
		Action: strings.TrimSpace(anyString(v[pvactKeyAction])),
		Reply:  anyString(v[pvactKeyReply]),
	}
	if !validPVactToken(ref.View, PVactMaxViewRunes, true) || !validPVactToken(ref.Action, PVactMaxIDRunes, false) {
		return viewActionRef{}, false
	}
	// The wired mode carries the reply text. A reference-only envelope (view + action, no reply) is structurally valid
	// for a future stored-view resolution path; this slice's compiler never emits one.
	if ref.Reply == "" {
		return ref, ref.View != "" && ref.Action != ""
	}
	if !validPVactReply(ref.Reply) {
		return viewActionRef{}, false
	}
	return ref, true
}

// DecodeViewActionCard decodes the envelope from a CardAction's callback value map.
func DecodeViewActionCard(a *CardAction) (viewActionRef, bool) {
	if a == nil {
		return viewActionRef{}, false
	}
	return DecodeViewActionValue(a.Action.Value)
}

// validPVactToken checks an id/key: empty allowed only when allowEmpty, bounded rune length, valid UTF-8 and no
// control characters (it is used in logs and idempotency keys).
func validPVactToken(s string, maxRunes int, allowEmpty bool) bool {
	if s == "" {
		return allowEmpty
	}
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > maxRunes {
		return false
	}
	for _, r := range s {
		if r == 0x7f || (r < 0x20 && r != '\n' && r != '\t') {
			return false
		}
	}
	return true
}

// validPVactReply checks the reply text the callback carries: non-empty, wire-bounded, valid UTF-8 and free of
// control characters other than newline/tab.
func validPVactReply(s string) bool {
	if strings.TrimSpace(s) == "" || !utf8.ValidString(s) || utf8.RuneCountInString(s) > PVactMaxReplyRunes {
		return false
	}
	for _, r := range s {
		if r == 0x7f || (r < 0x20 && r != '\n' && r != '\t') {
			return false
		}
	}
	return true
}

// viewActionEntry is one reply action with the label its button should show.
type viewActionEntry struct {
	Label  string
	Action *wire.Action
}

// ClassifyViewAction reports which behavior an action declares: reply, open, push, pop, set or other. The Feishu
// compiler only draws reply actions; the classifier lets callers and tests see the rest are deliberately omitted.
func ClassifyViewAction(a *wire.Action) string {
	if a == nil {
		return "none"
	}
	switch {
	case strings.TrimSpace(a.Reply) != "":
		return "reply"
	case strings.TrimSpace(a.Open) != "":
		return "open"
	case a.Push != nil:
		return "push"
	case a.Pop:
		return "pop"
	case a.Set != nil:
		return "set"
	default:
		return "other"
	}
}

// ViewActionEntries collects the reply actions a root view declares across its sections and items, in document
// order, de-duplicated by action id. It reads the explicit button carriers: a type=button component's action, an
// empty-state button, composer buttons and row actions.
func ViewActionEntries(v *wire.View) []viewActionEntry {
	if v == nil {
		return nil
	}
	var out []viewActionEntry
	seen := map[string]bool{}
	add := func(label string, a *wire.Action) {
		if a == nil || strings.TrimSpace(a.Reply) == "" || strings.TrimSpace(a.ID) == "" {
			return
		}
		id := strings.TrimSpace(a.ID)
		if seen[id] {
			return
		}
		seen[id] = true
		out = append(out, viewActionEntry{Label: label, Action: a})
	}
	for _, sec := range v.Sections {
		for i := range sec.Items {
			e := &sec.Items[i]
			if !staticVisible(e.Visible) {
				continue
			}
			switch {
			case e.Type == wire.ComponentButton && e.Action != nil:
				add(viewButtonLabel(e.Title, e.Label, e.Text), e.Action)
			case e.Button != nil:
				add(e.Button.Title, &e.Button.Action)
			case len(e.Buttons) > 0:
				for k := range e.Buttons {
					b := &e.Buttons[k]
					add(b.Title, &b.Action)
				}
			case len(e.Actions) > 0:
				for k := range e.Actions {
					a := &e.Actions[k]
					add(a.Title, &a.Action)
				}
			}
			// A generic tappable row carrying a reply action with a short title is still a valid owner action. Form
			// controls (field/segmented/...) label with Label and submit values; they are not standalone quick-reply
			// buttons here, so their Label is deliberately not used. Text bodies are content, not a caption.
			if e.Action != nil && e.Type != wire.ComponentButton {
				if label := strings.TrimSpace(e.Title); label != "" {
					add(label, e.Action)
				}
			}
		}
	}
	return out
}

func viewButtonLabel(values ...string) string { return strings.TrimSpace(firstNonEmpty(values...)) }

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// ViewContentTag returns a stable short source tag for a view that has no stored key at compile time (the fence
// path). It is provenance only; delivery uses the carried reply text.
func ViewContentTag(v *wire.View) string {
	if v == nil {
		return ""
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return "fv-" + hex.EncodeToString(sum[:5])
}

// ViewActionButtons compiles the view's reply actions into Card 2.0 callback buttons. viewKey is the stored view/block
// key when known; empty falls back to a stable content tag. Buttons whose envelope cannot fit the bounds are skipped.
func ViewActionButtons(v *wire.View, viewKey string) []Button {
	entries := ViewActionEntries(v)
	if len(entries) == 0 {
		return nil
	}
	if strings.TrimSpace(viewKey) == "" {
		viewKey = ViewContentTag(v)
	}
	bs := make([]Button, 0, min(PVactMaxButtons, len(entries)))
	for _, en := range entries {
		if len(bs) >= PVactMaxButtons {
			break
		}
		val, err := EncodeViewAction(viewKey, en.Action.ID, en.Action.Reply)
		if err != nil {
			continue // reply too long or otherwise outside the callback contract: the prose fallback remains
		}
		label := sanitizeViewActionLabel(en.Label)
		if label == "" {
			label = en.Action.ID
		}
		bs = append(bs, Btn(label, Default, val))
	}
	return bs
}

// sanitizeViewActionLabel turns a model/view label into a safe plain-text button caption: one line, no control
// characters, bounded runes. Button text is plain_text, so markup is not interpreted; this still keeps it tidy.
func sanitizeViewActionLabel(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == 0x7f || (r < 0x20 && r != '\n' && r != '\t') {
			return -1
		}
		return r
	}, s)
	s = oneLine(s)
	return clipRunes(s, PVactLabelRunes)
}

// ViewActionButtonRow returns the button row element (a column_set) for the reply actions, or nil when there are none.
// It trims the row to maxBytes so a card with several long replies never exceeds the single-element budget.
func ViewActionButtonRow(v *wire.View, viewKey string, maxBytes int) map[string]any {
	bs := ViewActionButtons(v, viewKey)
	if len(bs) == 0 {
		return nil
	}
	if maxBytes <= 0 {
		maxBytes = viewFeishuMaxElementBytes
	}
	for n := len(bs); n > 0; n-- {
		row := buttonRow(bs[:n])
		if elementBytes(row) <= maxBytes {
			return row
		}
	}
	return nil
}

// PVactInFlightKey is the short-lived dedup key for one card message's action button: concurrent presses and Feishu
// redeliveries of the same card+button collapse to one delivery while the first is in flight.
func PVactInFlightKey(a *CardAction) string {
	if a == nil {
		return ""
	}
	mid := strings.TrimSpace(a.Context.MessageID)
	aid := strings.TrimSpace(a.Str(pvactKeyAction))
	if mid == "" || aid == "" {
		return ""
	}
	return PVactKind + ":" + mid + ":" + aid
}

// PVactMessageID is the stable owner-message identity for a press: the same card+action+reply maps to the same
// client message id across redeliveries, so the node deduplicates the owner message. A changed reply (e.g. an updated
// card) yields a new identity.
func PVactMessageID(ref viewActionRef, cardMessageID string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(cardMessageID) + "\x00" + ref.Action + "\x00" + ref.Reply))
	return PVactKind + "-" + hex.EncodeToString(sum[:16])
}

// ViewActionTargetFor resolves the Feishu target (machine/session) for a card message, as the lark chat state does.
type ViewActionTargetFor func(root, parent string) assistantwire.ChatTarget

// ViewActionHost is the subset of the lark Host the press delivery needs. The lark module passes its core Host, which
// already implements it; botcard stays free of the module.
type ViewActionHost interface {
	ResolveTarget(ctx context.Context, t assistantwire.ChatTarget) (assistantwire.ChatResolved, error)
	// ViewActionReply injects the reply as the owner's message: replyTo is the real card message the answer threads
	// under; clientID is the stable per-button idempotent identity (run id / client_msg_id).
	ViewActionReply(ctx context.Context, rt assistantwire.ChatResolved, t assistantwire.ChatTarget, replyTo, clientID, text string) error
	Lang(ctx context.Context) i18n.Lang
}

// ViewActionRun returns the toast-action run that delivers a decoded pvact press through the same owner-message path
// a normal inbound Feishu message uses. It returns the toast kind and localized text.
func ViewActionRun(a *CardAction, host ViewActionHost, targetFor ViewActionTargetFor) func(context.Context) (string, string) {
	return func(ctx context.Context) (string, string) {
		l := i18n.ZhHans
		if host != nil {
			l = host.Lang(ctx)
		}
		ref, ok := DecodeViewActionCard(a)
		if !ok || ref.Reply == "" {
			return "info", i18n.T(l, "assistant-feishu_cards.card_expired")
		}
		cardMessageID := strings.TrimSpace(a.Context.MessageID)
		var target assistantwire.ChatTarget
		if targetFor != nil {
			target = targetFor(cardMessageID, "")
		}
		rt, err := host.ResolveTarget(ctx, target)
		if err != nil {
			return "error", i18n.T(l, "assistant-feishu_cards.press_not_sent", i18n.Args{"error": clipViewActionError(err)})
		}
		clientID := PVactMessageID(ref, cardMessageID)
		if err := host.ViewActionReply(ctx, rt, target, cardMessageID, clientID, ref.Reply); err != nil {
			return "error", i18n.T(l, "assistant-feishu_cards.press_not_sent", i18n.Args{"error": clipViewActionError(err)})
		}
		return "success", i18n.T(l, "assistant-feishu_cards.view_action_sent")
	}
}

func clipViewActionError(err error) string {
	if err == nil {
		return ""
	}
	return clipRunes(oneLine(err.Error()), 160)
}
