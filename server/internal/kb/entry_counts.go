package kb

import "context"

// EntryCounts is len(List(kind, "")) for every kind the knowledge-base overview counts, without building, copying or
// ranking the entries: chats through the scalar facts index (one stat each), people and projects through the entry
// index, documents, meetings and events through the item metadata cache with List's own filters (titled, and a
// meeting folded into its recording's once). Topics and recordings keep List's path; they are few.
func (e *Engine) EntryCounts(ctx context.Context) (map[string]int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	out := map[string]int{}
	for _, kind := range []string{KindProject, KindPerson} {
		rows, err := e.indexedEntries(ctx, kind)
		if err != nil {
			return nil, err
		}
		out[kind] = len(rows)
	}
	ids, err := e.Store.entityIDs(KindChat)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if _, ok := e.Store.chatFacts(id); ok {
			out[KindChat]++
		}
	}
	for _, kind := range []string{KindDoc, KindMeeting, KindEvent} {
		items, err := e.Store.ItemsContext(ctx, kind)
		if err != nil {
			return nil, err
		}
		var fold meetingFold
		if kind == KindMeeting {
			fold = e.meetingFold(items)
		}
		n := 0
		for _, it := range items {
			if it.Title != "" && !fold.folds(it.ID) {
				n++
			}
		}
		out[kind] = n
	}
	for _, kind := range []string{KindTopic, KindRecording} {
		rows, err := e.ListContext(ctx, kind, "")
		if err != nil {
			return nil, err
		}
		out[kind] = len(rows)
	}
	return out, ctx.Err()
}
