package turns

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedulewatch"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	nativeLoopNoopRounds = 6
	nativeLoopNoopAge    = 3 * time.Hour
)

// The latest completed turn stores the streak, so replaying a turn or
// restarting the manager does not count it again.
type NativeLoopNoopStreak struct {
	Job      proto.NativeLoopID `json:"job"`
	Since    time.Time          `json:"since"`
	End      time.Time          `json:"end"`
	Count    int                `json:"count"`
	Evidence string             `json:"evidence,omitempty"`
}

func nativeLoopStart(items []proto.Item) proto.Item {
	return schedulewatch.NativeLoopStart(items)
}

// LoopNoopStreakActive is the threshold and active-agent membership rule the
// native loop noop signal reads, without touching task state or locks.
func LoopNoopStreakActive(ok bool, e TaskTurn, reopenedAt *time.Time, agentActive func(machine, session string) bool) bool {
	streak := e.LoopNoop
	if !ok || streak == nil || streak.Count < nativeLoopNoopRounds ||
		streak.End.Sub(streak.Since) < nativeLoopNoopAge ||
		reopenedAt != nil && streak.Since.Before(*reopenedAt) ||
		!agentActive(e.Machine, e.Session) {
		return false
	}
	return true
}

// The first line may give the reason that a check had no new result.
var nativeNoopHeadline = lazyre.New(`(?i)^(?:[*` + "`" + ` ]*(?:no-?op|no changes?|无变化|无实质变化|変化なし)[*` + "`" + ` ]*(?:$|[—:：,，。.!！-])|.*\*\*(?:no-?op)[,，—。（:：])`) // i18n-ignore: matches the original reply

// NativeLoopNoopEvidence identifies a supervised native loop round that reported no change, "" for any other round:
// progress is when the task last reported progress (zero: never), criteria its criteria as evaluated.
func NativeLoopNoopEvidence(fire proto.Item, reply string, progress time.Time, criteria []db.TodoCriterion) string {
	if fire.NativeLoopID == "" || fire.TS.IsZero() {
		return ""
	}
	head, _, _ := strings.Cut(closeout.Strip(reply), "\n")
	if !nativeNoopHeadline.MatchString(strings.TrimSpace(head)) {
		return ""
	}
	report, artifacts, parsed := closeout.Parse(reply)
	if parsed && (report.Status != proto.CloseoutDone || report.Next != "" || report.Merged == "yes" ||
		report.Deployed == "yes" || report.Delivery != "" && report.Delivery != "none") {
		return ""
	}
	if !progress.Before(fire.TS) ||
		slices.ContainsFunc(criteria, func(c db.TodoCriterion) bool {
			return c.At != nil && !c.At.Before(fire.TS)
		}) {
		return ""
	}
	// The same pending conditions and artifacts can accompany a no-change
	// result. Bookkeeping such as appending a check to the same log can vary.
	payload, _ := json.Marshal([]any{report.Missing, report.Waiting, report.Merged, report.Deployed, artifacts})
	digest := sha256.Sum256(payload)
	return hex.EncodeToString(digest[:])
}

func nextNativeLoopNoop(reopened *time.Time, prev TaskTurn, row proto.Session, fire proto.Item, end time.Time, evidence string) *NativeLoopNoopStreak {
	next := &NativeLoopNoopStreak{Job: fire.NativeLoopID, Since: fire.TS, End: end, Count: 1, Evidence: evidence}
	old := prev.LoopNoop
	if old != nil && prev.Machine == row.MachineID && prev.Session == row.SessionID &&
		old.Job == fire.NativeLoopID && old.Evidence == evidence && fire.TS.After(old.End) &&
		(reopened == nil || !old.Since.Before(*reopened)) {
		next.Since, next.Count = old.Since, old.Count+1
	}
	return next
}
