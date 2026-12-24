package prompts

import (
	"cmp"
	"fmt"
	"strings"
)

// NeedsUserExternalInfo is the localized wake context delivered to a task's supervisor when new external information
// arrives while a needs_user decision is still pending (#13112). The existing needs_user card stays untouched until
// supervision either keeps it silently (supervision_finish visibility="silent") or supersedes it via task_review.
type NeedsUserExternalInfo struct {
	Language         string // answerLanguage: "" Chinese, "English", "Japanese" / "日本語"
	Source           string // concise human-readable source label (PR URL, inbox item, thread, prerequisite)
	Summary          string // natural-language summary of the newly arrived external information
	PendingQuestion  string // concise summary of the currently open needs_user ask
	PendingRecommend string // optional recommended option on the pending ask
}

// RenderNeedsUserExternalInfo renders the localized wake prompt for external info arriving during needs_user.
func RenderNeedsUserExternalInfo(p NeedsUserExternalInfo) string {
	return render("assistant/needs_user_external_info", p)
}

// FormatInboxExternalInfo builds a concise (source, summary) pair for an Inbox item waking a needs_user task.
func FormatInboxExternalInfo(in SuperviseInbox) (source, summary string) {
	source = in.Item
	if in.Title != "" {
		source = fmt.Sprintf("%s (%s)", in.Title, in.Item)
	}
	var parts []string
	if in.Sender != "" {
		if in.Count > 1 {
			parts = append(parts, fmt.Sprintf("%s (%d new messages)", in.Sender, in.Count))
		} else {
			parts = append(parts, in.Sender)
		}
	} else if in.Count > 1 {
		parts = append(parts, fmt.Sprintf("%d new messages", in.Count))
	}
	if in.Preview != "" {
		parts = append(parts, in.Preview)
	}
	if in.URL != "" {
		parts = append(parts, in.URL)
	}
	summary = strings.Join(parts, ": ")
	if summary == "" {
		summary = cmp.Or(in.Title, in.Item)
	}
	return source, summary
}
