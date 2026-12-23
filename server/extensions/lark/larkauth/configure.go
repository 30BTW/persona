package larkauth

import (
	"strconv"

	"github.com/nwverse/persona/server/extensions/lark/larkauth/internal/wire"
)

// RedirectResult decides whether the owner needs the device flow or manual setup.
func RedirectResult(page string, rep Configuration) RedirectReport {
	var out RedirectReport
	if page != "" {
		out.ConsoleURL = page + "/safe"
	}
	withCode := func(label string) string {
		if rep.Code != 0 {
			return label + " (" + strconv.Itoa(rep.Code) + ")"
		}
		return label
	}
	switch {
	case rep.Skipped && rep.Issue == wire.IssueNoApp:
		out.Detail = "no app to configure"
	case rep.Skipped:
		out.MissingPatch = true
		out.Detail = "a private deployment: its console is not configured from here"
	case rep.Issue == wire.IssuePatchScope:
		out.MissingPatch = true
		out.Detail = withCode(string(rep.Issue))
	default:
		out.Configured = rep.Configured
		out.Published = rep.Published
		out.Awaiting = rep.Issue == wire.IssueUnderReview
		out.Transient = !out.Configured && rep.Issue == wire.IssueUnreachable
		// Only the classified issue and numeric code are safe to log. An upstream message
		// may contain part of the request.
		if !rep.Issue.Valid() {
			out.Detail = withCode("unknown configuration issue")
		} else if !out.Awaiting && rep.Issue != wire.IssueNone {
			out.Detail = withCode(string(rep.Issue))
		}
	}
	return out
}
