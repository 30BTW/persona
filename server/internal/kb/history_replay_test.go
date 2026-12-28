package kb

import (
	"errors"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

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
