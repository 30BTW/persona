package runtime

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
)

// Failure is what one look at a commit saw: the checks that fail on it at at.
type Failure struct {
	key    string
	task   string
	at     time.Time
	passed time.Time
	heard  map[string]time.Time
	checks []string
	row    string
	detail json.RawMessage
}

// NewFailure is a look at at, kept under key, which names the commit and who is told.
func NewFailure(key string, at time.Time, checks []string) Failure {
	return Failure{key: key, at: at, checks: checks}
}

// PassedAt adds a pass the looking task saw itself. One another task saw is in the ledger.
func (f Failure) PassedAt(at time.Time) Failure { f.passed = at; return f }

// By names the looking task, which may have begun a notice that it can no longer take itself.
func (f Failure) By(task string) Failure { f.task = task; return f }

// Row is the cursor of the Inbox item a notice of this look gets, and detail what its recipient is told of.
func (f Failure) Row(cursor string, detail json.RawMessage) Failure {
	f.row, f.detail = cursor, detail
	return f
}

// Notice is the announcement of a failure. Its time names it: retries, restarts and other looks that go on with it
// keep the time, the checks and the detail it was opened with.
type Notice struct{ record openNotice }

func (n Notice) At() time.Time           { return n.record.At }
func (n Notice) Row() string             { return n.record.Row }
func (n Notice) Detail() json.RawMessage { return n.record.Detail }

// Failure names what the notice tells of: its checks and the pass before them. It is the same when the notice is opened
// again without a record.
func (n Notice) Failure() string {
	return n.record.Passed.UTC().Format(time.RFC3339Nano) + "\n" + strings.Join(n.record.Checks, ",")
}

type openNotice struct {
	At     time.Time
	Checks []string
	Passed time.Time       `json:",omitzero"`
	Row    string          `json:",omitempty"`
	Detail json.RawMessage `json:",omitempty"`
	Owner  string          `json:",omitempty"`
	Muted  bool            `json:",omitempty"`
	Filed  bool            `json:",omitempty"`
	Handed bool            `json:",omitempty"`
}

// activityLedger is all that decides whether a failure on one commit is new. A failing check is announced when it has
// not been since the checks last passed. Neither the order of the looks nor what they saw in between matters: a check
// that runs again is not a pass, and a list of failures that shrinks or comes back holds nothing new.
type activityLedger struct {
	Passed time.Time            `json:",omitzero"`
	Unsure bool                 `json:",omitempty"` // that pass was read when a notice was about to go out, by no look
	Rowed  map[string]time.Time `json:",omitempty"` // check: its last Inbox item
	// The task that was told, "" for none of several: check: the last time.
	Told  map[string]map[string]time.Time `json:",omitempty"`
	Open  *openNotice                     `json:",omitempty"` // the last announcement, finished or not
	Taken time.Time                       `json:",omitzero"`  // when it took over records of an earlier version
}

// covers reports whether each of checks is in seen since the last pass. A check that failed covers its cancellation; one
// that was only cancelled says nothing of a real failure.
func (l *activityLedger) covers(seen map[string]time.Time, checks []string) bool {
	return !slices.ContainsFunc(checks, func(c string) bool {
		return !seen[c].After(l.Passed) && !seen[strings.TrimSuffix(c, ":cancelled")].After(l.Passed)
	})
}

func (l *activityLedger) current() bool { return l.Open != nil && l.Open.At.After(l.Passed) }

// observe takes in a look and reports whether the open notice still owes something to it.
func (l *activityLedger) observe(f Failure, owner string, rows bool) bool {
	if f.passed.After(l.Passed) {
		l.Passed, l.Unsure = f.passed, false
	}
	if !f.at.After(l.Passed) {
		return false // read before the checks passed
	}
	told := l.told(f.heard) // not kept: the message it was heard from may still be dropped
	if l.covers(told, f.checks) && (!rows || l.covers(l.Rowed, f.checks)) {
		return false
	}
	if l.current() && !l.Open.Handed {
		if l.goesOn(f, told) {
			return true
		}
		if l.Open.Owner != "" && l.Open.Owner != owner && f.at.Sub(l.Open.At) <= ownerWait {
			return false // its message may be out already. What is new here still fails at the next look
		}
	}
	l.Open = &openNotice{At: f.at, Checks: f.checks, Passed: l.Passed, Row: f.row, Detail: f.detail}
	return true
}

// goesOn reports whether the open notice says all that is new in f.
func (l *activityLedger) goesOn(f Failure, told map[string]time.Time) bool {
	return !slices.ContainsFunc(f.checks, func(c string) bool {
		return !slices.Contains(l.Open.Checks, c) && !l.covers(told, []string{c})
	})
}

// told is the last announcement of each check, to whichever task, and what was heard elsewhere.
func (l *activityLedger) told(heard map[string]time.Time) map[string]time.Time {
	all := maps.Clone(heard)
	for _, checks := range l.Told {
		for c, at := range checks {
			l.mark(&all, []string{c}, at)
		}
	}
	return all
}

func (l *activityLedger) mark(seen *map[string]time.Time, checks []string, at time.Time) {
	if *seen == nil {
		*seen = map[string]time.Time{}
	}
	for _, c := range checks {
		if (*seen)[c].Before(at) {
			(*seen)[c] = at
		}
	}
}

// stands reports whether the notice of at about checks may still go out: the checks have not passed since, and no later
// notice took them over.
func (l *activityLedger) stands(at time.Time, checks []string) bool {
	if l.current() && l.Open.At.Equal(at) {
		return true
	}
	if l.current() && l.Open.Owner != "" && !l.Open.Handed && !slices.ContainsFunc(checks, func(c string) bool { return !slices.Contains(l.Open.Checks, c) }) {
		return false
	}
	all := l.told(nil)
	return slices.ContainsFunc(checks, func(c string) bool {
		told := all[c]
		return told.After(l.Passed) && (told.Equal(at) || told.Equal(l.Taken))
	})
}

// ownerWait is how long a notice stays with the task that began to hand it over. Its claim retries every pass, so after
// this the task is gone and another takes over.
const ownerWait = 15 * time.Minute

// ErrNotSent is what deliver returns when nothing holds the message: it is not told, and the next look or another task
// tells it. A message the outbox holds is told, until the outbox drops it (ForgetActivity).
var ErrNotSent = errors.New("the notice was not sent")

// RouteActivity files f in the Inbox and hands it to owner, each once per failure. file and deliver must be idempotent
// for one notice; they run outside transactions, and the observation claim resumes after either fails. Without an owner
// the notice waits for the first task that can take it. filter: a muted item is not handed over. confirm asks the forge
// again: a look that raced the pass found while sending may still show the failure from before it.
func (o Outbox) RouteActivity(ctx context.Context, f Failure, owner string, filter bool, confirm func() (bool, error), takeover func() (Takeover, error), file func(Notice) (bool, error), deliver func(Notice) error) error {
	if task := cmp.Or(owner, f.task); task != "" {
		if err := o.finishBefore(ctx, f, task, deliver); err != nil {
			return err
		}
	}
	l, due, err := o.openActivity(ctx, f, owner, true, confirm, takeover)
	if err != nil || !due {
		return err
	}
	at, muted := l.Open.At, l.Open.Muted
	if !l.Open.Filed && !l.covers(l.Rowed, l.Open.Checks) {
		if muted, err = file(Notice{*l.Open}); err != nil {
			return err
		}
	}
	l, err = o.updateActivity(ctx, f.key, func(l *activityLedger) {
		if !l.current() || !l.Open.At.Equal(at) || l.Open.Handed {
			return
		}
		l.Open.Filed, l.Open.Muted = true, muted
		l.mark(&l.Rowed, l.Open.Checks, at)
		if l.covers(l.told(nil), l.Open.Checks) { // announced by an earlier version, which left no item
			l.Open.Handed = true
			return
		}
		if owner != "" && (l.Open.Owner == "" || f.at.Sub(at) > ownerWait) || filter && muted {
			l.Open.Owner = owner
		}
		if filter && muted {
			l.Open.Handed = true
			l.tell(l.Open.Checks, at, owner)
		}
	})
	if err != nil || !l.current() || !l.Open.At.Equal(at) || l.Open.Handed || owner == "" || l.Open.Owner != owner {
		return err
	}
	return o.finishActivity(ctx, f.key, *l.Open, deliver(Notice{*l.Open}))
}

// TellActivity tells the supervisor of task of f by the same rule. passes is the ledger of the commit: it keeps the
// passes, and what the task was told before it asked its owner. told adds what the Inbox told it of the item of at. That
// a task saw a failure does not mean that anyone was told.
func (o Outbox) TellActivity(ctx context.Context, f Failure, passes, task string, told func(at time.Time) bool, tell func(Notice) error) error {
	var shared activityLedger
	if _, err := o.settings.Setting(ctx, passes, &shared); err != nil {
		return err
	}
	if shared.Passed.After(f.passed) {
		f.passed = shared.Passed
	}
	f.heard = shared.Told[task]
	for c, at := range shared.Rowed {
		if at.After(f.passed) && told(at) {
			shared.mark(&f.heard, []string{c}, at)
		}
	}
	if err := o.finishBefore(ctx, f, "", tell); err != nil {
		return err
	}
	l, due, err := o.openActivity(ctx, f, "", false, nil, nil)
	if err != nil || !due {
		return err
	}
	return o.finishActivity(ctx, f.key, *l.Open, tell(Notice{*l.Open}))
}

// finishBefore finishes the notice that owner began, whatever the later look f sees. It may have gone out with only the
// answer lost: the outbox knows, and what it said must not be said again.
func (o Outbox) finishBefore(ctx context.Context, f Failure, owner string, deliver func(Notice) error) error {
	var l activityLedger
	if _, err := o.settings.Setting(ctx, f.key, &l); err != nil || !l.current() || l.Open.Handed || l.Open.Owner != owner || f.at.Before(l.Open.At) || f.passed.After(l.Open.At) {
		return err
	}
	return o.finishActivity(ctx, f.key, *l.Open, deliver(Notice{*l.Open}))
}

// openActivity records the look and pins the notice it goes on with, without a write when it owes nothing.
func (o Outbox) openActivity(ctx context.Context, f Failure, owner string, rows bool, confirm func() (bool, error), takeover func() (Takeover, error)) (activityLedger, bool, error) {
	var l activityLedger
	found, err := o.settings.Setting(ctx, f.key, &l)
	if err != nil {
		return l, false, err
	}
	if found && !l.observe(f, owner, rows) {
		return l, false, nil
	}
	if l.Unsure && confirm != nil {
		if fails, err := confirm(); err != nil || !fails {
			return l, false, err
		}
	}
	var old Takeover
	if !found && takeover != nil {
		if old, err = takeover(); err != nil {
			return l, false, err
		}
	}
	due := false
	l, err = o.updateActivity(ctx, f.key, func(l *activityLedger) {
		if !found {
			old.apply(l, &f)
		}
		l.Unsure = false
		due = l.observe(f, owner, rows)
	})
	return l, due, err
}

func (o Outbox) finishActivity(ctx context.Context, key string, n openNotice, sent error) error {
	if sent != nil && !errors.Is(sent, ErrNotSent) {
		return sent
	}
	_, err := o.updateActivity(ctx, key, func(l *activityLedger) {
		mine := l.Open != nil && l.Open.At.Equal(n.At)
		if sent != nil {
			if mine {
				l.release(n.Owner)
			}
			return
		}
		if mine {
			l.Open.Handed = true
		}
		l.tell(n.Checks, n.At, n.Owner)
	})
	return err
}

func (l *activityLedger) tell(checks []string, at time.Time, to string) {
	if l.Told == nil {
		l.Told = map[string]map[string]time.Time{}
	}
	told := l.Told[to]
	l.mark(&told, checks, at)
	l.Told[to] = told
}

// Sent is the outcome of a message whose sending ended with err: only what the outbox holds is told.
func (o Outbox) Sent(ctx context.Context, key Key, err error) error {
	if err != nil {
		return err
	}
	if _, held, err := o.Lookup(ctx, key); err != nil || held {
		return err
	}
	return ErrNotSent
}

// Telling is what a message counts as in a ledger: its key, the time of the notice, and the task it goes to where
// several share the ledger.
type Telling struct{ record tellingRecord }

type tellingRecord struct {
	Key string
	At  time.Time
	To  string `json:",omitempty"`
}

func NewTelling(key string, at time.Time, to string) Telling {
	return Telling{tellingRecord{key, at, to}}
}

func (t Telling) IsZero() bool                     { return t.record.Key == "" }
func (t Telling) MarshalJSON() ([]byte, error)     { return json.Marshal(t.record) }
func (t *Telling) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &t.record) }

// ForgetActivity takes back that a message told of its notice, because the outbox drops it unsent.
func (o Outbox) ForgetActivity(ctx context.Context, telling Telling) error {
	t := telling.record
	var l activityLedger
	if found, err := o.settings.Setting(ctx, t.Key, &l); err != nil || !found {
		return err
	}
	_, err := o.updateActivity(ctx, t.Key, func(l *activityLedger) {
		maps.DeleteFunc(l.Told[t.To], func(_ string, told time.Time) bool { return told.Equal(t.At) || told.Equal(l.Taken) })
		if l.Open != nil && l.Open.At.Equal(t.At) && l.Open.Owner == t.To {
			l.release(t.To)
		}
	})
	return err
}

// release lets go of the open notice, which to was not told of. In the ledger of a commit it stays for the next task, as
// its item is filed. A supervisor, who has no other, may hear of the failure another way before it is told again.
func (l *activityLedger) release(to string) {
	if to == "" {
		l.Open = nil
		return
	}
	l.Open.Handed, l.Open.Owner = false, ""
}

// PassActivity records that every check of the commit was seen passing at at. first: also when no failure of it is known
// yet, because another task may still hold one it saw before. unsure: no look saw it.
func (o Outbox) PassActivity(ctx context.Context, key string, at time.Time, first, unsure bool) error {
	var l activityLedger
	if found, err := o.settings.Setting(ctx, key, &l); err != nil || !found && !first || !at.After(l.Passed) {
		return err
	}
	_, err := o.updateActivity(ctx, key, func(l *activityLedger) {
		if at.After(l.Passed) {
			l.Passed, l.Unsure = at, unsure
		}
	})
	return err
}

// ActivityStands reports whether the notice of at about checks may still go out. known is false for a commit with no
// ledger, whose messages an earlier version sent.
func (o Outbox) ActivityStands(ctx context.Context, key string, at time.Time, checks []string) (stands, known bool, err error) {
	var l activityLedger
	known, err = o.settings.Setting(ctx, key, &l)
	return known && l.stands(at, checks), known, err
}

// HandedActivity is the handed over notice that covers checks, which can absorb a late mirror: its task and its row.
func (o Outbox) HandedActivity(ctx context.Context, key string, checks []string) (owner, row string) {
	var l activityLedger
	if _, err := o.settings.Setting(ctx, key, &l); err != nil || !l.current() || !l.Open.Handed || !l.covers(l.told(nil), checks) {
		return "", ""
	}
	return l.Open.Owner, l.Open.Row
}

func (o Outbox) updateActivity(ctx context.Context, key string, change func(*activityLedger)) (l activityLedger, err error) {
	raw, err := o.settings.UpdateSetting(ctx, key, func(raw json.RawMessage) (json.RawMessage, error) {
		var cur activityLedger
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &cur); err != nil {
				return nil, err
			}
		}
		change(&cur)
		return json.Marshal(cur)
	})
	if err != nil {
		return l, err
	}
	return l, json.Unmarshal(raw, &l)
}
