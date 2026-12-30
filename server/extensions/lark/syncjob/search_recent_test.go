package syncjob

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"github.com/nwverse/persona/server/extensions/lark/syncread/syncreadtest"
	"github.com/nwverse/persona/server/extensions/lark/syncrun"
)

// Whatever stops a chat run's search for recent messages, the account's health and its next runs are as after a search
// that worked.
func TestRecentSearchFailureIsNotTheAccounts(t *testing.T) {
	nothing := func(w http.ResponseWriter) { syncreadtest.WriteData(w, map[string]any{"items": []any{}}) }
	after := func(answer func(http.ResponseWriter)) syncrun.State {
		w := newSyncWorld(t)
		a := w.account()
		a.Tier, a.ChatRuns = syncread.TierFull, true
		w.setUp(a)
		w.refresh("t1")
		w.open.Data("/open-apis/im/v1/chats", map[string]any{"items": []any{}})
		w.open.Handle("/open-apis/search/v2/message", func(rw http.ResponseWriter, _ *http.Request) { nothing(rw) })
		w.tick() // the full run

		searched := 0
		w.open.Handle("/open-apis/search/v2/message", func(rw http.ResponseWriter, r *http.Request) {
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["chat_type"] != "" {
				nothing(rw)
				return
			}
			searched++
			w.clk.Advance(4 * time.Minute) // no time is left to wait and ask again
			answer(rw)
		})
		for range 2 { // the first chat run only notes the time
			w.clk.Advance(20 * time.Minute)
			w.tick()
		}
		st := w.run()
		if searched != 1 || !st.LastIMRunAt.Equal(w.clk.Now()) {
			t.Fatalf("%d searches over all chats, the last chat run at %v", searched, st.LastIMRunAt)
		}
		return st
	}
	want := after(nothing)
	if want.Health != "ok" || want.NextIMRunAt.Sub(want.LastIMRunAt) > syncrun.IMEvery {
		t.Fatalf("after a search that worked: %+v", want)
	}
	for name, answer := range map[string]func(http.ResponseWriter){
		"rate limited": func(w http.ResponseWriter) {
			syncreadtest.WriteCode(w, http.StatusTooManyRequests, 99991400, "request trigger frequency limit")
		},
		"refused": func(w http.ResponseWriter) {
			syncreadtest.WriteCode(w, http.StatusBadRequest, 99992402, "field validation failed")
		},
		"not allowed": func(w http.ResponseWriter) {
			syncreadtest.WriteCode(w, http.StatusBadRequest, 99991679, "required one of these privileges: [search:message]")
		},
		"out of order": func(w http.ResponseWriter) { http.Error(w, "try later", http.StatusServiceUnavailable) },
	} {
		if got := after(answer); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v\nwant %+v", name, got, want)
		}
	}
}
