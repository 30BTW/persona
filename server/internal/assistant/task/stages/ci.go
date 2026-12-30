package stages

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/prfacts"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// CILedgerKey is the one record of what was announced of the failing checks of commit head of the PR at url.
func CILedgerKey(url, head string, hash func(string) string) string {
	return "inbox.ci_failed.commit." + hash(taskapp.NormalizePRURL(url)+"\n"+head)
}

// CIEventID names the failure p shows, announced at at.
func (p TodoPRStatus) CIEventID(at time.Time) string {
	return prfacts.CIFailureEventID(p.FailingCheck.Digest, p.FailingCheck.ID, p.FailingCheck.Name, at)
}

// CIFailure is p as a look for the ledger key, after the task's previous one. hash makes an id of a name. Only a look
// that saw every check of the same commit pass counts as a pass.
func (p TodoPRStatus) CIFailure(key string, previous *TodoPRStatus, hash func(string) string) (runtime.Failure, error) {
	detail, err := json.Marshal(p.FailingCheck)
	f := runtime.NewFailure(key, p.CheckedAt, runtime.ActivityChecks(p.CIEventID(time.Time{}))).Row(CIRow(hash, key, p.CheckedAt), detail)
	if previous != nil && previous.HeadOID == p.HeadOID && previous.Checks == "success" {
		f = f.PassedAt(previous.CheckedAt)
	}
	return f, err
}

// CIRow is the cursor of the Inbox item a notice of at has in the ledger key.
func CIRow(hash func(string) string, key string, at time.Time) string {
	return hash(key + at.UTC().Format(time.RFC3339Nano))
}

// Announced is p with the checks and the time of notice n, which name its event for every look and task that goes on
// with it.
func (p TodoPRStatus) Announced(n runtime.Notice) (TodoPRStatus, error) {
	p.FailingCheck, p.FailureEpisodeAt = PrFailingCheck{}, n.At()
	return p, json.Unmarshal(n.Detail(), &p.FailingCheck)
}

// EarlierCI is what versions without a ledger announced of p's commit. url is the normalized address, page the one their
// receipts were kept under.
func (p TodoPRStatus) EarlierCI(ctx context.Context, box runtime.Outbox, url, page string, hash func(string) string) func() (runtime.Takeover, error) {
	return func() (runtime.Takeover, error) {
		return box.EarlierActivity(ctx, cmp.Or(url, p.URL), p.HeadOID, p.CIEventID(time.Time{}),
			func(id string) string { return "inbox.ci_failed." + hash(page+"\n"+p.HeadOID+"\n"+id) },
			func(key string, first time.Time) string { return CIRow(hash, key, first) })
	}
}

// CIMayGoOut reports whether p lets a CI event seen at at still go out. The ledger knows an event it filed, and checks
// that run again have not passed.
func (p TodoPRStatus) CIMayGoOut(filed bool, at time.Time) bool {
	return filed && p.Checks != "success" || !filed && p.Checks == "failure" && !p.FailureEpisodeAt.After(at)
}

// CIStands asks the ledger of commit head whether the CI event id may still go out. known is false without one.
func CIStands(ctx context.Context, box runtime.Outbox, url, head, id string, hash func(string) string) (stands, known bool, err error) {
	id, at := runtime.CutActivityTime(id)
	if at.IsZero() { // an earlier version named it
		return false, false, nil
	}
	return box.ActivityStands(ctx, CILedgerKey(url, head, hash), at, runtime.ActivityChecks(id))
}

// CINews is what the supervisor of a task that waits on its owner is told of a failure. id names the failure, so
// that the outbox drops a second message about it.
func (p TodoPRStatus) CINews(url, id string) (summary, key string) {
	return fmt.Sprintf("PR %s at head %s has a CI failure: %s.", p.URL, textfmt.Short(p.HeadOID), cmp.Or(textfmt.OneLine(p.FailingCheck.Name), "checks failed")),
		"pr:" + cmp.Or(url, p.URL) + ":checks:failure@" + p.HeadOID + ":" + id
}

// DropDelivery discards e, a wake or a PR event, unsent. The CI failure it was to tell of is untold again, so that the
// next look tells it.
func DropDelivery(ctx context.Context, box runtime.Outbox, e runtime.Envelope, hash func(string) string) error {
	var d struct {
		Telling runtime.Telling
		Event   struct{ TodoID, PRURL, HeadSHA, Kind, EventID string }
	}
	if err := e.Decode(&d); err != nil {
		return err
	}
	if ev := d.Event; ev.Kind == "ci_failure" {
		_, at := runtime.CutActivityTime(ev.EventID)
		d.Telling = runtime.NewTelling(CILedgerKey(ev.PRURL, ev.HeadSHA, hash), at, ev.TodoID)
	}
	if !d.Telling.IsZero() {
		if err := box.ForgetActivity(ctx, d.Telling); err != nil {
			return err
		}
	}
	return box.Discard(ctx, e)
}

// FactsOf are the last observed facts of the PR at url among a task's: pr with its status, and the earlier ones. Its
// own spelling comes first, then any other of the same PR.
func FactsOf(url, pr string, status *TodoPRStatus, earlier []TodoPRStatus) *TodoPRStatus {
	of := func(same func(a, b string) bool) *TodoPRStatus {
		if same(url, pr) {
			if status != nil && same(status.URL, url) {
				return status
			}
			return nil
		}
		for i := range earlier {
			if same(earlier[i].URL, url) {
				return &earlier[i]
			}
		}
		return nil
	}
	return cmp.Or(of(func(a, b string) bool { return a == b }), of(taskapp.SamePR))
}
