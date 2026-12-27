package syncrun

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/extensions/lark/syncread"
)

// logUnreadable writes to the hub's log each minute the run kept only as its reason (no permission on it, a
// transcript that cannot be exported), and how many other documents it kept that way: the knowledge base holds the
// reason with each one, the log says it happened.
func (r *run) logUnreadable(res syncread.Result) {
	docs := 0
	for _, d := range res.Docs {
		if !strings.HasPrefix(d.Note, "unreadable") {
			continue
		}
		if d.ObjType == "minutes" {
			r.logf("minute %s kept without its transcript: %s", d.ObjToken, d.Note)
			continue
		}
		docs++
	}
	if docs > 0 {
		r.logf("%d documents kept without their content (each one's reason is in the knowledge base)", docs)
	}
}

// logSkippedChats writes to the log each chat the run passed over because the platform never hands out its
// messages: the binding's status lists them, the log says when.
func (r *run) logSkippedChats(errs []syncread.ResourceError) {
	for _, e := range errs {
		if e.Kind == syncread.ErrKindUnreadable {
			r.logf("%s skipped (%s): %s", e.Resource, e.Kind, e.Detail)
		}
	}
}

// logSearchOutcome makes zero-hit and failed docs_search / minutes_search passes visible in the log alongside
// their cursor telemetry and ResourceError health updates.
func (r *run) logSearchOutcome(moved map[string]string, errs []syncread.ResourceError) {
	for _, e := range errs {
		if e.Resource == syncread.ResDocSearch || e.Resource == syncread.ResMinuteSearch {
			r.logf("%s failed (%s): %s", e.Resource, e.Kind, e.Detail)
		}
	}
	for _, res := range []string{syncread.ResDocSearch, syncread.ResMinuteSearch} {
		if raw := strings.TrimSpace(moved[res]); raw != "" {
			var prog syncread.DocSearchProgress
			if err := json.Unmarshal([]byte(raw), &prog); err == nil && prog.Done && prog.LastHits == 0 {
				r.logf("%s completed with 0 hits (windows=%d, zero_runs=%d)", res, prog.WindowsChecked, prog.ZeroRuns)
			}
		}
	}
}
