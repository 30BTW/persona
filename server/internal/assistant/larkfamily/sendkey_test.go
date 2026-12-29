package larkfamily

import (
	"testing"

	"pgregory.net/rapid"
)

func TestIsSendKeyBackstop(t *testing.T) {
	send := []string{
		"lark:POST /conversations/*/messages",
		"lark:POST /conversations/oc_1/messages",
		"lark:POST /open-apis/im/v1/messages",
		"lark:POST /im/messages/b1/reply",
		"lark:POST /open-apis/mail/v1/user_mailboxes/me/messages/send",
		"lark:POST /drive/v1/files/f1/comments",
		"lark:CLI /im/+messages-send",
		"lark:CLI /im/+messages-reply",
		"lark:CLI /im/messages/send",
		"lark:CLI /mail/user_mailboxes/messages/send",
		"lark:CLI /drive/files/comments/create",
		// Real lark-cli 1.0.100 comment/reply/share surfaces the node net closes too.
		"lark:CLI /drive/+add-comment",
		"lark:CLI /drive/+add-reply",
		"lark:CLI /drive/+update-reply",
		"lark:CLI /drive/+react-reply",
		"lark:CLI /drive/+resolve-comment",
		"lark:CLI /drive/file.comments/create_v2",
		"lark:CLI /drive/file.comments/patch",
		"lark:CLI /drive/file.comment.replys/create",
		"lark:CLI /okr/+comment-create",
		"lark:CLI /okr/+comment-solve",
		"lark:CLI /task/+comment",
		"lark:CLI /task/comments/create",
		"lark:CLI /mail/+share-to-chat",
		"lark:CLI /im/messages/urgent_app",
		"lark:CLI /im/messages/urgent_phone",
		"lark:CLI /im/reactions/create",
		"lark:CLI /apps/+chat",
		"lark:CLI /im/messages/create",
		"lark:CLI /im/+messages-edit",
		// Typed message edit verbs the node taxonomy already treats as outbound.
		"lark:CLI /im/messages/patch",
		"lark:CLI /im/messages/update",
		// Domain-agnostic OpenAPI comment routes outside the IM/drive/docs whitelist.
		"lark:POST /open-apis/task/v2/comments",
		"lark:POST /open-apis/okr/v1/comments",
		"lark:POST /open-apis/task/v2/tasks/t1/comments",
		"lark:POST /open-apis/base/v1/apps/a/comments",
		// A literal query/fragment suffix must not hide the emit or erase its noun.
		"lark:CLI /drive/+add-comment?x=1",
		"lark:CLI /im/messages/create?x=1",
		"lark:CLI /im/messages/patch#section",
	}
	for _, k := range send {
		if !IsSendKey(k) {
			t.Errorf("expected send key %q to be blocked", k)
		}
	}
	nonSend := []string{
		"lark:GET /conversations/*/messages", // a read, not a write/send
		"lark:POST /base/*/tables/*/records",
		"lark:GET /open-apis/im/v1/chats",
		"lark:DELETE /messages/m1", // deletion is its own boundary, not a message send
		"tool:Bash",
		"lark-cli:im", // family key, not a session route key
		// Comment/reply reads and mail read-shaped actions must stay rememberable.
		"lark:CLI /drive/+list-comments",
		"lark:CLI /drive/+batch-query-comments",
		"lark:CLI /drive/file.comments/list",
		"lark:CLI /drive/file.comment.replys/list",
		"lark:CLI /okr/+comment-list",
		"lark:CLI /okr/+comment-get",
		"lark:CLI /task/comments/list",
		"lark:CLI /im/reactions/list",
		"lark:CLI /mail/user_mailboxes/messages/send_status",
		"lark:CLI /mail/user_mailboxes/settings/send_as",
		// Draft create/edit do not emit; deletes are the deletion boundary.
		"lark:CLI /mail/+draft-create",
		"lark:CLI /mail/+draft-edit",
		"lark:CLI /mail/user_mailbox.drafts/create",
		"lark:CLI /im/chats/create", // creating a group chat is not sending a message
		"lark:CLI /im/+chat-update", // chat metadata edit, not a message emit
		"lark:CLI /drive/+delete-reply",
		"lark:CLI /okr/+comment-delete",
		// A query suffix on a read must still resolve to the read verb, not to an emit.
		"lark:CLI /drive/+list-comments?page=1",
		"lark:GET /open-apis/task/v2/comments", // reads stay outside the write-only comment rule
	}
	for _, k := range nonSend {
		if IsSendKey(k) {
			t.Errorf("non-send key %q must not be blocked", k)
		}
	}
}

func TestWithoutSendKeys(t *testing.T) {
	in := []string{"lark:POST /base/*/tables/*/records", "lark:POST /conversations/*/messages"}
	got := WithoutSendKeys(in)
	if len(got) != 1 || got[0] != in[0] {
		t.Fatalf("filtered = %v, want only the base key", got)
	}
	if len(in) != 2 {
		t.Fatal("input slice must not be mutated")
	}
	if !CardHasSendKey(in) {
		t.Fatal("mixed card must report a send key")
	}
	if CardHasSendKey([]string{"lark:POST /base/x"}) {
		t.Fatal("non-send card must not report a send key")
	}
	commentStatusUpdate := []string{"lark:CLI /drive/+comment-status-update", "lark:CLI /docs/+fetch"}
	if !CardHasSendKey(commentStatusUpdate) {
		t.Fatal("card with +comment-status-update must report a send key")
	}
	if filtered := WithoutSendKeys(commentStatusUpdate); len(filtered) != 1 || filtered[0] != "lark:CLI /docs/+fetch" {
		t.Fatalf("WithoutSendKeys(+comment-status-update) = %v, want only /docs/+fetch", filtered)
	}
}

func TestIsSendKeyResourceReadTokensAndVersionedMailVerbs(t *testing.T) {
	mustSend := []string{
		// Earlier resource segment carries a read token while the action segment writes a comment or reaction.
		"lark:CLI /task/task_list.comments/create",
		"lark:CLI /drive/file_info.comments/create",
		"lark:CLI /docs/check_list.comments/add",
		"lark:CLI /im/read_status/reactions/create",
		"lark:CLI /im/message_info/reactions/add",
		// Action segment combines a state noun (status) with an explicit write verb.
		"lark:CLI /drive/file.comments/status_update",
		"lark:CLI /drive/+comment-status-update",
		"lark:CLI /okr/comments/status_patch",
		// Versioned or compound typed mail emit verbs (no /+ shortcut prefix).
		"lark:CLI /mail/user_mailbox.drafts/send_v2",
		"lark:CLI /mail/user_mailbox.messages/reply_all",
		"lark:CLI /mail/user_mailbox.messages/reply_v2",
		"lark:CLI /mail/user_mailbox.messages/forward_v2",
		"lark:CLI /mail/user_mailbox.messages/send_batch",
		"lark:CLI /mail/user_mailbox.messages/send_mail",
	}
	for _, k := range mustSend {
		if !IsSendKey(k) {
			t.Errorf("IsSendKey(%q) = false, want true", k)
		}
	}

	mustStayQuiet := []string{
		// Pure reads/deletes on the same nested resources stay outside the emit boundary.
		"lark:CLI /task/task_list.comments/list",
		"lark:CLI /task/task_list.comments/get",
		"lark:CLI /task/task_list.comments/delete",
		"lark:CLI /drive/file_info.comments/list",
		"lark:CLI /im/read_status/reactions/list",
		"lark:CLI /im/read_status/reactions/delete",
		"lark:CLI /im/+list-react",
		"lark:CLI /im/+delete-react",
		// Mail status reads, settings, and delete actions stay outside the emit boundary.
		"lark:CLI /mail/user_mailbox.messages/send_status",
		"lark:CLI /mail/user_mailbox.messages/send_status_v2",
		"lark:CLI /mail/user_mailbox.messages/send_status?q=/+foo",
		"lark:CLI /mail/user_mailbox.settings/send_as",
		"lark:CLI /mail/user_mailbox.settings/reply_as",
		"lark:CLI /mail/user_mailbox.messages/reply_list",
		"lark:CLI /mail/user_mailbox.drafts/send_delete",
	}
	for _, k := range mustStayQuiet {
		if IsSendKey(k) {
			t.Errorf("IsSendKey(%q) = true, want false", k)
		}
	}
}

func TestIsSendKeyBoundaryProperty(t *testing.T) {
	domains := []string{"drive", "task", "okr", "docs", "wiki", "base"}
	readResourcePrefixes := []string{"task_list", "file_info", "read_status", "check_list", "search_detail", "export_count"}
	commentNouns := []string{"comment", "comments", "reply", "replys", "replies"}
	writeVerbs := []string{"create", "create_v2", "add", "update", "patch", "edit", "status_update", "resolve"}
	readOrDeleteVerbs := []string{"list", "get", "detail", "query", "delete", "remove"}

	mailVerbs := []string{"send", "reply", "forward"}
	mailEmitSuffixes := []string{"", "_v2", "_v3", "_all", "_batch", "_mail"}
	mailQuietSuffixes := []string{"_status", "_as", "_list", "_get", "_delete"}
	querySuffixes := []string{"", "?page=1", "?note=delete", "#frag"}

	rapid.Check(t, func(rt *rapid.T) {
		dom := rapid.SampledFrom(domains).Draw(rt, "domain")
		resPrefix := rapid.SampledFrom(readResourcePrefixes).Draw(rt, "res_prefix")
		noun := rapid.SampledFrom(commentNouns).Draw(rt, "noun")
		wVerb := rapid.SampledFrom(writeVerbs).Draw(rt, "write_verb")
		rVerb := rapid.SampledFrom(readOrDeleteVerbs).Draw(rt, "read_or_delete_verb")
		qs := rapid.SampledFrom(querySuffixes).Draw(rt, "query_suffix")

		emitCommentKey := "lark:CLI /" + dom + "/" + resPrefix + "." + noun + "/" + wVerb + qs
		if !IsSendKey(emitCommentKey) {
			rt.Fatalf("comment write key %q bypassed IsSendKey", emitCommentKey)
		}
		quietCommentKey := "lark:CLI /" + dom + "/" + resPrefix + "." + noun + "/" + rVerb + qs
		if IsSendKey(quietCommentKey) {
			rt.Fatalf("comment read/delete key %q falsely flagged by IsSendKey", quietCommentKey)
		}

		shortcutEmitKey := "lark:CLI /" + dom + "/+" + noun + "-" + wVerb + qs
		if !IsSendKey(shortcutEmitKey) {
			rt.Fatalf("comment shortcut write key %q bypassed IsSendKey", shortcutEmitKey)
		}
		shortcutQuietKey := "lark:CLI /" + dom + "/+" + rVerb + "-" + noun + qs
		if IsSendKey(shortcutQuietKey) {
			rt.Fatalf("comment shortcut read/delete key %q falsely flagged by IsSendKey", shortcutQuietKey)
		}

		emitReactionKey := "lark:CLI /im/" + resPrefix + "/reactions/" + wVerb + qs
		if !IsSendKey(emitReactionKey) {
			rt.Fatalf("reaction write key %q bypassed IsSendKey", emitReactionKey)
		}
		quietReactionKey := "lark:CLI /im/" + resPrefix + "/reactions/" + rVerb + qs
		if IsSendKey(quietReactionKey) {
			rt.Fatalf("reaction read/delete key %q falsely flagged by IsSendKey", quietReactionKey)
		}

		mVerb := rapid.SampledFrom(mailVerbs).Draw(rt, "mail_verb")
		emitSuf := rapid.SampledFrom(mailEmitSuffixes).Draw(rt, "mail_emit_suffix")
		quietSuf := rapid.SampledFrom(mailQuietSuffixes).Draw(rt, "mail_quiet_suffix")

		emitMailKey := "lark:CLI /mail/user_mailbox.messages/" + mVerb + emitSuf + qs
		if !IsSendKey(emitMailKey) {
			rt.Fatalf("typed mail emit key %q bypassed IsSendKey", emitMailKey)
		}
		quietMailKey := "lark:CLI /mail/user_mailbox.messages/" + mVerb + quietSuf + qs
		if IsSendKey(quietMailKey) {
			rt.Fatalf("typed mail quiet key %q falsely flagged by IsSendKey", quietMailKey)
		}
	})
}
