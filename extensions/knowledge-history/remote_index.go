package main

import (
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// A cursor reference carries the original byte length. It is never a
// continuation token usable at the connector.
func cursorBytes(cursor string) int {
	if n, _, ok := strings.Cut(cursor, "."); ok {
		if size, err := strconv.Atoi(n); err == nil {
			return size
		}
	}
	return len(cursor)
}

type remoteIndex struct {
	io           *remote
	source, base string
	hits         []history.HistoryAnchor
}

type indexSlice struct {
	Source, Base, Chat string
	Part               int
}

func (r *remote) index(source string, summary bool) (*historyAnchorsCache, error) {
	which := "openIndex"
	if summary {
		which = "summary"
	}
	store := &remoteIndex{io: r, source: source}
	c := &historyAnchorsCache{Source: source, chatSources: map[string]string{}, index: store}
	for part := 0; ; part++ {
		var res struct {
			Base  string
			Meta  *historyAnchorsCache
			Chats []struct{ Chat, Filing string }
			Last  bool
		}
		if err := r.get(which, indexSlice{source, store.base, "", part}, &res); err != nil {
			return nil, err
		}
		if part == 0 {
			if res.Meta == nil {
				return nil, errAnswer
			}
			c.Years, c.Since, c.Done, c.LocalSeed, c.UpdatedAt = res.Meta.Years, res.Meta.Since, res.Meta.Done, res.Meta.LocalSeed, res.Meta.UpdatedAt
			store.base = res.Base
		}
		for _, chat := range res.Chats {
			c.chatOrder = append(c.chatOrder, chat.Chat)
			c.chatSources[chat.Chat] = chat.Filing
		}
		if res.Last {
			return c, nil
		}
	}
}

func (s *remoteIndex) anchorsForChat(chat string) ([]history.HistoryAnchor, error) {
	if chat != "" && s.io.activeIndex == s && s.io.activeChat == chat {
		return s.hits, nil
	}
	s.io.selectChat(chat)
	var out []history.HistoryAnchor
	for part := 0; ; part++ {
		var res struct {
			Hits []history.HistoryAnchor
			Keys map[string]rowKey
			Last bool
		}
		if err := s.io.get("chatHits", indexSlice{s.source, s.base, chat, part}, &res); err != nil {
			return nil, err
		}
		s.io.note(res.Keys)
		out = append(out, res.Hits...)
		if res.Last {
			s.io.activeIndex, s.hits = s, out
			return out, nil
		}
	}
}

func (s *remoteIndex) scanTimes(visit func(history.HistoryAnchor)) error {
	for part := 0; ; part++ {
		var res struct {
			Times []history.HistoryAnchor
			Last  bool
		}
		if err := s.io.get("scanTimes", indexSlice{s.source, s.base, "", part}, &res); err != nil {
			return err
		}
		for _, a := range res.Times {
			visit(a)
		}
		if res.Last {
			return nil
		}
	}
}

func (s *remoteIndex) stage(hits []history.HistoryAnchor) ([]mergeResult, error) {
	s.io.activeIndex, s.hits = nil, nil
	var got []mergeResult
	req := struct {
		Source, Base, Search string
		Refs                 []string
	}{s.source, s.base, s.io.search, s.io.hitRefs}
	err := s.io.get("stageHits", req, &got)
	if err == nil && len(got) != len(hits) {
		err = errAnswer
	}
	return got, err
}

func (s *remoteIndex) save(c *historyAnchorsCache) error {
	var result struct{ Base string }
	req := struct {
		Source, Base, Search string
		Years                []historyAnchorYear
		Since                time.Time
		Done                 bool
		LocalSeed            *historyLocalAnchorSeed
	}{s.source, s.base, s.io.search, c.Years, c.Since, c.Done, c.LocalSeed}
	if err := s.io.get("saveIndex", req, &result); err != nil {
		return err
	}
	s.base, s.io.search, s.io.hitRefs = result.Base, "", nil
	return nil
}
