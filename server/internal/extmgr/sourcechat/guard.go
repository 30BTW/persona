// Package sourcechat implements the same-source /agent duplicate-send guard
// shared by connector callers. It reads the persisted channel runs and anchors
// and the caller's guest/visitor classification without depending on the
// extmgr root package, so the root keeps only a thin adapter.
//
//persona:layer library
package sourcechat

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	ToolSend   = "larkx_send"
	ToolSendDM = "larkx_send_dm"

	// sourceChannel is the channel contribution whose active runs auto-post
	// the turn's final answer back to the source chat.
	sourceChannel = "larkx"

	// RefusalKey is the trilingual model-facing instruction
	// (connector-gate.same_source_reply).
	RefusalKey = "connector-gate.same_source_reply"

	// ChannelsStateKey is the shared "channels.state" setting key.
	ChannelsStateKey = "channels.state"
)

// Store is the subset of the root manager's store the guard reads.
type Store interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
}

// PeerResolver maps a larkx direct-chat id to the peer user id.
type PeerResolver func(ctx context.Context, chatID string) (userID string, found bool, err error)

// channelsState is the subset of the assistant's persisted channels.state the
// guard reads. Runs are the live automatic-reply owners; channel_anchor is
// durable history, consulted only for a guest's fail-closed check and for a
// legacy active run that predates Ext["chat_id"].
type channelsState struct {
	Runs          []channelRun             `json:"runs,omitempty"`
	ChannelAnchor map[string]channelAnchor `json:"channel_anchor,omitempty"`
}

type channelRun struct {
	Channel             string            `json:"channel"`
	ReplyTo             string            `json:"reply_to,omitempty"`
	MachineID           string            `json:"machine_id"`
	SessionID           string            `json:"session_id"`
	Recalled            bool              `json:"recalled,omitempty"`
	ReceiptPending      bool              `json:"receipt_pending,omitempty"`
	Held                bool              `json:"held,omitempty"`
	FollowContinuations bool              `json:"follow_continuations,omitempty"`
	Folded              []channelFolded   `json:"folded,omitempty"`
	Ext                 map[string]string `json:"ext,omitempty"`
}

type channelFolded struct {
	ReplyTo string            `json:"reply_to,omitempty"`
	Ext     map[string]string `json:"ext,omitempty"`
}

type channelAnchor struct {
	Contribution string          `json:"contribution"`
	ReplyTo      string          `json:"reply_to"`
	ChatID       string          `json:"chat_id,omitempty"`
	TopicID      string          `json:"topic_id,omitempty"`
	Private      bool            `json:"private,omitempty"`
	Sequence     int64           `json:"sequence,omitempty"`
	Previous     []channelAnchor `json:"previous,omitempty"`
	Shared       bool            `json:"shared,omitempty"`
}

// target is one active source conversation the turn's final answer is posted to.
type target struct {
	chatID        string
	peerUserID    string
	replyTo       string
	foldedReplyTo []string
	topicIDs      []string
	chatKind      string
	unknown       bool // guest: destination cannot be resolved, so fail closed
}

// Result is the guard decision. Its fields stay unexported: callers read them
// through methods, keeping the library package free of exported records.
type Result struct {
	blocked bool
	text    string
	name    string
	args    json.RawMessage
}

// Blocked reports whether the send must be refused before PrepareCall.
func (r Result) Blocked() bool { return r.blocked }

// Text is the trilingual model-facing refusal.
func (r Result) Text() string { return r.text }

// Name is the effective tool name after fold unwrapping.
func (r Result) Name() string { return r.name }

// Args are the effective arguments after fold unwrapping and reply_to backfill.
func (r Result) Args() json.RawMessage { return r.args }

// Guard decides whether a connector send duplicates the automatic reply.
type Guard struct {
	store       Store
	resolvePeer PeerResolver
}

// NewGuard builds a guard with the given store and optional peer resolver.
func NewGuard(store Store, resolvePeer PeerResolver) Guard {
	return Guard{store: store, resolvePeer: resolvePeer}
}

// Check returns the refusal when blocked and the effective call name/args.
// machine and session identify the calling conversation; a non-empty machine
// strictly scopes active-run matching so a shared session id on another
// computer never blocks or suppresses this one.
func (g Guard) Check(ctx context.Context, machine, session, name string, args json.RawMessage) Result {
	tool, callArgs, folded := NormalizeCall(name, args)
	result := Result{name: name, args: args}
	if tool == "" {
		return result
	}
	if folded {
		result.name, result.args = tool, callArgs
	}
	guest := CallerIsGuest(ctx)
	if guest {
		return g.checkGuest(ctx, machine, session, tool, callArgs, result)
	}
	if session == "" || g.store == nil {
		return result
	}
	var state channelsState
	found, err := g.store.Setting(ctx, ChannelsStateKey, &state)
	if err != nil || !found {
		return result
	}
	targets := g.activeTargets(ctx, state, machine, session)
	if len(targets) == 0 {
		return result
	}
	return decide(ctx, tool, callArgs, targets, false, result)
}

// checkGuest is the strict fail-closed path for guests and visitors: every
// send to an active run or durable anchor destination (latest and previous) is
// refused, including textless media and explicit cross-topic reply_to, and an
// unreadable store refuses every larkx send.
func (g Guard) checkGuest(ctx context.Context, machine, session, tool string, callArgs json.RawMessage, result Result) Result {
	if g.store == nil || session == "" {
		return refuse(ctx, result)
	}
	var state channelsState
	found, err := g.store.Setting(ctx, ChannelsStateKey, &state)
	if err != nil {
		return refuse(ctx, result)
	}
	if !found {
		return result
	}
	targets, failClosed := g.guestTargets(ctx, state, machine, session)
	chatID, userID := TargetOf(callArgs)
	if failClosed || guestBlocks(tool, chatID, userID, targets) {
		return refuse(ctx, result)
	}
	return result
}

func refuse(ctx context.Context, result Result) Result {
	result.blocked = true
	result.text = i18n.T(i18n.From(ctx), RefusalKey)
	return result
}

// decide applies the non-guest text/media and group cross-topic rules over
// every matching active target.
func decide(ctx context.Context, tool string, callArgs json.RawMessage, targets []target, guest bool, result Result) Result {
	chatID, userID := TargetOf(callArgs)
	replyTo := ReplyToOf(callArgs)
	mediaOnly := MediaOnly(callArgs)
	var backfill string
	matched := false
	for _, src := range targets {
		if !src.matches(tool, chatID, userID) {
			continue
		}
		matched = true
		if guest {
			return refuse(ctx, result)
		}
		if mediaOnly {
			if backfill == "" && src.replyTo != "" {
				backfill = src.replyTo
			}
			continue
		}
		if src.blocksText(replyTo) {
			return refuse(ctx, result)
		}
	}
	if matched && mediaOnly && tool == ToolSend && backfill != "" {
		if updated, changed := withReplyTo(callArgs, backfill); changed {
			result.args = updated
		}
	}
	return result
}

// CallerIsGuest reports the assistant-attached guest/visitor classification.
func CallerIsGuest(ctx context.Context) bool {
	if _, guest, marked := connector.ToolCallScopeOf(ctx); marked && guest {
		return true
	}
	return requestrole.Visitor(ctx) != ""
}

// MediaOnly reports a send with no non-blank text and at least one media path.
func MediaOnly(args json.RawMessage) bool {
	var in struct {
		Text  string `json:"text"`
		Image string `json:"image"`
		File  string `json:"file"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return false
	}
	if strings.TrimSpace(in.Text) != "" {
		return false
	}
	return strings.TrimSpace(in.Image) != "" || strings.TrimSpace(in.File) != ""
}

// withReplyTo fills reply_to when omitted; explicit values win.
func withReplyTo(args json.RawMessage, replyTo string) (json.RawMessage, bool) {
	if strings.TrimSpace(replyTo) == "" {
		return args, false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(args, &fields); err != nil || fields == nil {
		return args, false
	}
	if raw, ok := fields["reply_to"]; ok {
		var existing string
		if json.Unmarshal(raw, &existing) == nil && strings.TrimSpace(existing) != "" {
			return args, false
		}
	}
	fields["reply_to"], _ = json.Marshal(replyTo)
	updated, err := json.Marshal(fields)
	if err != nil {
		return args, false
	}
	return updated, true
}

// NormalizeCall recognizes the send tools in every runtime wire form.
func NormalizeCall(name string, args json.RawMessage) (tool string, inner json.RawMessage, folded bool) {
	if innerName, innerArgs, ok := compat.FoldInnerCall(name, args); ok {
		name, args = innerName, innerArgs
		folded = true
	}
	name = normalizeToolName(name)
	switch name {
	case ToolSend, ToolSendDM:
		return name, args, folded
	default:
		return "", nil, folded
	}
}

func normalizeToolName(name string) string {
	name = strings.TrimSpace(name)
	if rest, ok := strings.CutPrefix(name, "mcp__"); ok {
		if i := strings.LastIndex(rest, "__"); i > 0 {
			name = rest[i+2:]
		}
	}
	for _, prefix := range []string{"mcp_larkx_", "mcp__larkx__"} {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			return rest
		}
	}
	return name
}

// TargetOf extracts the destination chat or user id.
func TargetOf(args json.RawMessage) (chatID, userID string) {
	var in struct {
		Chat   string `json:"chat"`
		ChatID string `json:"chat_id"`
		User   string `json:"user"`
		UserID string `json:"user_id"`
	}
	_ = json.Unmarshal(args, &in)
	chatID = firstNonEmpty(in.Chat, in.ChatID)
	userID = firstNonEmpty(in.User, in.UserID)
	return chatID, userID
}

// ReplyToOf extracts the explicit topic/message reply target.
func ReplyToOf(args json.RawMessage) string {
	var in struct {
		ReplyTo string `json:"reply_to"`
	}
	_ = json.Unmarshal(args, &in)
	return strings.TrimSpace(in.ReplyTo)
}

// Blocks reports whether a call targets the source conversation, ignoring the
// group cross-topic reply_to exception (which Check applies for non-guests).
func Blocks(tool, chatID, userID string, src target) bool {
	return src.matches(tool, chatID, userID)
}

func (t target) matches(tool, chatID, userID string) bool {
	switch tool {
	case ToolSend:
		return t.chatID != "" && chatID == t.chatID
	case ToolSendDM:
		// A group/topic run's destination is the group chat, never the person's
		// direct chat, so larkx_send_dm only matches a direct or unknown-kind target.
		return t.isDirect() && t.peerUserID != "" && userID != "" && userID == t.peerUserID
	default:
		return false
	}
}

func (t target) isDirect() bool {
	kind := strings.ToLower(strings.TrimSpace(t.chatKind))
	return kind != "group" && kind != "topic"
}

func (t target) blocksText(replyTo string) bool {
	if t.isDirect() {
		return true
	}
	if replyTo == "" {
		return true
	}
	if t.replyTo != "" && replyTo == strings.TrimSpace(t.replyTo) {
		return true
	}
	if slices.Contains(t.foldedReplyTo, replyTo) || slices.Contains(t.topicIDs, replyTo) {
		return true
	}
	return false
}

func guestBlocks(tool, chatID, userID string, targets []target) bool {
	for _, src := range targets {
		if src.unknown {
			return true
		}
		switch tool {
		case ToolSend:
			if src.chatID != "" && chatID == src.chatID {
				return true
			}
		case ToolSendDM:
			if src.peerUserID != "" && userID != "" && userID == src.peerUserID {
				return true
			}
			if src.isDirect() && src.peerUserID == "" {
				return true // fail closed: the peer cannot be proven different
			}
		default:
			return true
		}
	}
	return false
}

// activeTargets derives the non-guest auto-reply destinations from the live
// runs only. Durable channel_anchor history is never a target on its own; it
// is consulted solely to resolve a legacy run's missing Ext["chat_id"] for
// that exact run's ReplyTo.
func (g Guard) activeTargets(ctx context.Context, state channelsState, machine, session string) []target {
	var out []target
	for _, r := range state.Runs {
		if r.Channel != sourceChannel || r.Recalled || r.ReceiptPending {
			continue
		}
		if r.SessionID != session || machine != "" && r.MachineID != machine {
			continue
		}
		chatID := strings.TrimSpace(r.Ext["chat_id"])
		t := target{
			chatID:        chatID,
			replyTo:       strings.TrimSpace(r.ReplyTo),
			foldedReplyTo: foldedReplyTo(r),
			topicIDs:      runTopicIDs(r),
			chatKind:      runChatKind(r),
		}
		if chatID == "" {
			if anchor, ok := legacyAnchorForRun(state.ChannelAnchor, r); ok {
				t.chatID = strings.TrimSpace(anchor.ChatID)
				if topic := strings.TrimSpace(anchor.TopicID); topic != "" {
					t.topicIDs = appendUnique(t.topicIDs, topic)
				}
			}
		}
		if t.chatID == "" {
			continue
		}
		t.peerUserID, _ = g.resolvePeerUser(ctx, t.chatID)
		out = append(out, t)
	}
	return out
}

// guestTargets collects every larkx destination the conversation ever had: all
// matching runs regardless of lifecycle state and every durable anchor
// (latest and previous). Unknown destinations set failClosed.
func (g Guard) guestTargets(ctx context.Context, state channelsState, machine, session string) ([]target, bool) {
	var out []target
	failClosed := false
	for _, r := range state.Runs {
		if r.Channel != sourceChannel {
			continue
		}
		if r.SessionID != session || machine != "" && r.MachineID != machine {
			continue
		}
		chatID := strings.TrimSpace(r.Ext["chat_id"])
		t := target{
			chatID:        chatID,
			replyTo:       strings.TrimSpace(r.ReplyTo),
			foldedReplyTo: foldedReplyTo(r),
			topicIDs:      runTopicIDs(r),
			chatKind:      runChatKind(r),
		}
		if chatID == "" {
			if anchor, ok := legacyAnchorForRun(state.ChannelAnchor, r); ok {
				t.chatID = strings.TrimSpace(anchor.ChatID)
			}
		}
		if t.chatID == "" {
			t.unknown = true
			failClosed = true
		} else if peer, err := g.resolvePeerUser(ctx, t.chatID); err != nil {
			failClosed = true
		} else {
			t.peerUserID = peer
		}
		out = append(out, t)
	}
	for _, anchor := range anchorsFor(state.ChannelAnchor, machine, session) {
		if anchor.Contribution != sourceChannel {
			continue
		}
		t := target{
			chatID:   strings.TrimSpace(anchor.ChatID),
			replyTo:  strings.TrimSpace(anchor.ReplyTo),
			topicIDs: nonEmpty(anchor.TopicID),
			chatKind: "direct", // anchors carry no kind; fail safe as direct
		}
		if t.chatID == "" {
			t.unknown = true
			failClosed = true
		} else if peer, err := g.resolvePeerUser(ctx, t.chatID); err != nil {
			failClosed = true
		} else {
			t.peerUserID = peer
		}
		out = append(out, t)
	}
	return out, failClosed
}

func (g Guard) resolvePeerUser(ctx context.Context, chatID string) (string, error) {
	if g.resolvePeer == nil || chatID == "" {
		return "", nil
	}
	peer, found, err := g.resolvePeer(ctx, chatID)
	if err != nil {
		return "", err
	}
	if !found {
		return "", nil
	}
	return strings.TrimSpace(peer), nil
}

func legacyAnchorForRun(anchors map[string]channelAnchor, r channelRun) (channelAnchor, bool) {
	replyTo := strings.TrimSpace(r.ReplyTo)
	if replyTo == "" {
		return channelAnchor{}, false
	}
	for _, a := range anchorsFor(anchors, r.MachineID, r.SessionID) {
		if a.Contribution != sourceChannel || strings.TrimSpace(a.ReplyTo) != replyTo || strings.TrimSpace(a.ChatID) == "" {
			continue
		}
		return a, true
	}
	return channelAnchor{}, false
}

func foldedReplyTo(r channelRun) []string {
	var out []string
	for _, f := range r.Folded {
		if v := strings.TrimSpace(f.ReplyTo); v != "" {
			out = appendUnique(out, v)
		}
	}
	return out
}

func runTopicIDs(r channelRun) []string {
	var out []string
	if v := strings.TrimSpace(r.Ext["topic_id"]); v != "" {
		out = appendUnique(out, v)
	}
	for _, f := range r.Folded {
		if v := strings.TrimSpace(f.Ext["topic_id"]); v != "" {
			out = appendUnique(out, v)
		}
	}
	return out
}

func runChatKind(r channelRun) string {
	return strings.TrimSpace(r.Ext["chat_kind"])
}

func nonEmpty(v string) []string {
	if v = strings.TrimSpace(v); v != "" {
		return []string{v}
	}
	return nil
}

func appendUnique(list []string, v string) []string {
	if v == "" || slices.Contains(list, v) {
		return list
	}
	return append(list, v)
}

// anchorsFor returns the latest anchor and its previous anchors for the
// conversation key. Keys are URL-escaped like channelroute.anchorKey, with a
// raw-key fallback for older persisted state.
func anchorsFor(anchors map[string]channelAnchor, machine, session string) []channelAnchor {
	latest, ok := lookupAnchor(anchors, machine, session)
	if !ok {
		return nil
	}
	out := make([]channelAnchor, 0, 1+len(latest.Previous))
	out = append(out, latest)
	out = append(out, latest.Previous...)
	return out
}

func lookupAnchor(anchors map[string]channelAnchor, machine, session string) (channelAnchor, bool) {
	if len(anchors) == 0 || machine == "" || session == "" {
		return channelAnchor{}, false
	}
	if a, ok := anchors[anchorKey(machine, session)]; ok {
		return a, true
	}
	if raw := machine + "/" + session; raw != anchorKey(machine, session) {
		if a, ok := anchors[raw]; ok {
			return a, true
		}
	}
	for key, a := range anchors {
		if km, ks, ok := splitAnchorKey(key); ok && km == machine && ks == session {
			return a, true
		}
	}
	return channelAnchor{}, false
}

func anchorKey(machine, session string) string {
	return url.PathEscape(machine) + "/" + url.PathEscape(session)
}

func splitAnchorKey(key string) (machine, session string, ok bool) {
	machine, session, ok = strings.Cut(key, "/")
	if !ok {
		return "", "", false
	}
	if decoded, err := url.PathUnescape(machine); err == nil {
		machine = decoded
	}
	if decoded, err := url.PathUnescape(session); err == nil {
		session = decoded
	}
	return machine, session, true
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
