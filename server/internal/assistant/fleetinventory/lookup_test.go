package fleetinventory_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLookupRowPrecedenceAndFailures(t *testing.T) {
	live := proto.Session{SessionID: "chat", Title: "Current"}
	archived := proto.Session{SessionID: "chat", Archived: true, Title: "Archive"}
	restored := proto.Session{SessionID: "chat", Title: "Restored"}
	deletedAgent := restored
	deletedAgent.SetDeleted(true)
	offline := proto.Session{SessionID: "chat", Assistant: true, Title: "Preserved"}
	deleted := offline
	deleted.SetDeleted(true)
	failed := errors.New("read failed")
	for _, tc := range []struct {
		name                   string
		live, archive, offline proto.Session
		fail                   string
		private                bool
		want, path             string
	}{
		{name: "live wins", live: live, archive: archived, offline: offline, want: "Current", path: "read listed"},
		{name: "archive wins", archive: archived, offline: offline, want: "Archive", path: "read archive logical decorated"},
		{name: "preserved", offline: offline, want: "Preserved", path: "read archive offline logical listed"},
		{name: "restored agent outside inventory", archive: restored, offline: offline, want: "Restored", path: "read archive logical decorated"},
		{name: "private restored segment", archive: restored, private: true, path: "read archive logical"},
		{name: "deleted agent record", archive: deletedAgent, offline: offline, path: "read archive"},
		{name: "assistant record", archive: offline, offline: offline, want: "Preserved", path: "read archive offline logical listed"},
		{name: "archived assistant", offline: proto.Session{SessionID: "chat", Assistant: true, Archived: true, Title: "Chat"}, want: "Chat", path: "read archive offline logical listed"},
		{name: "offline archived agent", offline: archived, path: "read archive offline"},
		{name: "deleted offline", offline: deleted, path: "read archive offline"},
		{name: "deleted live", live: deleted, path: "read"},
		{name: "wrong identity", live: proto.Session{SessionID: "other"}, path: "read"},
		{name: "private archived segment", archive: archived, private: true, path: "read archive logical"},
		{name: "retired offline segment", offline: offline, private: true, path: "read archive offline logical"},
		{name: "index failure", fail: "read", archive: archived, path: "read"},
		{name: "archive failure", fail: "archive", offline: offline, path: "read archive"},
		{name: "logical failure", fail: "logical", archive: archived, path: "read archive logical"},
		{name: "ledger failure", fail: "listed", live: live, path: "read listed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var path string
			visit := func(step string) error {
				if path != "" {
					path += " "
				}
				path += step
				if tc.fail == step {
					return failed
				}
				return nil
			}
			row, found, err := fleetinventory.LookupRow(t.Context(), "box", "chat",
				func(string, string) (proto.Session, bool, error) {
					return tc.live, tc.live.SessionID != "", visit("read")
				},
				func(context.Context, string, string) (proto.Session, bool, error) {
					return tc.archive, tc.archive.SessionID != "", visit("archive")
				},
				func(context.Context, string, string) (*db.LogicalConversation, error) {
					if tc.private {
						return &db.LogicalConversation{SessionID: "root"}, visit("logical")
					}
					return nil, visit("logical")
				},
				func() []proto.Session {
					visit("offline")
					return []proto.Session{{SessionID: "other"}, tc.offline}
				},
				func(row proto.Session) (proto.Session, bool, error) {
					if err := visit("listed"); err != nil {
						return proto.Session{}, false, err
					}
					return row, true, nil
				},
				func(_ context.Context, _ string, row proto.Session) proto.Session { visit("decorated"); return row })
			if path != tc.path || found != (tc.want != "") || row.Title != tc.want || errors.Is(err, failed) != (tc.fail != "") {
				t.Fatalf("path %q, title %q, found %v, error %v", path, row.Title, found, err)
			}
		})
	}
}
