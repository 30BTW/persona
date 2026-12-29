package kb

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
	"pgregory.net/rapid"
)

func TestHistoryReceiptAuthors(t *testing.T) {
	for _, mode := range []string{"history", "history then live"} {
		t.Run(mode, func(t *testing.T) {
			s, e := replayStore(t)
			c := &Chat{Source: "example", SourceID: "thread", Kind: "group"}
			at := time.Now().In(s.Zone()).AddDate(0, 0, -1).Truncate(time.Hour)
			var page []SourceMessage
			for i, author := range []kbwire.SourceAuthorType{"human", "bot", "app", "", "unknown", "agent_on_behalf"} {
				id := string(rune('a' + i))
				page = append(page, SourceMessage{ID: id, At: at, Text: id, AuthorType: author})
			}
			if n, err := e.WriteHistory(t.Context(), c, page, HistoryWrite{}); err != nil || n != len(page) {
				t.Fatal(n, err)
			}
			if mode == "history then live" {
				ingestMessages(t, e, "example", "thread", 0, page...)
			}
			rows, _, _, ids, err := e.DayWithIdentity(c.ID, at.Format(time.DateOnly))
			if err != nil || len(rows) != len(page) {
				t.Fatal(rows, err)
			}
			for i, want := range []kbwire.SourceAuthorType{"human", "bot", "app", "", "", ""} {
				id := ids.Messages[rows[i].N]
				if id.Ref != page[i].ID || id.AuthorType != want || rows[i].AuthorType != want {
					t.Errorf("row %d: got %+v and %q, want %q", i, id, rows[i].AuthorType, want)
				}
			}
		})
	}
}

func receiptSelection() *Selection {
	return sel(func(s *Selection) {
		setRule(s, RuleGroup, func(r *MessageRule) { r.On, r.Days = true, intp(2) })
		setRule(s, RuleMine, func(r *MessageRule) { r.Days = intp(14) })
		setRule(s, RuleMentions, func(r *MessageRule) { r.Days = intp(14) })
	})
}

func TestHistoryDuplicateRules(t *testing.T) {
	for _, kind := range []string{"receipt", "same page ID", "same text"} {
		t.Run(kind, func(t *testing.T) {
			sel := receiptSelection()
			s, e := selEngine(t, sel)
			c := &Chat{Source: "example", SourceID: "thread", Kind: "group"}
			m := SourceMessage{ID: "one", Text: "kept", At: time.Now().Add(-time.Hour)}
			long := m
			long.Mentioned = true
			page, added := []SourceMessage{long}, 0
			if kind == "same page ID" {
				page, added = []SourceMessage{m, long}, 1
			} else {
				ingestMessages(t, e, "example", "thread", 1, m)
				if kind == "same text" {
					page[0].ID = ""
				}
			}
			var intent ingestIntent
			s.ingestWrite = func(path string, raw []byte) error {
				if strings.HasSuffix(path, ingestJournal) {
					if err := json.Unmarshal(raw, &intent); err != nil {
						return err
					}
				}
				return archiveWrite(path, raw)
			}
			if n, err := e.WriteHistory(t.Context(), c, page, HistoryWrite{}); err != nil || n != added {
				t.Fatal(n, err)
			}
			if intent.RetentionDelta == nil || len(intent.Days) != added || intent.ReceiptDelta == nil ||
				len(intent.ReceiptDelta.Entries.IDs) != added || len(intent.ReceiptDelta.Entries.Lines) != added {
				t.Errorf("unexpected duplicate commit: %+v", intent)
			}
			reject := func(path string, _ []byte) error { return errors.New(path) }
			s.ingestWrite, s.ingestAppend = reject, reject
			e.Index = func(string, string, string, Tagging, string, time.Time) { t.Error("reindexed a replay") }
			if n, err := e.WriteHistory(t.Context(), c, []SourceMessage{m}, HistoryWrite{}); err != nil || n != 0 {
				t.Errorf("shorter replay wrote again: %d, %v", n, err)
			}
			s.ingestWrite, s.ingestAppend = nil, nil
			s.PruneSelected(m.At.AddDate(0, 0, 5), sel, e.Retention())
			if got := linesOf(t, s, c.ID); !slices.Equal(got, []string{m.Text}) {
				t.Fatalf("after pruning: %v", got)
			}
		})
	}
}

func TestHistoryEditedReceipt(t *testing.T) {
	s, e := selEngine(t, receiptSelection())
	m := SourceMessage{ID: "one", At: time.Now().Add(-time.Hour), Text: "original"}
	ingestMessages(t, e, "example", "thread", 1, m)
	c, _ := s.Chat("example-thread")
	day := m.At.In(s.Zone()).Format(time.DateOnly)
	path := s.path(KindChat, c.ID, "messages", day+".md")
	if err := os.WriteFile(path, []byte(strings.Replace(chatText(t, s, c.ID), m.Text, "edited", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	m.Mentioned = true
	if n, err := e.WriteHistory(t.Context(), c, []SourceMessage{m}, HistoryWrite{}); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	if l, _, err := s.readLedger(c.ID); err != nil || len(l.Lines) != 0 || !slices.Equal(linesOf(t, s, c.ID), []string{"edited"}) {
		t.Fatal(l, err)
	}
}

func TestHistoryRuleUnion(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s, e := selEngine(t, receiptSelection())
		c := &Chat{Source: "example", SourceID: "thread", Kind: "group"}
		m := SourceMessage{ID: "one", At: time.Now().Add(-time.Hour), SenderName: "Alex", Text: "once"}
		want := []string{RuleGroup}
		actions := rapid.SampledFrom([]string{"live", RuleGroup, RuleMine, RuleMentions, "restart"})
		events := rapid.SliceOfN(actions, 2, 10).Draw(rt, "events")
		events[0] = rapid.SampledFrom([]string{"live", RuleGroup}).Draw(rt, "first")
		for _, action := range events {
			switch action {
			case "restart":
				var err error
				s, err = NewStore(s.Dir)
				if err != nil {
					rt.Fatal(err)
				}
				e.Store = s
			case "live":
				if _, err := e.Ingest(t.Context(), named("example"), SourceChat{ID: "thread", Kind: "group"}, []SourceMessage{m}); err != nil {
					rt.Fatal(err)
				}
			default:
				opt := HistoryWrite{
					NearMine:    func(SourceMessage) bool { return action == RuleMine },
					NearMention: func(SourceMessage) bool { return action == RuleMentions },
				}
				if _, err := e.WriteHistory(t.Context(), c, []SourceMessage{m}, opt); err != nil {
					rt.Fatal(err)
				}
				if !slices.Contains(want, action) {
					want = append(want, action)
					slices.Sort(want)
				}
			}
			l, ok, err := s.readLedger("example-thread")
			key := lineKey("- " + m.At.In(s.Zone()).Format("15:04") + " Alex: once")
			rule := l.ruleOf(m.At.In(s.Zone()).Format(time.DateOnly), key)
			if err != nil || !ok || rule != strings.Join(want, "+") || !slices.Equal(linesOf(t, s, "example-thread"), []string{m.Text}) {
				rt.Fatalf("after %s: rule %q, want %v, ledger %+v, %v", action, rule, want, l, err)
			}
		}
	})
}

func TestHistoryPageReplay(t *testing.T) {
	for _, fault := range []string{"before checkpoint", "during second day", "daily after body", "two identical lines"} {
		t.Run(fault, func(t *testing.T) {
			s, e := replayStore(t)
			at := time.Now().UTC().Truncate(time.Minute).Add(-48 * time.Hour)
			page := []SourceMessage{{ID: "a", At: at, Text: "first"}, {ID: "b", At: at.Add(24 * time.Hour), Text: "second"}}
			if fault == "two identical lines" {
				page[1].At = at.Add(time.Second)
				page[1].Text = "first"
			}
			c := Chat{Source: "example", SourceID: "thread", Kind: "group"}
			write := func() error { _, err := e.WriteHistory(t.Context(), &c, page, HistoryWrite{}); return err }
			injected := errors.New("write interrupted")
			if fault == "during second day" {
				days := 0
				s.ingestWrite = func(p string, b []byte) error {
					if strings.HasSuffix(p, ".md") {
						days++
						if days == 2 {
							return injected
						}
					}
					return archiveWrite(p, b)
				}
			}
			err := write()
			if fault == "during second day" {
				if !errors.Is(err, injected) {
					t.Fatalf("second day was never intercepted: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if fault == "daily after body" {
				ingestMessages(t, e, "example", "thread", 0, page...)
			}
			s, err = NewStore(s.Dir)
			if err != nil {
				t.Fatal(err)
			}
			e.Store = s
			if err := write(); err != nil {
				t.Fatal(err)
			}
			text := assertArchiveCounts(t, s, "example-thread", 2, 0)
			if strings.Count(text, "first")+strings.Count(text, "second") != 2 {
				t.Fatal(text)
			}
		})
	}
}

func TestHistoryReplayInterleavings(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s, e := replayStore(t)
		size := rapid.IntRange(1, 12).Draw(rt, "size")
		at := time.Now().UTC().Truncate(time.Minute).Add(-72 * time.Hour)
		msgs := make([]SourceMessage, size)
		for i := range msgs {
			msgs[i] = SourceMessage{ID: string(rune('a' + i)), At: at.Add(time.Duration(rapid.IntRange(0, 4).Draw(rt, "day")) * 12 * time.Hour), Text: "same"}
		}
		split := rapid.IntRange(0, size).Draw(rt, "daily first")
		ingestMessages(t, e, "example", "thread", split, msgs[:split]...)
		c := Chat{Source: "example", SourceID: "thread", Kind: "group"}
		for range 2 {
			if _, err := e.WriteHistory(t.Context(), &c, msgs, HistoryWrite{}); err != nil {
				rt.Fatal(err)
			}
			var err error
			s, err = NewStore(s.Dir)
			if err != nil {
				rt.Fatal(err)
			}
			e.Store = s
			ingestMessages(t, e, "example", "thread", 0, msgs...)
		}
		assertArchiveCounts(t, s, "example-thread", size, split)
	})
}

func TestHistoryLegacyDayAndIdentifiedReplay(t *testing.T) {
	s, e := replayStore(t)
	at := time.Now().UTC().Add(-time.Hour)
	c := Chat{ID: "example-thread", Source: "example", SourceID: "thread", Kind: "group"}
	_, err := e.WriteHistory(t.Context(), &c, []SourceMessage{{At: at, Text: "pre-receipt"}}, HistoryWrite{})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []SourceMessage{{ID: "previous", At: at, Text: "pre-receipt"}, {ID: "first", At: at, Text: "equal"}, {ID: "second", At: at, Text: "equal"}} {
		if _, err := e.WriteHistory(t.Context(), &c, []SourceMessage{m}, HistoryWrite{}); err != nil {
			t.Fatal(err)
		}
		ingestMessages(t, e, "example", "thread", 0, m)
	}
	assertArchiveCounts(t, s, "example-thread", 3, 0)
}

func TestHistorySameIDDuringLiveDownload(t *testing.T) {
	s, e := replayStore(t)
	src := &waitingReplaySource{named: "example", started: make(chan struct{}), release: make(chan struct{})}
	m := SourceMessage{ID: "same", At: time.Now().Add(-time.Hour), Type: "IMAGE", Media: []string{"image"}, Text: "body"}
	done := make(chan error, 1)
	go func() {
		_, err := e.Ingest(t.Context(), src, SourceChat{ID: "thread"}, []SourceMessage{m})
		done <- err
	}()
	<-src.started
	_, err := e.WriteHistory(t.Context(), &Chat{Source: "example", SourceID: "thread"}, []SourceMessage{m}, HistoryWrite{})
	close(src.release)
	if live := <-done; live != nil || err != nil {
		t.Fatalf("live %v, history %v", live, err)
	}
	assertArchiveCounts(t, s, "example-thread", 1, 0)
}
