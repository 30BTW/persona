package fleetinventory_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
)

func TestLogicalIndexOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var book fleetinventory.Index
		var logs strings.Builder
		logf := func(format string, args ...any) { fmt.Fprintf(&logs, format+"\n", args...) }
		errRead := errors.New("logical index test read failed")
		fail, waitForDeadline := true, false
		loads := 0
		load := func(ctx context.Context) ([]db.LogicalConversation, error) {
			loads++
			if fail {
				if waitForDeadline {
					<-ctx.Done()
					time.Sleep(time.Millisecond) // sleep-ok: models latency after the deadline on the synctest clock
				}
				return nil, errRead
			}
			var segment conversationlog.Segment
			segment.MachineID, segment.SessionID = "mac", "segment"
			return []db.LogicalConversation{{MachineID: "mac", SessionID: "logical", Segments: []conversationlog.Segment{segment}}}, nil
		}
		read := func(lastGood bool) ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
			return book.Read(lastGood, load, logf)
		}
		const failurePrefix = "logical conversation index read failed"
		checkLogs := func(failed, recovered int) {
			t.Helper()
			got := logs.String()
			if strings.Count(got, failurePrefix) != failed ||
				strings.Count(got, "logical conversation index reads recovered") != recovered {
				t.Fatalf("want %d failure and %d recovery logs, got %s", failed, recovered, got)
			}
		}
		checkLastFailure := func(timing, fallback string) {
			t.Helper()
			got := logs.String()
			want := failurePrefix + " after " + timing + ": " + errRead.Error() + "; " + fallback + "\n"
			if i := strings.LastIndex(got, failurePrefix); i < 0 || !strings.HasPrefix(got[i:], want) {
				t.Fatalf("want last failure log %q, got %s", want, got)
			}
		}
		for range 2 {
			if _, _, err := read(true); !errors.Is(err, errRead) {
				t.Fatalf("cold cache read returned %v", err)
			}
		}
		checkLogs(1, 0)
		checkLastFailure("0s (deadline: false)", "no index to show")

		fail = false
		_, first, err := read(true)
		root, segment := [2]string{"mac", "logical"}, [2]string{"mac", "segment"}
		if err != nil || first[root] == nil || first[root] != first[segment] {
			t.Fatalf("first good index = %v, %v", first, err)
		}
		lastRead := time.Now()
		checkLogs(1, 1)

		time.Sleep(250 * time.Millisecond) // sleep-ok: gives the snapshot a distinct age on the synctest clock
		if _, cached, err := read(false); err != nil || cached[root] != first[root] || loads != 3 {
			t.Fatalf("fresh cache read = %v, %v after %d loads", cached, err, loads)
		}
		fail, waitForDeadline = true, true
		book.Invalidate()
		for range 2 {
			rows, index, err := read(true)
			if err != nil || len(rows) != 1 || index[root] != first[root] || index[segment] != first[segment] {
				t.Fatalf("last good index = %v, %v, %v", rows, index, err)
			}
		}
		waitForDeadline = false
		if _, _, err := read(false); !errors.Is(err, errRead) {
			t.Fatalf("strict read returned %v", err)
		}
		checkLogs(2, 1)
		checkLastFailure("2.001s (deadline: true)", "showing the last index read 2.251s ago")

		// Expiry is measured from the successful read, even after repeated failures and invalidation.
		time.Sleep(time.Until(lastRead.Add(fleetinventory.MaxStale))) // sleep-ok: advances the synctest clock to expiry
		for range 2 {
			if _, _, err := read(true); !errors.Is(err, errRead) {
				t.Fatalf("expired index read returned %v", err)
			}
		}
		if _, cached := book.Cached(); cached[root] != first[root] {
			t.Fatal("read error discarded the index used by memory-only callers")
		}
		checkLogs(2, 1)

		fail = false
		_, recovered, err := read(true)
		if err != nil || recovered[root] == nil || recovered[root] == first[root] {
			t.Fatalf("recovery did not load a new index: %v, %v", recovered, err)
		}
		book.Invalidate()
		if _, _, err := read(true); err != nil {
			t.Fatal(err)
		}
		checkLogs(2, 2)

		time.Sleep(fleetinventory.MaxStale) // sleep-ok: advances the synctest clock to expiry
		fail = true
		if _, _, err := read(true); !errors.Is(err, errRead) {
			t.Fatalf("first failed read with an expired index returned %v", err)
		}
		checkLogs(3, 2)
		checkLastFailure("0s (deadline: false)", "no index to show")
	})
}
