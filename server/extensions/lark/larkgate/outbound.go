package larkgate

import "strings"

// IsOutboundEmit is the hard fail-closed boundary for a parsed lark route: it reports whether the call emits
// something another person can receive — an IM message, a comment or reply, an emoji reaction, an email or a
// share-to-chat card. It is route-only (method + path), so flags, --data bodies and parameters cannot hide an
// emit. It complements the maintained ClassifyAction taxonomy with a verb-aware net for the real lark-cli surface
// (shortcut verbs such as `drive +add-comment`, dotted resources such as `file.comments/create_v2`, and renamed or
// unknown future verbs). Pure reads (list/get/detail/query/search) and delete/recall (a separate deletion boundary)
// are deliberately excluded.
//
// The node uses this for the owner-send red line: a true result can never name a command-family key, a session
// Always key, or be auto-approved by Full access.
func (g Classifier) IsOutboundEmit(method, path string) bool {
	if g.IsMessageSend(method, path) {
		return true
	}
	if method != "CLI" {
		// The generic node taxonomy owns HTTP comment/mail routes; the IM net above covers messages.
		return false
	}
	p := strings.ToLower(path)
	return cliCommentEmit(p) || cliMailEmit(p) || cliReactionEmit(p) || cliSessionChatEmit(p) || cliMessageEditEmit(p)
}

// cliMessageEditEmit covers editing an already-sent message. The real lark-cli 1.0.100 surface ships both the
// `im +messages-edit` shortcut and the typed `im messages patch` route (card update; user and bot identities);
// `update` is the same shape for renamed/future verbs. Chat metadata edits (`+chat-update`, `chats update`,
// nickname/moderation) lack the message noun and stay ordinary.
func cliMessageEditEmit(lowerPath string) bool {
	tokens := cliRouteTokens(lowerPath)
	if len(tokens) < 3 || tokens[0] != "im" {
		return false
	}
	hasMessage, hasEdit := false, false
	for _, t := range tokens {
		if t == "message" || t == "messages" {
			hasMessage = true
		}
		if t == "edit" || t == "patch" || t == "update" {
			hasEdit = true
		}
	}
	return hasMessage && hasEdit
}

// cliSessionChatEmit covers the one non-IM-domain shortcut that sends into a conversation: `apps +chat`
// ("send a message to a session"). `+chat-search`/`+chat-create` tokenize to more than the bare chat token and
// stay ordinary reads/writes; this matches only the exact bare shortcut.
func cliSessionChatEmit(lowerPath string) bool {
	tokens := cliRouteTokens(lowerPath)
	return len(tokens) == 2 && tokens[0] == "apps" && tokens[1] == "chat"
}

// cliRouteTokens splits a CLI route into lower-case word tokens. A path segment may mix separators: the shortcut
// `+add-comment`, the dotted resource `file.comments` and the versioned verb `create_v2` all become plain tokens.
// A trailing query string or fragment is dropped first: it is not part of the route and tokenizing it could either
// erase the terminal noun (`comment?x=1`) or inject a veto word from a value (`?note=delete`).
func cliRouteTokens(path string) []string {
	p := cliCleanRoute(path)
	var tokens []string
	for seg := range strings.SplitSeq(p, "/") {
		tokens = append(tokens, splitSegmentTokens(seg)...)
	}
	return tokens
}

func cliCleanRoute(path string) string {
	p := strings.ToLower(strings.Trim(path, "/"))
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = strings.Trim(p[:i], "/")
	}
	return p
}

func splitSegmentTokens(seg string) []string {
	var tokens []string
	for _, part := range strings.FieldsFunc(seg, func(r rune) bool {
		return r == '+' || r == '-' || r == '.' || r == '_'
	}) {
		if part != "" {
			tokens = append(tokens, part)
		}
	}
	return tokens
}

// cliActionTokens returns the tokens of the terminal path segment (the CLI
// action verb or `+shortcut` segment), so read-like words in earlier resource
// names (e.g., `task_list`, `file_info`, `read_status`) cannot mask a write
// action.
func cliActionTokens(path string) []string {
	p := cliCleanRoute(path)
	if p == "" {
		return nil
	}
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		p = p[i+1:]
	}
	return splitSegmentTokens(p)
}

// cliReadTokens name read-only operations. A route carrying one in its action
// segment (without an explicit write verb) is not an emit (`+list-comments`,
// `comment-detail`, `file.comment.replys list`, `batch-query-comments`).
var cliReadTokens = map[string]bool{
	"list": true, "get": true, "detail": true, "details": true, "query": true, "search": true,
	"info": true, "retrieve": true, "read": true, "count": true, "status": true,
	"mget": true, "export": true, "preview": true, "check": true,
}

// cliWriteTokens name explicit mutating verbs that keep a route on the emit
// side even when the action segment also mentions a state noun like `status`
// (for example `status_update` or `+comment-status-update`).
var cliWriteTokens = map[string]bool{
	"create": true, "add": true, "post": true, "send": true, "update": true,
	"patch": true, "edit": true, "set": true, "resolve": true, "restore": true,
	"reopen": true, "solve": true, "put": true, "write": true, "submit": true,
	"publish": true,
}

// cliDeleteTokens name the deletion/recall boundary, which is confirmed and gated separately but is not a message
// emit and stays grantable by family under the owner's "everything but sending" policy.
var cliDeleteTokens = map[string]bool{
	"delete": true, "remove": true, "trash": true, "recall": true, "destroy": true,
}

// cliActionIsReadOrDelete reports whether the terminal action segment is purely
// a read or delete operation. Any explicit write verb fails closed (returns
// false so the caller keeps the route on the emit side).
func cliActionIsReadOrDelete(actionTokens []string) bool {
	for _, t := range actionTokens {
		if cliWriteTokens[t] {
			return false
		}
	}
	for _, t := range actionTokens {
		if cliReadTokens[t] || cliDeleteTokens[t] {
			return true
		}
	}
	return false
}

// cliCommentEmit reports comment/reply create, edit, react, resolve and state-transition writes across every
// domain (drive/docs/sheets/wiki/base/okr/task/...). A comment/reply noun without a read or delete action verb is
// treated as an emit and fails closed; unknown future comment verbs are caught too. Mail routes own their own
// `reply` semantics in cliMailEmit so mail reply settings/reads are not misclassified as comment emits.
func cliCommentEmit(lowerPath string) bool {
	tokens := cliRouteTokens(lowerPath)
	isMail := len(tokens) > 0 && tokens[0] == "mail"
	hasNoun := false
	for _, t := range tokens {
		switch t {
		case "comment", "comments":
			hasNoun = true
		case "reply", "replys", "replies":
			if !isMail {
				hasNoun = true
			}
		}
	}
	if !hasNoun {
		return false
	}
	return !cliActionIsReadOrDelete(cliActionTokens(lowerPath))
}

// cliMailSettingsTokens mark mail configuration actions that happen to share a
// `send`/`reply`/`forward` prefix (`user_mailbox.settings/send_as`).
var cliMailSettingsTokens = map[string]bool{
	"as": true, "setting": true, "settings": true, "config": true, "permission": true, "permissions": true,
}

// cliMailEmit covers mail send/reply/forward shortcuts and typed draft/message send verbs, plus sharing a mail or
// thread into an IM chat (`+share-to-chat`). Read-shaped or settings mail routes (`send_status`, `settings send_as`)
// stay outside the emit boundary while versioned and compound typed verbs (`send_v2`, `reply_all`, `forward_v2`,
// `send_batch`) fail closed as emits.
func cliMailEmit(lowerPath string) bool {
	tokens := cliRouteTokens(lowerPath)
	domainMail := len(tokens) > 0 && tokens[0] == "mail"
	hasChatShare := false
	for i, t := range tokens {
		if t == "share" {
			for _, u := range tokens[i+1:] {
				if u == "chat" || u == "card" || u == "message" {
					hasChatShare = true
				}
			}
		}
	}
	if hasChatShare && (domainMail || strings.Contains(lowerPath, "share-to-chat")) {
		return true
	}
	if !domainMail {
		return false
	}
	// Shortcut forms: `+send`, `+reply-all`, `+draft-send`, `+send-receipt`, `+forward`.
	if strings.Contains(cliCleanRoute(lowerPath), "/+") {
		for _, t := range tokens {
			if t == "send" || t == "reply" || t == "forward" {
				return true
			}
		}
	}
	// Typed resources: send/reply/forward action segment (`user_mailbox.drafts/send`,
	// `send_v2`, `reply_all`, `forward_v2`, `send_batch`), excluding read/delete/settings
	// qualifiers such as `send_status` or `send_as`.
	actionTokens := cliActionTokens(lowerPath)
	hasMailEmitVerb := false
	for _, t := range actionTokens {
		if t == "send" || t == "reply" || t == "forward" {
			hasMailEmitVerb = true
			continue
		}
		if cliReadTokens[t] || cliDeleteTokens[t] || cliMailSettingsTokens[t] {
			return false
		}
	}
	return hasMailEmitVerb
}

// cliReactionEmit covers adding/removing an emoji reaction on a message or comment. The maintained taxonomy already
// marks `im/reactions/` outbound; this also catches the verb-shaped shortcut forms.
func cliReactionEmit(lowerPath string) bool {
	tokens := cliRouteTokens(lowerPath)
	hasReaction := false
	for _, t := range tokens {
		if t == "reaction" || t == "reactions" || t == "react" {
			hasReaction = true
		}
	}
	if !hasReaction {
		return false
	}
	return !cliActionIsReadOrDelete(cliActionTokens(lowerPath))
}
