package main

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

type testWireError struct{ Code, Message string }

func (e *testWireError) Error() string                        { return e.Message }
func (e *testWireError) WireError() (string, json.RawMessage) { return e.Code, nil }

type testHost struct {
	*fakeHistory
	ht *historyTest
}

func (h testHost) Assets(context.Context) (Assets, error)             { return h.ht.e, nil }
func (h testHost) HistorySettings(context.Context) *history.KBHistory { return h.ht.cfg }
func (h testHost) History(context.Context) *history.KBHistory         { return h.ht.cfg }
func (testHost) Location(context.Context) *time.Location              { return time.UTC }
func (testHost) Connected() bool                                      { return true }
func (testHost) Wake()                                                {}
func (h testHost) Stopped(_ context.Context, source string, why historyReason) {
	h.ht.notices = append(h.ht.notices, source+": "+why.String())
}
func (h testHost) Logf(format string, args ...any)                           { h.ht.t.Logf(format, args...) }
func (testHost) RefreshNames(context.Context, string, []history.HistoryChat) {}
func (h testHost) EditHistory(_ context.Context, source string, edit history.KBHistoryEdit) error {
	if !edit.SetBackDays {
		h.ht.t.Fatal("missing back days change")
	}
	h.ht.selection(func(s *testSelection) { v := s.History[source]; v.BackDays = edit.BackDays; s.History[source] = v })
	return nil
}
func (h testHost) pressureSnapshot(ctx context.Context) pressureSnapshot {
	if h.ht != nil && h.ht.pressureFn != nil {
		return h.ht.pressureFn(ctx)
	}
	return pressureSnapshot{}
}
