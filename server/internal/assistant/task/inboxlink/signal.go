package inboxlink

import (
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
)

// Look is the news of each of items, and the task it is linked to, without counting it as told.
func (l *Linker) Look(items []*record.InboxItem, linked map[*record.InboxItem]bool) (todos []string, news []News) {
	todos, news = make([]string, len(items)), make([]News, len(items))
	l.book.Step(func(*ledger.Step) {
		for i, it := range items {
			if a := it.Agent; a != nil {
				was, wasOf := a.Signaled()
				todos[i] = a.TodoID
				news[i], _ = NewsOf(it, linked[it])
				a.SignalUpTo(was, wasOf)
			}
		}
	})
	return todos, news
}

// Take counts the news looked at as told, and returns it by index: none for an item relinked or new meanwhile, or whose
// task cannot hear it (hears, by index and the item's open pull request, only reads), whose messages wait uncounted.
// forwarding: the forwarding ledger owns high-confidence delivery, and low confidence is a suggestion.
func (l *Linker) Take(items []*record.InboxItem, linked map[*record.InboxItem]bool, todos []string, looked []News, forwarding bool,
	hears func(i int, openPR string) bool) []News {
	news := make([]News, len(items))
	l.book.Step(func(*ledger.Step) {
		for i, it := range items {
			if it.Agent == nil || it.Agent.TodoID != todos[i] || !hears(i, OpenPR(it)) || looked[i].key != it.ID+"@"+it.Last {
				continue
			}
			if forwarding && it.Agent.TaskMatchOf != "" && it.Agent.TaskMatchOf == it.Last {
				continue
			}
			news[i], _ = NewsOf(it, linked[it])
		}
	})
	return news
}

// Untell counts news as not told after all, so that the next pass takes it: key and count are the news'.
func (l *Linker) Untell(id, key string, count int) {
	l.book.Step(func(b *ledger.Step) {
		if it := b.Item(id); it != nil && it.Agent != nil {
			if told, last := it.Agent.Signaled(); key == it.ID+"@"+last {
				it.Agent.SignalUpTo(max(told-count, 0), "")
			}
		}
	})
}

// OpenPROf is the open pull request of an open item linked to the task; false when it is that no more.
func (l *Linker) OpenPROf(id, todo string) (url string, ok bool) {
	l.book.Step(func(b *ledger.Step) {
		if it := b.Item(id); it != nil && !it.VisibilityExcluded && it.Open() && it.Agent != nil && it.Agent.TodoID == todo {
			url, ok = OpenPR(it), true
		}
	})
	return url, ok
}
