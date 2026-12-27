package syncrun

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/extensions/lark/internal/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
)

// backfillSenderNames performs a one-time, idempotent sender-name and unnamed-DM backfill for chat messages
// that landed in the outbox and knowledge base with empty SenderName or empty DM Chat.Name (e.g. pre-#15486 rows, or
// personal/external tenants where contact/v3 cannot see external users). It scans chat outbox rows in sequence order,
// skips messages/DMs already repaired by a newer row, restricts lookups to rows owned by binding.Key (verified through
// lark_sync_index for multi-tenant isolation), resolves sender and p2p chat names via ChatNameResolver (with chat
// members, chat info, and message-carried fallbacks) or legacy NameResolver, updates im:p2p_chats cursors when DM
// names are learned, and emits repair chat batches so kb.Engine.Ingest updates lines, Person.Name, and DM Chat.Name
// in place. done is true when the binding can be marked at backfillVersion.
//
// It runs in rounds (one per sync run until done): each round's lookups have their own budget (namesBudget,
// apart from the run's), stop where the budget runs out, and save how far they got
// (syncread.SenderNamesProgressCursor, progress is its stored value) together with the names learned (the name
// book), so the next round resumes instead of starting over.
func (r *run) backfillSenderNames(ctx context.Context, nameBook, progress string) (repairedChats int, done bool, repairErr error) {
	type candidate struct {
		chat SourceChat
		msg  history.SourceMessage
	}
	type dmCandidate struct {
		chat        SourceChat
		sampleMsgID string
	}
	candidates := map[string]candidate{}
	var order []string
	unnamedDMs := map[syncread.ChatID]dmCandidate{}
	var dmOrder []syncread.ChatID
	var after int64
	for {
		rows, err := r.env.Store.OutboxAfter(ctx, Chat, after, 100)
		if err != nil {
			r.logf("sender-name backfill scan: %v", err)
			return 0, false, err
		}
		for _, row := range rows {
			after = row.Seq
			var cb ChatBatch
			if err := json.Unmarshal(row.Payload, &cb); err != nil {
				continue
			}
			if cb.Chat.Kind == wire.ConversationDM && cb.Chat.ID != "" {
				if strings.TrimSpace(cb.Chat.Name) != "" {
					delete(unnamedDMs, cb.Chat.ID)
				} else {
					dc, exists := unnamedDMs[cb.Chat.ID]
					if !exists {
						dmOrder = append(dmOrder, cb.Chat.ID)
						dc.chat = cb.Chat
					}
					if dc.sampleMsgID == "" {
						for _, m := range cb.Messages {
							if m.ID != "" {
								dc.sampleMsgID = m.ID
								break
							}
						}
					}
					unnamedDMs[cb.Chat.ID] = dc
				}
			}
			for _, m := range cb.Messages {
				if m.ID == "" || m.Mine {
					continue
				}
				if strings.TrimSpace(m.SenderName) != "" {
					delete(candidates, m.ID)
					continue
				}
				if m.SenderID == "" {
					continue
				}
				// Skip bot/app senders in group/topic chats (contact/v3 and chat/members omit bots); keep bot
				// senders in 1-on-1 DMs because GET /chats/:chat_id can name them.
				if strings.HasPrefix(m.SenderID, "cli_") && cb.Chat.Kind != wire.ConversationDM {
					continue
				}
				if _, exists := candidates[m.ID]; !exists {
					order = append(order, m.ID)
				}
				candidates[m.ID] = candidate{chat: cb.Chat, msg: m}
			}
		}
		if len(rows) < 100 {
			break
		}
	}
	if len(candidates) == 0 && len(unnamedDMs) == 0 {
		return 0, true, nil
	}

	keySet := map[string]bool{}
	var keys []string
	var ids []string
	for _, id := range order {
		if _, ok := candidates[id]; ok {
			ids = append(ids, id)
			k := syncread.KeyMessage + id
			if !keySet[k] {
				keySet[k] = true
				keys = append(keys, k)
			}
		}
	}
	var dmIDs []syncread.ChatID
	for _, cid := range dmOrder {
		if dc, ok := unnamedDMs[cid]; ok {
			dmIDs = append(dmIDs, cid)
			if dc.sampleMsgID != "" {
				k := syncread.KeyMessage + dc.sampleMsgID
				if !keySet[k] {
					keySet[k] = true
					keys = append(keys, k)
				}
			}
		}
	}
	indexMap := map[string]syncread.IndexRecord{}
	for start := 0; start < len(keys); start += 100 {
		end := min(start+100, len(keys))
		got, err := r.env.Store.Index(ctx, keys[start:end])
		if err != nil {
			r.logf("sender-name backfill index: %v", err)
			return 0, false, err
		}
		for k, v := range got {
			indexMap[k] = v
		}
	}
	isOwned := func(msgID string) bool {
		if msgID != "" {
			if rec, exists := indexMap[syncread.KeyMessage+msgID]; exists {
				return slices.ContainsFunc(rec.Sources, func(s syncread.SourceRef) bool { return s.Binding == r.job.Binding.Key })
			}
		}
		return r.job.OnlyChatReader
	}

	owned := map[string]candidate{}
	var ownedOrder []string
	for _, id := range ids {
		if isOwned(id) {
			owned[id] = candidates[id]
			ownedOrder = append(ownedOrder, id)
		}
	}
	ownedDMs := map[syncread.ChatID]SourceChat{}
	var ownedDMOrder []syncread.ChatID
	for _, cid := range dmIDs {
		dc := unnamedDMs[cid]
		if isOwned(dc.sampleMsgID) {
			ownedDMs[cid] = dc.chat
			ownedDMOrder = append(ownedDMOrder, cid)
		}
	}
	if len(owned) == 0 && len(ownedDMs) == 0 {
		return 0, true, nil
	}

	uniqueSenders := map[string]bool{}
	var openIDs []string
	chatSenderSets := map[syncread.ChatID]map[string]bool{}
	sampleMessages := map[string]string{}
	sampleTimes := map[string]time.Time{}
	sampleChats := map[string]string{}
	for _, id := range ownedOrder {
		c := owned[id]
		sid := c.msg.SenderID
		if !strings.HasPrefix(sid, "cli_") && !uniqueSenders[sid] {
			uniqueSenders[sid] = true
			openIDs = append(openIDs, sid)
		}
		if c.chat.ID != "" {
			if chatSenderSets[c.chat.ID] == nil {
				chatSenderSets[c.chat.ID] = map[string]bool{}
			}
			chatSenderSets[c.chat.ID][sid] = true
		}
		if sampleMessages[sid] == "" {
			sampleMessages[sid] = id
			sampleTimes[sid] = c.msg.At
			sampleChats[sid] = string(c.chat.ID)
		}
	}
	slices.Sort(openIDs)
	chatSenders := make(map[string][]string, len(chatSenderSets))
	for cid, set := range chatSenderSets {
		list := make([]string, 0, len(set))
		for sid := range set {
			list = append(list, sid)
		}
		slices.Sort(list)
		chatSenders[string(cid)] = list
	}
	p2pChatIDs := slices.Clone(ownedDMOrder)
	slices.Sort(p2pChatIDs)

	typedOpenIDs := make([]syncread.OpenID, len(openIDs))
	for i, id := range openIDs {
		typedOpenIDs[i] = syncread.OpenID(id)
	}

	resolveBinding := r.job.Binding
	resolveBinding.Budget = namesBudget
	req := syncread.NameResolveRequest{
		OpenIDs:        typedOpenIDs,
		ChatSenders:    chatSenders,
		P2PChatIDs:     p2pChatIDs,
		SampleMessages: sampleMessages,
		SampleTimes:    sampleTimes,
		SampleChats:    sampleChats,
		NameBook:       nameBook,
		Progress:       progress,
	}
	res, err := r.env.Reader.ResolveNamesWithFallback(ctx, resolveBinding, r.token, req)
	if errorKind(err) == syncread.ErrKindAuth && ctx.Err() == nil {
		if refused := r.handed(); refused != "" && r.env.Refresh(ctx, refused) == nil {
			res, err = r.env.Reader.ResolveNamesWithFallback(ctx, resolveBinding, r.token, req)
		}
	}
	if err != nil {
		r.logf("sender-name backfill resolve: %v", err)
	} else if res.Partial {
		r.logf("sender-name backfill round ran out of its budget; the next round resumes")
	}
	// Complete when every lookup was tried without an error (unresolvable users included) and the round was not cut
	// short by its budget.
	complete := err == nil && !res.Partial
	// What the round learned is kept whatever happened to it: the progress and the name book.
	var cursorUpdates map[string]string
	if res.Progress != progress {
		cursorUpdates = map[string]string{syncread.SenderNamesProgressCursor: res.Progress}
	}
	if res.NameBook != "" && res.NameBook != nameBook {
		if cursorUpdates == nil {
			cursorUpdates = map[string]string{}
		}
		cursorUpdates[syncread.SenderNamesCursor] = res.NameBook
	}
	if len(res.UserNames) == 0 && len(res.P2PChatNames) == 0 {
		if len(cursorUpdates) > 0 {
			cerr := r.env.Store.Commit(ctx, cursorUpdates, nil, nil)
			if cerr != nil {
				r.logf("sender-name backfill progress: %v", cerr)
				return 0, false, cerr
			}
		}
		return 0, complete, err
	}

	byChat := map[syncread.ChatID]*ChatBatch{}
	var chatOrder []syncread.ChatID
	resolvedDMNames := map[syncread.ChatID]string{}
	for _, id := range ownedOrder {
		c := owned[id]
		name := strings.TrimSpace(res.UserNames[c.msg.SenderID])
		if name == "" && c.chat.Kind == wire.ConversationDM {
			name = strings.TrimSpace(res.P2PChatNames[string(c.chat.ID)])
		}
		if name == "" {
			continue
		}
		cb := byChat[c.chat.ID]
		if cb == nil {
			chatCopy := c.chat
			cb = &ChatBatch{Chat: chatCopy}
			byChat[c.chat.ID] = cb
			chatOrder = append(chatOrder, c.chat.ID)
		}
		msgCopy := c.msg
		msgCopy.SenderName = name
		if cb.Chat.Kind == wire.ConversationDM && cb.Chat.Name == "" && !msgCopy.Mine {
			peer := strings.TrimSpace(res.P2PChatNames[string(c.chat.ID)])
			if peer == "" {
				peer = name
			}
			cb.Chat.Name = peer
			resolvedDMNames[c.chat.ID] = peer
		}
		cb.Messages = append(cb.Messages, msgCopy)
	}
	for _, cid := range ownedDMOrder {
		peer := strings.TrimSpace(res.P2PChatNames[string(cid)])
		if peer == "" {
			continue
		}
		resolvedDMNames[cid] = peer
		if cb := byChat[cid]; cb != nil {
			if cb.Chat.Name == "" {
				cb.Chat.Name = peer
			}
			continue
		}
		chatCopy := ownedDMs[cid]
		chatCopy.Name = peer
		byChat[cid] = &ChatBatch{Chat: chatCopy}
		chatOrder = append(chatOrder, cid)
	}
	var repairRows []Row
	for _, cid := range chatOrder {
		cb := byChat[cid]
		slices.SortStableFunc(cb.Messages, func(x, y history.SourceMessage) int { return x.At.Compare(y.At) })
		raw, merr := json.Marshal(cb)
		if merr != nil {
			continue
		}
		repairRows = append(repairRows, Row{Kind: Chat, CanonicalKey: "chat:" + string(cid), Payload: raw})
	}
	if len(resolvedDMNames) > 0 {
		if existingCursors, cerr := r.env.Store.Cursors(ctx); cerr == nil {
			const p2pKey = syncread.ResIM + ":p2p_chats"
			saved := map[syncread.ChatID]string{}
			if raw := strings.TrimSpace(existingCursors[p2pKey]); raw != "" {
				_ = json.Unmarshal([]byte(raw), &saved)
			}
			changed := false
			for cid, peer := range resolvedDMNames {
				if peer != "" && saved[cid] == "" {
					saved[cid] = peer
					changed = true
				}
			}
			if changed {
				if raw, merr := json.Marshal(saved); merr == nil {
					if cursorUpdates == nil {
						cursorUpdates = map[string]string{}
					}
					cursorUpdates[p2pKey] = string(raw)
				}
			}
		}
	}
	if len(repairRows) > 0 || len(cursorUpdates) > 0 {
		cerr := r.env.Store.Commit(ctx, cursorUpdates, nil, repairRows)
		if cerr != nil {
			r.logf("sender-name backfill commit: %v", cerr)
			return 0, false, cerr
		}
	}
	return len(repairRows), complete, err
}
