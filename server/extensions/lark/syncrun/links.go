package syncrun

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/syncalgo"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
)

// prepareDroppedLinksBackfill performs a one-time, read-only scan of already-synced chat outbox messages for
// binding.Key to recover cloud document and wiki links that were previously dropped when readLinkedDocs hit its run
// budget. Links whose canonical document key already has body content in lark_sync_index (or a synced wiki alias with
// body content in the doc outbox) are skipped; remaining links are merged into PendingLinksCursor as backfill entries
// without duplicating queued tokens or downgrading existing live entries. Nothing is committed here: the caller feeds
// the returned cursor into reader.Run and commits atomically with the run.
func (r *run) prepareDroppedLinksBackfill(ctx context.Context, cursors map[string]string) (updatedCursor string, done bool) {
	sites := syncread.BindingSites(r.job.Binding)
	type msgLinks struct {
		links []syncread.PendingLinkCandidate
	}
	byMsg := map[string]*msgLinks{}
	var msgOrder []string
	var after int64
	for {
		rows, err := r.env.Store.OutboxAfter(ctx, Chat, after, 100)
		if err != nil {
			r.logf("dropped-links backfill scan: %v", err)
			return "", false
		}
		for _, row := range rows {
			after = row.Seq
			var cb ChatBatch
			if err := json.Unmarshal(row.Payload, &cb); err != nil {
				continue
			}
			for _, m := range cb.Messages {
				if m.ID == "" || !strings.Contains(m.Text, "http") {
					continue
				}
				extracted := r.env.Reader.ExtractDocLinks(m.Text)
				if len(extracted) == 0 {
					continue
				}
				for i := range extracted {
					extracted[i].MessageAt = m.At
				}
				entry := byMsg[m.ID]
				if entry == nil {
					entry = &msgLinks{}
					byMsg[m.ID] = entry
					msgOrder = append(msgOrder, m.ID)
				}
				entry.links = append(entry.links, extracted...)
			}
		}
		if len(rows) < 100 {
			break
		}
	}
	if len(byMsg) == 0 {
		return "", true
	}

	msgKeys := make([]string, 0, len(msgOrder))
	for _, id := range msgOrder {
		msgKeys = append(msgKeys, syncread.KeyMessage+id)
	}
	msgIndex := map[string]syncread.IndexRecord{}
	for start := 0; start < len(msgKeys); start += 100 {
		end := min(start+100, len(msgKeys))
		got, err := r.env.Store.Index(ctx, msgKeys[start:end])
		if err != nil {
			r.logf("dropped-links backfill message index: %v", err)
			return "", false
		}
		for k, v := range got {
			msgIndex[k] = v
		}
	}

	byToken := map[string]syncread.PendingLinkCandidate{}
	var tokenOrder []string
	hasWiki := false
	for _, id := range msgOrder {
		rec, exists := msgIndex[syncread.KeyMessage+id]
		mine := false
		if exists {
			mine = slices.ContainsFunc(rec.Sources, r.ownsSource)
		}
		if !mine {
			continue
		}
		for _, c := range byMsg[id].links {
			if c.Token == "" || c.ObjType == "" || !sites.Allows(c.URL) {
				continue
			}
			if c.ObjType == syncread.LinkObjWiki {
				hasWiki = true
			}
			if prev, seen := byToken[c.Token]; seen {
				if c.MessageAt.After(prev.MessageAt) {
					prev.MessageAt = c.MessageAt
				}
				if prev.URL == "" || (strings.Contains(prev.URL, "/wiki/") && !strings.Contains(c.URL, "/wiki/") && c.URL != "") {
					prev.URL = c.URL
				}
				byToken[c.Token] = prev
				continue
			}
			c.Binding = r.job.Binding.Key
			byToken[c.Token] = c
			tokenOrder = append(tokenOrder, c.Token)
		}
	}
	if len(tokenOrder) == 0 {
		return "", true
	}

	docKeys := make([]string, 0, len(tokenOrder))
	for _, tok := range tokenOrder {
		docKeys = append(docKeys, syncread.KeyDoc+tok)
	}
	docIndex := map[string]syncread.IndexRecord{}
	for start := 0; start < len(docKeys); start += 100 {
		end := min(start+100, len(docKeys))
		got, err := r.env.Store.Index(ctx, docKeys[start:end])
		if err != nil {
			r.logf("dropped-links backfill doc index: %v", err)
			return "", false
		}
		for k, v := range got {
			docIndex[k] = v
		}
	}

	aliasHasBody := map[string]bool{}
	if hasWiki {
		var docAfter int64
		for {
			rows, err := r.env.Store.OutboxAfter(ctx, Doc, docAfter, 100)
			if err != nil {
				r.logf("dropped-links backfill doc outbox: %v", err)
				return "", false
			}
			for _, row := range rows {
				docAfter = row.Seq
				var it Item
				if err := json.Unmarshal(row.Payload, &it); err != nil {
					continue
				}
				if it.BodyHash == "" && strings.TrimSpace(it.Content) == "" {
					continue
				}
				for _, al := range it.Aliases {
					if al != "" {
						aliasHasBody[al] = true
					}
				}
			}
			if len(rows) < 100 {
				break
			}
		}
	}

	var missing []syncread.PendingLinkCandidate
	for _, tok := range tokenOrder {
		if rec, exists := docIndex[syncread.KeyDoc+tok]; exists && rec.BodyHash != "" {
			continue
		}
		if aliasHasBody[tok] {
			continue
		}
		missing = append(missing, byToken[tok])
	}
	if len(missing) == 0 {
		return "", true
	}
	updated, added := r.env.Reader.MergePendingLinks(cursors[syncread.PendingLinksCursor], missing)
	if added == 0 {
		return "", true
	}
	return updated, true
}

func (r *run) ownsSource(s syncread.SourceRef) bool {
	b := r.job.Binding
	return s.Channel == syncread.ConnectorID && b.Key != "" && s.Binding == b.Key && b.AccountID != "" && s.Account == b.AccountID
}

// prepareExternalLinksBackfill reads link-only Feishu/Lark document, wiki, and minutes stubs recorded in the knowledge
// base by other connectors and merges any missing ones into PendingLinksCursor so
// docs_standard bindings (which do not read IM) and full_with_im bindings alike backfill their bodies cleanly.
func (r *run) prepareExternalLinksBackfill(ctx context.Context, cursors map[string]string) string {
	stubs, err := r.env.Stubs(ctx, StubLimit)
	if err != nil {
		r.logf("external KB link scan: %v", err)
		return ""
	}
	// Both legacy feeds exclude this connector and lack binding evidence. A URL alone is never sufficient.
	sites := syncread.BindingSites(r.job.Binding)
	candidates := make([]syncalgo.LinkCandidate, 0, len(stubs))
	if len(stubs) == 0 {
		return ""
	}
	var keys []string
	keySeen := map[string]bool{}
	hasWiki := false
	for _, it := range stubs {
		if !r.ownsSource(it.Source) || !sites.Allows(it.URL) {
			continue
		}
		objType, tok, ok := syncalgo.SiteLink(it.URL)
		if !ok || tok == "" {
			continue
		}
		candidates = append(candidates, syncalgo.LinkCandidate{
			Binding: it.Source.Binding, Token: tok, ObjType: objType, URL: it.URL, MessageAt: it.At,
		})
		if string(objType) == "wiki" {
			hasWiki = true
		}
		k := syncread.KeyDoc + tok
		if objType == syncalgo.ObjMinutes {
			k = syncread.KeyMinute + tok
		}
		if !keySeen[k] {
			keySeen[k] = true
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return ""
	}
	haveBody := map[string]bool{}
	for start := 0; start < len(keys); start += 100 {
		end := min(start+100, len(keys))
		got, err := r.env.Store.Index(ctx, keys[start:end])
		if err != nil {
			r.logf("external KB link index: %v", err)
			return ""
		}
		for k, rec := range got {
			if rec.BodyHash != "" {
				haveBody[k] = true
			}
		}
	}
	aliasHasBody := map[string]bool{}
	if hasWiki {
		var docAfter int64
		for {
			rows, err := r.env.Store.OutboxAfter(ctx, Doc, docAfter, 100)
			if err != nil {
				r.logf("external KB link doc outbox: %v", err)
				return ""
			}
			for _, row := range rows {
				docAfter = row.Seq
				var it Item
				if err := json.Unmarshal(row.Payload, &it); err != nil {
					continue
				}
				if it.BodyHash == "" && strings.TrimSpace(it.Content) == "" {
					continue
				}
				for _, al := range it.Aliases {
					if al != "" {
						aliasHasBody[al] = true
					}
				}
			}
			if len(rows) < 100 {
				break
			}
		}
	}
	existing := ""
	if cursors != nil {
		existing = cursors[syncread.PendingLinksCursor]
	}
	updated, added := mergeExternalKBLinks(existing, candidates, haveBody, aliasHasBody, r.env.Now())
	if added == 0 {
		return ""
	}
	return updated
}

// mergeExternalKBLinks merges link-only Feishu / Lark document, wiki, and minutes stubs recorded in the knowledge base
// by other connectors into an existing PendingLinksCursor payload. Existing queued tokens (and resolved wiki aliases)
// keep their status and retry schedule; links seen within recentLinkWindow receive live priority.
func mergeExternalKBLinks(existingCursor string, candidates []syncalgo.LinkCandidate, haveBody map[string]bool, aliasHasBody map[string]bool, now time.Time) (string, int) {
	candidates = slices.DeleteFunc(candidates, func(c syncalgo.LinkCandidate) bool {
		key := syncread.KeyDoc + c.Token
		if c.ObjType == syncalgo.ObjMinutes {
			key = syncread.KeyMinute + c.Token
		}
		return haveBody[key] || aliasHasBody[c.Token]
	})
	return syncalgo.MergePendingLinks(existingCursor, candidates, now)
}
