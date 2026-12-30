package syncrun

import (
	"hash/fnv"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/extensions/lark/internal/wire"
	"github.com/nwverse/persona/server/extensions/lark/larkauth"
	"github.com/nwverse/persona/server/extensions/lark/syncalgo"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
)

type (
	State          = wire.State
	UnreadableChat = wire.UnreadableChat
	Account        = wire.Account
	Report         = wire.Report
)

const (
	// NamesVersion is the one-time idempotent repair of senders without a name: v1 resolved contact/v3 names for
	// pre-#15486 rows; v2 adds chat-member, p2p chat-info, and message-carried fallbacks (plus unnamed DM chat name
	// repair) for personal/external tenants where contact/v3 misses; v3 reads a large group's member list on demand past
	// the old 20-page cap, and names members who left the group from the binding's name book and from @mentions around
	// their messages.
	NamesVersion = 3
	// LinksVersion is the one-time idempotent repair that scans already-synced chat messages and enqueues cloud document
	// and wiki links whose body the index misses.
	LinksVersion = 1

	IMEvery      = 15 * time.Minute    // from the start of one chat run to the next, for an account that reads chats
	PartialNext  = time.Hour           // the next run after a partial or rate-limited one
	Backfill     = 30 * 24 * time.Hour // how far back an account's first run reads
	FullBudget   = 20 * time.Minute    // one full run's budget: what is left is read next time
	IMBudget     = 5 * time.Minute     // one chat run's
	OutboxKeep   = 30 * 24 * time.Hour // how long outbox rows are kept
	PruneEvery   = 24 * time.Hour
	ParallelRuns = 4 // accounts read at once, at most

	HealthNeedsReauth = wire.HealthNeedsReauth // no run until the owner authorizes again

	StepRun = "run" // Report's step of the run as a whole

	failSoon            = 15 * time.Minute // the retry after one of the first failed runs
	imEarly             = time.Minute      // how long before it is due a chat run may start (IMDue)
	unreadableChatsMost = 50
	errorMost           = 300 // bytes of State's texts
)

// failBackoff is the wait after the third, fourth and later consecutive failed runs (an account's circuit).
var failBackoff = [...]time.Duration{time.Hour, 6 * time.Hour, 24 * time.Hour}

// NewFailure is the failure a text tells of (State.LastError).
func NewFailure(detail string) Failure { return wire.NewFailure(detail) }

// Reauthorized makes an account the owner has just authorized due at once, with nothing held against it. The repairs
// already done stay done.
func Reauthorized(st *State, now time.Time) {
	st.Health, st.LastError, st.Failures, st.SkippedScopes = wire.HealthOK, Failure{}, 0, nil
	st.NextRunAt, st.NextIMRunAt = now, now
}

// NextSlot is an account's next daily run after now: hour o'clock in now's time zone, at a minute of its own
// (spread from its key, so accounts do not all start at once).
func NextSlot(now time.Time, hour int, key string) time.Time {
	f := fnv.New32a()
	_, _ = f.Write([]byte(key))
	minute := int(f.Sum32() % 60)
	slot := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, now.Location())
	for !slot.After(now) {
		slot = slot.AddDate(0, 0, 1)
	}
	return slot
}

// Due says whether an account that can be read is due for a full daily run at now.
func Due(st State, now time.Time) bool {
	return st.Health != wire.HealthNeedsReauth && !now.Before(st.NextRunAt)
}

// IMDue says whether an account that reads chats is due for a chat run at now. Only one that has completed a full run
// takes part; the waits after a failure or a rate limit are respected. A run due within imEarly counts: each run starts
// a moment after the look of the scheduler that found it due, so the look IMEvery later would come just too early.
func IMDue(st State, now time.Time) bool {
	switch {
	case st.Health == wire.HealthNeedsReauth, st.LastRunAt.IsZero():
		return false
	case !st.NextIMRunAt.IsZero():
		return !now.Add(imEarly).Before(st.NextIMRunAt)
	default:
		return st.Failures == 0 && !now.Before(st.LastRunAt.Add(IMEvery))
	}
}

// Finish keeps in st how a run in mode went: its health, last error, counts and when the account runs next. A failed run
// (an error before the hand-over, or the hand-over itself) counts towards the account's circuit. Chat runs move
// NextIMRunAt without disturbing the daily full run's NextRunAt; one that was partial only because a large chat hit its
// budget or cap while still making progress keeps the 15-minute cadence instead of backing off for an hour.
func Finish(st *State, a Account, mode string, now time.Time, out Outcome) Report {
	imOnly := mode == syncread.ModeIM
	res := out.Result
	if imOnly {
		st.LastIMRunAt = now
	} else {
		st.LastRunAt = now
	}
	if out.NamesDone {
		st.BackfillVersion = max(st.BackfillVersion, NamesVersion)
	}
	if out.LinksDone {
		st.LinksBackfillVersion = max(st.LinksBackfillVersion, LinksVersion)
	}
	if out.NamesRan {
		st.NamesWarning = cutText(out.NamesWarning)
		if out.NamesDone {
			st.NamesRounds = 0
		} else {
			st.NamesRounds++
		}
	}
	if slices.ContainsFunc(res.Errors, func(e syncread.ResourceError) bool {
		return e.Resource == syncread.SenderNamesCursor && e.Kind == syncread.ErrKindScope
	}) {
		// New unnamed messages can arrive after an earlier repair completed. Keep those eligible for repair when the
		// owner restores contact access, not just pre-upgrade messages.
		st.BackfillVersion = 0
	}
	errs, skipped := splitScopeGaps(a, res.Errors)
	errs, unreadable := splitUnreadable(errs)
	health, text, failed := wire.HealthOK, "", out.Err != nil || out.CommitErr != nil
	switch {
	case out.Err != nil:
		health, text = healthOf(errorKind(out.Err)), detail(out.Err)
	case out.CommitErr != nil:
		health, text = wire.HealthFailing, detail(out.CommitErr)
	case len(errs) > 0:
		var worst syncread.ErrorKind
		for _, e := range errs {
			if severityOf(e.Kind) > severityOf(worst) {
				worst = e.Kind
				text = strings.TrimSpace(e.Resource + " " + string(e.Kind) + " " + e.Detail)
			}
		}
		health = healthOf(worst)
	}
	if st.Health == wire.HealthNeedsReauth && out.Err != nil && health != wire.HealthNeedsReauth {
		health, text = wire.HealthNeedsReauth, larkauth.PreserveReauthError(st.LastError.Detail, text, out.Err)
	}
	report := Report{Health: health}
	if failed {
		report.Failed = []string{StepRun}
	} else {
		report.Completed = append([]string{StepRun}, res.Completed...)
		for _, e := range errs {
			report.Failed = append(report.Failed, e.Resource)
		}
	}
	if !imOnly || health != wire.HealthOK || st.Health != wire.HealthScopeMissing {
		// A chat run leaves a full run's missing scope (Drive or Wiki, say) until the next full run clears it.
		st.Health, st.LastError = health, NewFailure(cutText(text))
	}
	if !failed {
		if imOnly {
			// A chat run never walks Drive or Wiki, so it keeps a full run's skipped scopes until the next full run clears them.
			st.SkippedScopes = mergeSkippedScopes(a.Tier, st.SkippedScopes, skipped)
		} else {
			st.SkippedScopes = skipped
		}
		st.UnreadableChats = mergeUnreadableChats(st.UnreadableChats, unreadable, res.Cursors)
		if found := len(res.Messages) > 0 || len(res.Docs) > 0; !imOnly || found {
			st.LastRunAt = now
			st.LastMessages, st.LastDocs = len(res.Messages), len(res.Docs)
		}
	}
	schedule(st, a, imOnly, failed, health, now, out)
	return report
}

func schedule(st *State, a Account, imOnly, failed bool, health string, now time.Time, out Outcome) {
	if !failed {
		st.Failures = 0
	}
	// A full run sets both: the chat run after it waits as long, unless there is news to fetch sooner.
	both := func(wait time.Duration) {
		st.NextIMRunAt = now.Add(wait)
		if !imOnly {
			st.NextRunAt = st.NextIMRunAt
		}
	}
	// Chat runs start IMEvery apart, so the time this one took is part of the wait. After a full run the wait is whole.
	nextIM := now.Add(IMEvery)
	if imOnly && !out.Started.IsZero() {
		nextIM = now.Add(max(0, IMEvery-now.Sub(out.Started)))
	}
	switch {
	case failed:
		st.Failures++
		wait := failSoon
		if st.Failures >= 3 {
			wait = failBackoff[min(st.Failures-3, len(failBackoff)-1)]
		}
		both(wait)
	case health == wire.HealthRateLimited:
		both(PartialNext)
	case out.Result.Partial:
		both(PartialNext)
		if out.Progress && (health == wire.HealthOK || imOnly && health != wire.HealthScopeMissing) {
			st.NextIMRunAt = nextIM // a backlog can take many full runs: new messages do not wait for it
		}
	case imOnly && health == wire.HealthScopeMissing:
		st.NextIMRunAt = now.Add(PartialNext)
	default:
		st.NextIMRunAt = nextIM
		if !imOnly {
			st.NextRunAt = NextSlot(now, a.Hour, a.Key)
		}
	}
}

func cutText(s string) string {
	if len(s) <= errorMost {
		return s
	}
	n := errorMost
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// splitScopeGaps separates a run's scope gaps (one kind of document refused for a missing scope, isScopeGap) from its
// errors: the gaps become the tier's scopes they name, in tier order, and never reach the account's health. A gap
// naming no scope of the tier stays an error, so a refusal is never dropped unexplained.
func splitScopeGaps(a Account, all []syncread.ResourceError) (errs []syncread.ResourceError, skipped []string) {
	named := map[string]bool{}
	for _, e := range all {
		if syncread.IsScopeGap(e) {
			if found := syncalgo.MissingScopesFromError(a.Tier, e.Detail, a.GrantedScopes); len(found) > 0 {
				for _, sc := range found {
					named[sc] = true
				}
				continue
			}
		}
		errs = append(errs, e)
	}
	for _, sc := range syncalgo.ScopesFor(a.Tier) {
		if named[sc] {
			skipped = append(skipped, sc)
		}
	}
	return errs, skipped
}

// mergeSkippedScopes combines previously recorded skipped scopes with any gaps seen during an IM-only run,
// returning canonical deduplicated scopes ordered by ScopesFor(tier).
func mergeSkippedScopes(tier string, prev, found []string) []string {
	if len(prev) == 0 && len(found) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(prev)+len(found))
	for _, sc := range prev {
		seen[sc] = true
	}
	for _, sc := range found {
		seen[sc] = true
	}
	var out []string
	for _, sc := range syncalgo.ScopesFor(tier) {
		if seen[sc] {
			out = append(out, sc)
		}
	}
	return out
}

// splitUnreadable separates a run's unreadable resources (ErrKindUnreadable: content the platform never hands out,
// such as a group chat in restricted mode) from its errors: they are skipped, not failed, so they never reach the
// account's health.
func splitUnreadable(all []syncread.ResourceError) (errs, unreadable []syncread.ResourceError) {
	for _, e := range all {
		if e.Kind == syncread.ErrKindUnreadable {
			unreadable = append(unreadable, e)
			continue
		}
		errs = append(errs, e)
	}
	return errs, unreadable
}

// mergeUnreadableChats is a account's UnreadableChats after a run: the chats it found unreadable join (or refresh their
// name), and a chat the run read (its cursor moved) leaves. Chats a run did not reach (budget, IM rotation) stay. The
// list keeps the latest unreadableChatsMost.
func mergeUnreadableChats(prev []UnreadableChat, found []syncread.ResourceError, cursors map[string]string) []UnreadableChat {
	var out []UnreadableChat
	for _, c := range prev {
		if _, read := cursors[syncread.ChatResourceStem+string(c.ChatID)]; !read {
			out = append(out, c)
		}
	}
	for _, e := range found {
		id, ok := strings.CutPrefix(e.Resource, syncread.ChatResourceStem)
		if !ok || id == "" {
			continue
		}
		c := UnreadableChat{ChatID: syncread.ChatID(id), Name: e.Name}
		if i := slices.IndexFunc(out, func(o UnreadableChat) bool { return o.ChatID == c.ChatID }); i >= 0 {
			if c.Name == "" {
				c.Name = out[i].Name
			}
			out = slices.Delete(out, i, i+1)
		}
		out = append(out, c)
	}
	if len(out) > unreadableChatsMost {
		out = out[len(out)-unreadableChatsMost:]
	}
	return out
}

// healthOf is the health an error kind leaves an account in.
func healthOf(kind syncread.ErrorKind) string {
	switch kind {
	case "":
		return wire.HealthOK
	case syncread.ErrKindAuth, syncread.ErrKindInvalidGrant:
		return wire.HealthNeedsReauth
	case syncread.ErrKindScope:
		return wire.HealthScopeMissing
	case syncread.ErrKindRateLimited:
		return wire.HealthRateLimited
	default:
		return wire.HealthFailing
	}
}

// severityOf orders error kinds by what the owner must do about them: authorize again, then approve a scope,
// then wait.
func severityOf(kind syncread.ErrorKind) int {
	switch kind {
	case "":
		return 0
	case syncread.ErrKindAuth, syncread.ErrKindInvalidGrant:
		return 4
	case syncread.ErrKindScope:
		return 3
	case syncread.ErrKindRateLimited:
		return 1
	default:
		return 2
	}
}
