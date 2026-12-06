package briefing

import "github.com/nwverse/persona/server/internal/modapi"

// hasReportableFacts checks the snapshot before formatting it. Counts can be nonzero even when their lists
// were folded away. Language, links, timestamps and delivery settings describe the run itself.
func hasReportableFacts(f *modapi.BriefSnapshot) bool {
	if f.WaitingUnknown || len(f.Waiting) != 0 || len(f.Accept) != 0 || len(f.Later) != 0 || f.LaterTotal != 0 ||
		len(f.Changed) != 0 || len(f.Asks) != 0 || len(f.Done) != 0 || f.DoneTotal != 0 ||
		len(f.Failed) != 0 || f.FailedTotal != 0 || len(f.Progress) != 0 || f.ProgressTotal != 0 ||
		len(f.DeferredSupervision) != 0 || len(f.TopicProgress) != 0 || len(f.SourceSync) != 0 || len(f.Contributions) != 0 ||
		len(f.InboxWaiting) != 0 || len(f.InboxDue) != 0 || len(f.Briefs) != 0 || len(f.BriefsDone) != 0 ||
		len(f.Captures) != 0 || f.Day != nil || f.Setup != nil && len(f.Setup.Suggestions) != 0 {
		return true
	}
	// North Star always has explanatory lines. Its typed counts, comparisons and alerts tell us whether there is news.
	n := f.NorthStar
	if n.Attention || n.Partial || n.Attempts != 0 || n.OK != 0 || n.Availability != nil || n.AvailabilityYesterday != nil ||
		n.Interruptions != nil && *n.Interruptions != 0 || n.InterruptionsYesterday != nil && *n.InterruptionsYesterday != 0 {
		return true
	}
	c := f.Confirmations
	if c.Unknown || c.UserNotified != 0 || c.AutoAuthorized != 0 || len(c.Sources) != 0 ||
		len(c.Lines) != 0 || len(f.ConfirmationLines) != 0 {
		return true
	}
	for _, l := range f.Leaders {
		if l.Open != 0 || l.Waiting != 0 || l.Stuck != 0 || l.ParkedLong != 0 || l.NeedsYou != "" || l.Reached != "" || l.Doing != "" ||
			l.StuckWait != "" || l.ParkedWait != "" {
			return true
		}
	}
	for _, d := range f.Directions {
		if d.Open != 0 || d.Active != 0 || d.Undispatched != 0 || d.More != 0 || len(d.Waits) != 0 {
			return true
		}
	}
	for _, d := range f.DisabledRoutines {
		// The evening review is off on a fresh hub. A known disable time is news within the briefing window.
		if d.DisabledAt == nil && d.ID != "evening" || d.DisabledAt != nil && !d.DisabledAt.Before(f.At.Add(-Window)) {
			return true
		}
	}
	return false
}
