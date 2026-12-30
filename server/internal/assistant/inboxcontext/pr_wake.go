package inboxcontext

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
)

type receiptStore interface {
	Setting(context.Context, string, any) (bool, error)
	PutSetting(context.Context, string, any) error
}

func receiptKey(kind, identity string) string {
	return fmt.Sprintf("inbox.%s.%x", kind, sha256.Sum256([]byte(identity)))
}

// PublishSynthetic serializes with other Inbox rounds at the caller. A failed
// save leaves the event eligible for the existing status-claim retry.
func PublishSynthetic(ctx context.Context, st receiptStore, identity, base string, thing connector.InboxThing, save func(connector.InboxThing) error) (bool, error) {
	if st == nil {
		return false, fmt.Errorf("synthetic Inbox item requires persistent storage")
	}
	key := receiptKey(thing.Kind, identity)
	var receipt time.Time
	if _, err := st.Setting(ctx, key, &receipt); err != nil {
		return false, err
	}
	if thing.Kind == "review_conflict" {
		ok, err := prepareConflict(ctx, st, key, base, receipt, &thing)
		if err != nil || !ok {
			return false, err
		}
	} else if !receipt.IsZero() {
		return false, nil
	}
	if err := save(thing); err != nil {
		return false, err
	}
	if err := st.PutSetting(ctx, key, thing.At); err != nil {
		return false, err
	}
	return true, nil
}

// A clean observation is only a candidate. A suppressed cursor records a
// different fact: this scoped event never got a delivery attempt.
type conflictEvidence struct {
	CleanAt       time.Time
	CanceledAt    time.Time `json:",omitzero"`
	Base          string
	SkippedCursor string
	SkippedAt     time.Time
}

func cursorSuffix(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return "@" + at.UTC().Format(time.RFC3339Nano)
}

// The caller serializes observations, suppression and publication under the
// Inbox round lock. Persist the new identity before saving the row so retries
// after a partial write use exactly the same thread and cursor.
func prepareConflict(ctx context.Context, st receiptStore, key, base string, receipt time.Time, thing *connector.InboxThing) (bool, error) {
	var start time.Time
	if _, err := st.Setting(ctx, key+".resolved", &start); err != nil {
		return false, err
	}
	if thing.At.Before(start) || !thing.At.After(receipt) {
		return false, nil
	}
	if !receipt.IsZero() && !start.After(receipt) {
		var e conflictEvidence
		if _, err := st.Setting(ctx, key+".evidence", &e); err != nil {
			return false, err
		}
		unsent := e.SkippedCursor == thing.Last+cursorSuffix(start) && thing.At.After(e.SkippedAt)
		clean := e.CleanAt.After(receipt) && thing.At.After(e.CleanAt)
		if !unsent && (!clean || base == "" || base == e.Base) {
			if clean {
				// Keep the conflict time so a late clean report cannot revive the candidate.
				e.CanceledAt = thing.At
				e.CleanAt, e.Base = time.Time{}, ""
				return false, st.PutSetting(ctx, key+".evidence", e)
			}
			return false, nil
		}
		start = thing.At
		if err := st.PutSetting(ctx, key+".resolved", start); err != nil {
			return false, err
		}
	}
	suffix := cursorSuffix(start)
	thing.Thread += suffix
	thing.Last += suffix
	return true, nil
}

func ObserveClean(ctx context.Context, st receiptStore, url, head, base string, at time.Time) error {
	if st == nil || at.IsZero() || base == "" {
		return nil
	}
	_, link, err := repository.ParseTaskLink(url)
	if err != nil || link.Kind != "pull_request" {
		return nil
	}
	key := receiptKey("review_conflict", link.CanonicalURL+"\n"+head)
	var receipt time.Time
	if _, err := st.Setting(ctx, key, &receipt); err != nil || receipt.IsZero() || !at.After(receipt) {
		return err
	}
	var e conflictEvidence
	if _, err := st.Setting(ctx, key+".evidence", &e); err != nil || !at.After(e.CleanAt) || !at.After(e.CanceledAt) {
		return err
	}
	if e.Base == base && e.CleanAt.After(receipt) {
		return nil
	}
	e.Base, e.CleanAt = base, at
	return st.PutSetting(ctx, key+".evidence", e)
}

// Remember a stale, unattempted scoped conflict before the worker completes
// its durable job. Returning an error leaves that job available for retry.
func RememberSuppression(ctx context.Context, st receiptStore, work assistantwire.ExternalInboxWork, kind, url, head string, checked time.Time) error {
	if kind != "review_conflict" {
		return nil
	}
	if st == nil || work.WatchOnly || work.Plan != nil && work.Plan.Owner != nil && (work.Plan.Owner.Tried || work.Plan.Owner.Delivered) {
		return nil
	}
	key := receiptKey("review_conflict", url+"\n"+head)
	var e conflictEvidence
	if _, err := st.Setting(ctx, key+".evidence", &e); err != nil {
		return err
	}
	if e.SkippedCursor == work.Cursor || e.SkippedAt.After(checked) {
		return nil
	}
	e.SkippedCursor, e.SkippedAt = work.Cursor, checked
	return st.PutSetting(ctx, key+".evidence", e)
}

type syntheticPublisher func(context.Context, string, string, string, connector.InboxThing) (bool, error)

func PublishConflict(ctx context.Context, lang i18n.Lang, url, title, head, base string, at time.Time, publish syntheticPublisher) error {
	id, link, err := repository.ParseTaskLink(url)
	if err != nil || link.Kind != "pull_request" {
		return nil
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	_, err = publish(ctx, id.Provider, link.CanonicalURL+"\n"+head, base, ReviewConflict(lang, link.CanonicalURL, id.Path, title, head, base, at))
	return err
}

// LatestPR combines only the newest observations. Equal-time disagreements
// cannot establish staleness, regardless of task iteration order.
type LatestPR struct {
	state, head                string
	clean, conflict, ambiguous bool
	checked                    time.Time
}

func (p *LatestPR) Observe(state, head string, clean, conflict bool, at time.Time) {
	if at.IsZero() || at.Before(p.checked) {
		return
	}
	if at.Equal(p.checked) {
		p.ambiguous = p.ambiguous || state != p.state || head != p.head || clean != p.clean || conflict != p.conflict
		return
	}
	*p = LatestPR{state: state, head: head, clean: clean, conflict: conflict, checked: at}
}

func (p LatestPR) Stale(ctx context.Context, st receiptStore, kind, url, head string, at time.Time) bool {
	// A conflict observation can identify a newer head even without a PR state.
	if kind == "review_conflict" && p.state == "" && p.conflict && p.checked.After(at) {
		p.state = "open"
	}
	return !p.ambiguous && StalePRWake(ctx, st, kind, url, head, at, p.state, p.head, p.clean && !p.conflict, p.checked)
}

// A newer observation supersedes an old event. An older snapshot cannot
// disprove a new notification, even when the head differs.
func StalePRWake(ctx context.Context, st receiptStore, kind, url, head string, at time.Time, state, currentHead string, clean bool, checked time.Time) bool {
	if head == "" || at.IsZero() || kind != "review_conflict" && kind != DeploymentSkipKind {
		return false
	}
	if !checked.Before(at) {
		if state == "closed" || state == "merged" {
			return true
		}
		if state == "open" && currentHead != "" && (!strings.EqualFold(head, currentHead) || kind == "review_conflict" && clean) {
			return true
		}
	}
	if kind == "review_conflict" && st != nil {
		var resolved time.Time
		_, err := st.Setting(ctx, receiptKey(kind, url+"\n"+head)+".resolved", &resolved)
		return err == nil && resolved.After(at)
	}
	return false
}

func PublishDeploymentSkip(ctx context.Context, f assistantwire.DeploymentFailure, now time.Time, lang i18n.Lang, source string, publish syntheticPublisher) (string, error) {
	identityKey, thing, err := DeploymentSkip(f, now, lang)
	if err != nil {
		return "", err
	}
	added, err := publish(ctx, source, identityKey, "", thing)
	if err != nil {
		return "", err
	}
	if added {
		return "inbox_recorded", nil
	}
	return "inbox_duplicate", nil
}
