package kbtools

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extmgr/memoryhost"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
)

func TestRecallCompletionContract(t *testing.T) {
	h := newHost(t)
	if err := h.e.Store.PutItem(&kb.Item{Kind: kb.KindDoc, ID: "private", Title: "Warehouse owner marker"}); err != nil {
		t.Fatal(err)
	}
	ctx := WithMemoryPersonal(kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true}), true)
	guest := kbrel.WithCaller(ctx, kbrel.Caller{Known: true, Guest: true})
	empty := extmgr.MemorySourceRead{SceneMatched: true, Pages: []wire.MemoryEntriesResult{{Tagged: true}}}
	for _, tc := range []struct {
		name   string
		ctx    context.Context
		reader memorySearchReader
		want   recallStatus
	}{
		{"disabled", ctx, nil, recallDisabled},
		{"no permission", WithMemoryPersonal(ctx, false), factRead{{Err: context.DeadlineExceeded}}, recallDenied},
		{"guest without partition", guest, factRead{{Err: context.DeadlineExceeded}}, recallDenied},
		{"provider grant denied", ctx, factRead{{Err: memoryhost.ErrReadNotGranted}}, recallDenied},
		{"complete miss", ctx, factRead{empty}, recallComplete},
		{"timeout", ctx, factRead{{Err: context.DeadlineExceeded}}, recallTimeout},
		{"one source failed", ctx, factRead{empty, {Err: errors.New("private reason")}}, recallFailed},
		{"no provider response", ctx, factRead{}, recallFailed},
		{"missing page", ctx, factRead{{SceneMatched: true}}, recallFailed},
		{"unfinished page", ctx, factRead{{SceneMatched: true, Pages: []wire.MemoryEntriesResult{{Tagged: true, HasMore: true, After: "next"}}}}, recallFailed},
		{"guest timeout", WithGuestMemory(guest, "isolated"), factRead{{Err: context.DeadlineExceeded}}, recallTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := NewWithSync(h, tc.reader)
			hits, status := c.searchRecall(tc.ctx, h.e, "warehouse", "", true)
			if len(hits) != 0 || status != tc.want {
				t.Fatalf("got %v status=%v want %v", hits, status, tc.want)
			}
			for _, format := range []string{"text", "structured"} {
				out, err := c.Tool(tc.ctx, "kb_search", []byte(`{"query":"warehouse","format":"`+format+`"}`))
				if status.failed() {
					if err == nil || out != "" || strings.Contains(err.Error(), "private") {
						t.Fatalf("leaked incomplete page %q %v", out, err)
					}
				} else if err != nil || strings.Contains(out, `"partial"`) || !strings.Contains(out, `"stop_reason":"complete"`) {
					t.Fatalf("valid response %q %v", out, err)
				}
			}
		})
	}
	for _, ctx := range []context.Context{guest, WithGuestMemory(guest, "isolated")} {
		out, err := New(h).Tool(ctx, "kb_search", []byte(`{"query":"warehouse"}`))
		if err != nil || strings.Contains(out, "owner marker") || strings.Contains(out, "private.json") {
			t.Fatalf("guest fell back to owner: %q %v", out, err)
		}
	}
}
