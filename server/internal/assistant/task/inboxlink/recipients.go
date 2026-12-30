package inboxlink

import (
	"slices"
	"time"
)

// Recipients keeps the normal single-owner precedence. Two independently
// registered objects can identify two tasks. A shared object, chat or wait
// with ambiguous ownership is never authority to broadcast a notification.
func (x *ForwardIndex) Recipients(it Subject, since func(string) time.Time) []ForwardMatch {
	if !it.Open() {
		m, ok, ambiguous := x.MatchWait(it)
		if !ok || ambiguous || it.At().IsZero() || it.At().Before(since(m.taskID)) {
			return nil
		}
		return []ForwardMatch{m.WithWait()}
	}
	if m, ok := x.Match(it, since); ok {
		return []ForwardMatch{m}
	}
	prs, own := it.PRs()
	if own || it.Kind() == "review_conflict" {
		return nil
	}
	var out []ForwardMatch
	for _, url := range append(it.SourceLinks(), prs...) {
		m, ok, ambiguous := x.matchCandidates([]string{url}, x.registered, MatchLink)
		if ambiguous {
			return nil
		}
		if ok && !slices.ContainsFunc(out, func(other ForwardMatch) bool { return other.taskID == m.taskID }) {
			out = append(out, m)
		}
	}
	return out
}

func (m ForwardMatch) Delivered(it Subject) bool {
	tf, was := it.Forwarded()
	return was && tf.TodoID == m.taskID && Terminal(tf.Status) && (it.Last() == "" || tf.Last == "" || tf.Last == it.Last())
}
