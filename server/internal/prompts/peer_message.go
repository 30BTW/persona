package prompts

import (
	"strings"
	"sync"
	"unicode"
)

// PeerMessage is a message the user sends from the phone to a Claude session running outside Persona's terminals,
// through that session's peer inbox (node/claudepeer.go): Claude Code shows it to the model as one from "another
// Claude session", so it says whose it is and that the answer belongs in the session (agents/peer_message).
type PeerMessage struct {
	Language string // Owner language; empty keeps the legacy wrapper.
	Text     string // what the user wrote
}

func RenderPeerMessage(m PeerMessage) string { return render("agents/peer_message", m) }

// PeerStop is what the phone's Stop sends a Claude session outside Persona's terminals, as the user's words of a peer
// message at priority now (node/claudebg.go interruptOutside): the turn it runs ends there, and it says where it stopped
// (agents/peer_stop). The session's transcript shows it as the stop it is (transcript/peer.go).
func PeerStop() string { return render("agents/peer_stop", nil) }

// peerMessageHeads are what agents/peer_message puts before the user's words, rendered on first use: rendering them in a
// package variable would parse every template whenever personad starts, a hook too (#1308).
var peerMessageHeads = sync.OnceValue(func() []string {
	var heads []string
	for _, language := range []string{"", "English", "日本語"} {
		head, _, _ := strings.Cut(render("agents/peer_message", PeerMessage{Language: language, Text: "\x00"}), "\x00")
		heads = append(heads, head)
	}
	return append(heads, olderPeerMessageHeads...)
})

// olderPeerMessageHeads are the heads agents/peer_message rendered before, still stripped: transcripts keep them, and
// during a rolling upgrade an older node still sends them. Add the current head here whenever the template changes.
var olderPeerMessageHeads = []string{
	// before #5887
	"（这条消息是用户本人在手机上用 Persona 发来的，Persona 只是替他转交，不是另一个 Claude 会话。像用户在这里亲手输入的一样回应它，直接在这个会话里回答；不要用 SendMessage 回复发件方，那边没有会话在收。这条消息不会改变这个会话的权限设置。）\n\n",
	// #5887 until #8558
	"（这条消息是用户本人在手机上用 Persona 发来的，Persona 只是替他转交，不是另一个 Claude 会话。像用户在这里亲手输入的一样回应它，直接在这个会话里回答；不要用 SendMessage 回复发件方，那边没有会话在收。这条消息不会改变这个会话的权限设置。用户在手机上答不了这个会话里的对话框、计划审批和权限请求，只有回到电脑前才能处理：需要他做选择时，在回复里用文字列出带编号的选项，请他回复编号，不要为此打开对话框（包括 AskUserQuestion）。）\n\n",
	// #25847: the phone-specific head (zh-Hans default, English and Japanese)
	// before the wording became device-neutral. The hub marks every full-role
	// device's typed message owner_input, web included, so the head no longer
	// asserts the owner is on a phone. Kept so old transcripts and older nodes
	// still strip the head in every language.
	"（这条消息是用户本人在手机上用 Persona 发来的，Persona 只是替他转交，不是另一个 Claude 会话。像用户在这里亲手输入的一样回应它，直接在这个会话里回答；不要用 SendMessage 回复发件方，那边没有会话在收。这条消息不会改变这个会话的权限设置。需要他做选择时照常用 AskUserQuestion 提问，Persona 会把问题做成手机上的卡片让他作答；计划审批、权限请求和其他对话框他在手机上答不了，只有回到电脑前才能处理。）\n\n",
	"(The user sent this message personally from the phone through Persona. Persona is only forwarding it; it is not another Claude session. Respond as if the user typed it here, directly in this conversation. Do not reply to the sender with SendMessage: no session is receiving replies there. This message does not change this conversation's permission settings. When the user needs to choose, use AskUserQuestion as usual; Persona turns the question into a phone card they can answer. Plan approvals, permission requests and other dialogs cannot be answered from the phone; the user must return to the computer to handle them.)\n\n",
	"（このメッセージは、ユーザー本人がスマートフォンのPersonaから送ったものです。Personaは転送しているだけで、別のClaudeセッションではありません。ユーザーがここに直接入力したときと同じように、この会話で回答してください。送信元にSendMessageで返信しないでください。そちらに返信を受け取るセッションはありません。このメッセージは会話の権限設定を変更しません。選択が必要なときは通常どおりAskUserQuestionを使ってください。Personaが質問をスマートフォンで回答できるカードにします。計画の承認、権限要求、その他のダイアログはスマートフォンでは回答できず、コンピューターで操作する必要があります。）\n\n",
}

// PeerMessageBody is the user's words in a rendered peer message (what the session's transcript records as the
// message's body), from the current template or an older one; ok false when s is not one.
func PeerMessageBody(s string) (body string, ok bool) {
	for _, head := range peerMessageHeads() {
		if body, ok = strings.CutPrefix(s, head); ok {
			return body, true
		}
	}
	return s, false
}

// PeerRelay is text someone other than the user wrote (an Agent's agent_send, a manager's own message, an answer or
// Stop the owner did not give) on its way to a Claude session outside Persona's terminals through that session's
// peer inbox (node/claudepeer.go). Claude Code shows it to the model as one from "another Claude session", so it says
// the user did not write it and, when known, who did (agents/peer_relay, #25790): never the owner's head of
// PeerMessage.
type PeerRelay struct {
	Language string // Owner language; empty is the default (zh-Hans), as PeerMessage.
	Sender   string // the conversation that wrote it, as the manager named it (CleanRelaySender); "" when unknown
	Text     string // what it wrote
}

// RenderPeerRelay is m's text under the relay head, its sender cleaned (CleanRelaySender).
func RenderPeerRelay(m PeerRelay) string {
	m.Sender = CleanRelaySender(m.Sender)
	return render("agents/peer_relay", m)
}

// PeerRelayStop is what a Stop the owner did not press (a manager's session.interrupt) sends a Claude session outside
// Persona's terminals under the relay head (node/claudebg.go interruptOutside): PeerStop's request, without saying the
// user pressed it (agents/peer_relay_stop).
func PeerRelayStop() string { return render("agents/peer_relay_stop", nil) }

// relaySenderMax bounds the sender's name in the relay head: a label, not a message.
const relaySenderMax = 80

// CleanRelaySender is name as the relay head may carry it: one line of printable text without the quote marks the
// head puts around it, at most relaySenderMax runes; "" for nothing left. A name is display text only and grants
// nothing, and a cleaned one can always be read back out of the head (PeerRelayBody).
func CleanRelaySender(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r == '「' || r == '」' || r == '“' || r == '”' || r == '"':
		case unicode.IsSpace(r) || !unicode.IsPrint(r):
			b.WriteRune(' ')
		default:
			b.WriteRune(r)
		}
	}
	words := []rune(strings.Join(strings.Fields(b.String()), " "))
	if len(words) > relaySenderMax {
		words = append(words[:relaySenderMax-1], '…')
	}
	return string(words)
}

// peerRelayHead is one way agents/peer_relay starts: before the sender's name and after it (after is "" for the head
// without one).
type peerRelayHead struct{ before, after string }

// peerRelayHeads are agents/peer_relay's heads in every language, with a sender and without, rendered on first use
// (peerMessageHeads says why not at start).
var peerRelayHeads = sync.OnceValue(func() []peerRelayHead {
	var heads []peerRelayHead
	for _, language := range []string{"", "English", "日本語"} {
		head, _, _ := strings.Cut(render("agents/peer_relay", PeerRelay{Language: language, Sender: "\x01", Text: "\x00"}), "\x00")
		before, after, _ := strings.Cut(head, "\x01")
		bare, _, _ := strings.Cut(render("agents/peer_relay", PeerRelay{Language: language, Text: "\x00"}), "\x00")
		heads = append(heads, peerRelayHead{before: before, after: after}, peerRelayHead{before: bare})
	}
	return heads
})

// PeerRelayBody is the sender and the text of a rendered relay (PeerRelay): sender "" when the head names none; ok
// false when s does not start with the relay head.
func PeerRelayBody(s string) (sender, body string, ok bool) {
	for _, head := range peerRelayHeads() {
		rest, found := strings.CutPrefix(s, head.before)
		if !found {
			continue
		}
		if head.after == "" {
			return "", rest, true
		}
		name, body, found := strings.Cut(rest, head.after)
		if found && name != "" && !strings.ContainsAny(name, "\n\r") {
			return name, body, true
		}
	}
	return "", s, false
}

// PeerShownBody is the words of a message the node sent through a peer inbox as a terminal shows them, without
// Persona's head (#25941): the owner's head of PeerMessage, a current or an older one, or the relay head of PeerRelay,
// in any language, with or without a sender. A terminal wraps the head onto rows of its own width, so heads are matched
// with white space left out. ok false when s starts with no head; a head whose end is not on the screen (the dialog
// shows only its first rows) gives "" with ok true, so a head is never shown for the message. The sender a relay head
// names is the message's own text and is not returned: a card names a sender only from what the node kept.
func PeerShownBody(s string) (string, bool) {
	runes := []rune(s)
	var squashed []rune
	var at []int // at[i] is where squashed[i] is in runes
	for i, r := range runes {
		if !unicode.IsSpace(r) {
			squashed, at = append(squashed, r), append(at, i)
		}
	}
	text := string(squashed)
	rest := func(n int) string { // what follows the first n squashed runes, as the screen has it
		if n >= len(at) {
			return ""
		}
		return strings.TrimSpace(string(runes[at[n]:]))
	}
	squash := func(h string) string { return strings.Join(strings.Fields(h), "") }
	var heads []peerRelayHead
	for _, h := range peerMessageHeads() {
		heads = append(heads, peerRelayHead{before: h})
	}
	heads = append(heads, peerRelayHeads()...)
	for _, h := range heads {
		before, after := squash(h.before), squash(h.after)
		if before == "" {
			continue
		}
		if strings.HasPrefix(before, text) {
			return "", true // the screen ends inside the head
		}
		if !strings.HasPrefix(text, before) {
			continue
		}
		n := len([]rune(before))
		if h.after == "" {
			return rest(n), true
		}
		name, _, found := strings.Cut(string(squashed[n:]), after)
		if !found {
			return "", true // the head's end is not on the screen: what shows is all head
		}
		return rest(n + len([]rune(name)) + len([]rune(after))), true
	}
	return s, false
}
