package larkgate

import (
	"testing"

	"pgregory.net/rapid"
)

func TestIsOutboundEmitResourceReadTokensAndVersionedMailVerbs(t *testing.T) {
	g := Classifier{}

	mustEmit := []string{
		// Earlier resource segment carries a read token (list/info/read/check/status)
		// while the action segment creates or updates a comment or reaction.
		"/task/task_list.comments/create",
		"/drive/file_info.comments/create",
		"/docs/check_list.comments/add",
		"/im/read_status/reactions/create",
		"/im/message_info/reactions/add",
		// Action segment combines a state noun (status) with an explicit write verb.
		"/drive/file.comments/status_update",
		"/drive/+comment-status-update",
		"/okr/comments/status_patch",
		// Versioned or compound typed mail emit verbs (no /+ shortcut prefix).
		"/mail/user_mailbox.drafts/send_v2",
		"/mail/user_mailbox.messages/reply_all",
		"/mail/user_mailbox.messages/reply_v2",
		"/mail/user_mailbox.messages/forward_v2",
		"/mail/user_mailbox.messages/send_batch",
		"/mail/user_mailbox.messages/send_mail",
	}
	for _, p := range mustEmit {
		if !g.IsOutboundEmit("CLI", p) {
			t.Errorf("IsOutboundEmit(CLI %q) = false, want true", p)
		}
	}

	mustStayQuiet := []string{
		// Pure reads/deletes on the same nested resources stay outside the emit boundary.
		"/task/task_list.comments/list",
		"/task/task_list.comments/get",
		"/task/task_list.comments/delete",
		"/drive/file_info.comments/list",
		"/im/read_status/reactions/list",
		"/im/read_status/reactions/delete",
		"/im/+list-react",
		"/im/+delete-react",
		// Mail status reads, settings, and delete actions stay outside the emit boundary.
		"/mail/user_mailbox.messages/send_status",
		"/mail/user_mailbox.messages/send_status_v2",
		"/mail/user_mailbox.messages/send_status?q=/+foo",
		"/mail/user_mailbox.settings/send_as",
		"/mail/user_mailbox.settings/reply_as",
		"/mail/user_mailbox.messages/reply_list",
		"/mail/user_mailbox.drafts/send_delete",
	}
	for _, p := range mustStayQuiet {
		if g.IsOutboundEmit("CLI", p) {
			t.Errorf("IsOutboundEmit(CLI %q) = true, want false", p)
		}
	}
}

func TestIsOutboundEmitBoundaryProperty(t *testing.T) {
	g := Classifier{}

	domains := []string{"drive", "task", "okr", "docs", "wiki", "base"}
	readResourcePrefixes := []string{"task_list", "file_info", "read_status", "check_list", "search_detail", "export_count"}
	commentNouns := []string{"comment", "comments", "reply", "replys", "replies"}
	writeVerbs := []string{"create", "create_v2", "add", "update", "patch", "edit", "status_update", "resolve"}
	readOrDeleteVerbs := []string{"list", "get", "detail", "query", "delete", "remove"}

	mailVerbs := []string{"send", "reply", "forward"}
	mailEmitSuffixes := []string{"", "_v2", "_v3", "_all", "_batch", "_mail"}
	mailQuietSuffixes := []string{"_status", "_as", "_list", "_get", "_delete"}

	rapid.Check(t, func(rt *rapid.T) {
		dom := rapid.SampledFrom(domains).Draw(rt, "domain")
		resPrefix := rapid.SampledFrom(readResourcePrefixes).Draw(rt, "res_prefix")
		noun := rapid.SampledFrom(commentNouns).Draw(rt, "noun")
		wVerb := rapid.SampledFrom(writeVerbs).Draw(rt, "write_verb")
		rVerb := rapid.SampledFrom(readOrDeleteVerbs).Draw(rt, "read_or_delete_verb")

		emitCommentPath := "/" + dom + "/" + resPrefix + "." + noun + "/" + wVerb
		if !g.IsOutboundEmit("CLI", emitCommentPath) {
			rt.Fatalf("comment write route %q bypassed IsOutboundEmit", emitCommentPath)
		}
		quietCommentPath := "/" + dom + "/" + resPrefix + "." + noun + "/" + rVerb
		if g.IsOutboundEmit("CLI", quietCommentPath) {
			rt.Fatalf("comment read/delete route %q falsely flagged by IsOutboundEmit", quietCommentPath)
		}

		emitReactionPath := "/im/" + resPrefix + "/reactions/" + wVerb
		if !g.IsOutboundEmit("CLI", emitReactionPath) {
			rt.Fatalf("reaction write route %q bypassed IsOutboundEmit", emitReactionPath)
		}
		quietReactionPath := "/im/" + resPrefix + "/reactions/" + rVerb
		if g.IsOutboundEmit("CLI", quietReactionPath) {
			rt.Fatalf("reaction read/delete route %q falsely flagged by IsOutboundEmit", quietReactionPath)
		}

		mVerb := rapid.SampledFrom(mailVerbs).Draw(rt, "mail_verb")
		emitSuf := rapid.SampledFrom(mailEmitSuffixes).Draw(rt, "mail_emit_suffix")
		quietSuf := rapid.SampledFrom(mailQuietSuffixes).Draw(rt, "mail_quiet_suffix")

		emitMailPath := "/mail/user_mailbox.messages/" + mVerb + emitSuf
		if !g.IsOutboundEmit("CLI", emitMailPath) {
			rt.Fatalf("typed mail emit route %q bypassed IsOutboundEmit", emitMailPath)
		}
		quietMailPath := "/mail/user_mailbox.messages/" + mVerb + quietSuf
		if g.IsOutboundEmit("CLI", quietMailPath) {
			rt.Fatalf("typed mail quiet route %q falsely flagged by IsOutboundEmit", quietMailPath)
		}
	})
}
