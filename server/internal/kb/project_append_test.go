package kb

import (
	"errors"
	"strings"
	"testing"
)

//persona:layer testkit

func TestProjectAppendWithCreateFalse(t *testing.T) {
	for _, op := range []string{"", "append-1"} {
		e := testEngine(t, nil)
		u := UserUpdate{Create: new(false), OpID: op, Update: Update{Log: "progress"}}
		if _, err := e.ApplyUser(KindProject, "missing", u); !errors.Is(err, ErrNotFound) {
			t.Fatalf("op %q: unknown project returned %v", op, err)
		}
		if _, ok := e.Store.Project("missing"); ok {
			t.Fatal("created unknown project")
		}
		id, err := e.ApplyUser(KindProject, "known", UserUpdate{Update: Update{Name: "known"}})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := e.ApplyUser(KindProject, id, u); err != nil || got != id {
			t.Fatalf("op %q: append %q: %v", op, got, err)
		}
		if op != "" {
			if _, err := e.ApplyUser(KindProject, id, u); err != nil {
				t.Fatal(err)
			}
		}
		if lines := e.Store.Log(id, 10); len(lines) != 1 {
			t.Fatalf("op %q: expected one timeline entry, got %d", op, len(lines))
		}
	}
}

func TestProjectAppendReplaysAfterMerge(t *testing.T) {
	e := testEngine(t, nil)
	for _, id := range []string{"keep", "drop"} {
		if err := e.Store.PutProject(&Project{Slug: id, Name: id, Kind: "short", Status: "active"}); err != nil {
			t.Fatal(err)
		}
	}
	u := UserUpdate{OpID: "once", Create: new(false), Update: Update{Log: "scheduled result"}}
	if _, err := e.ApplyUser(KindProject, "drop", u); err != nil {
		t.Fatal(err)
	}
	if err := e.MergeProjects("keep", "drop", "test merge"); err != nil {
		t.Fatal(err)
	}
	if id, err := e.ApplyUser(KindProject, "drop", u); err != nil || id != "drop" {
		t.Fatalf("completed replay: %q, %v", id, err)
	}
	// A crash can leave the log on disk before the receipt is complete.
	// The saved target must still win over a fresh lookup of the merged ID.
	path := e.Store.replayPath(u.OpID)
	var receipt opReplayEntry
	if found, err := readRegularJSONStrict(path, &receipt); !found || err != nil {
		t.Fatalf("read receipt: %v, %v", found, err)
	}
	receipt.Completed, receipt.Result = false, ""
	if err := saveOpReplay(path, receipt); err != nil {
		t.Fatal(err)
	}
	if id, err := e.ApplyUser(KindProject, "drop", u); err != nil || id != "drop" {
		t.Fatalf("pending replay: %q, %v", id, err)
	}
	changed := u
	changed.Log = "different"
	if _, err := e.ApplyUser(KindProject, "drop", changed); !errors.Is(err, ErrReplayPayloadConflict) {
		t.Fatalf("payload conflict: %v", err)
	}
	changed.OpID = "new"
	if _, err := e.ApplyUser(KindProject, "drop", changed); !errors.Is(err, ErrNotFound) {
		t.Fatalf("new operation on a merged project: %v", err)
	}
	if got := strings.Count(strings.Join(e.Store.Log("keep", 20), "\n"), u.Log); got != 1 {
		t.Fatalf("merged timeline has %d copies", got)
	}
}
