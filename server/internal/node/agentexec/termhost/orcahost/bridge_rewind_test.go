package orcahost

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/rpc"
)

// listingBridge is a bridge on fake that has listed its chat, as orcaStartHubID.
func listingBridge(t *testing.T, fake *orcarttest.Fake) *Bridge {
	b := NewBridge(&orcart.Client{MetaPath: fake.MetaPath}, nil, readLocal{}, func(string, ...any) {})
	b.peer = rpc.New("o", io.Discard)
	b.bots.at, b.tabsPoll, b.botsPoll = time.Now(), time.Hour, time.Hour
	b.refresh(t.Context())
	return b
}

// An app that shows an older chat means its own message, not a newer one with the same words in its place (found by
// TestRapidOrcaRewind): when it says which it shows, nothing changes. An app that does not goes by words and place. Rows
// Orca wrote together have one sequence, and are told apart by their place in it.
func TestOrcaRewindHitsNoLookAlike(t *testing.T) {
	o := orcaisotest.NewChats(t)
	row := func(id string, sequence, index int) any {
		return map[string]any{"itemId": id, "revision": 1, "sequence": sequence, "sequenceIndex": index, "observedAt": 1793850000000, "body": said("user", "go on")}
	}
	o.With(func(o *orcaisotest.Chats) {
		o.Claude, o.Journal = false, []any{row("u-1", 2, 0), row("u-2", 7, 0), row("u-3", 7, 1)}
	})
	o.Fake.SetStatus(map[string]any{"capabilities": orcaisotest.ControlsCaps})
	o.Fake.Handle("agentSession.rewind", func(map[string]any) any { return map[string]any{"ok": true, "value": map[string]any{}} })
	b := listingBridge(t, o.Fake)
	for _, tc := range []struct{ item, history, hits string }{
		{"", "", "u-3"}, {"7#10000", "orca:ep-1.items4", "u-3"}, {"7#0", "orca:ep-1.items4", ""}, {"2#0", "orca:ep-1.items4", ""}, {"7#10000", "orca:ep-0.items4", ""},
		{"7#10000", "orca:ep-1", ""},                                        // a page from before itemsVersion is stale
		{"5e0f7c1a-0000-4000-8000-000000000001#0", "a transcript's", "u-3"}, // a Claude chat's own
	} {
		o.Fake.Reset()
		params, _ := json.Marshal(map[string]any{"session_id": orcaStartHubID, "prompt": "go on", "occurrence": 1, "prompts_after": 0,
			"target_item_id": tc.item, "expected_history": tc.history})
		_, err := b.request(t.Context(), "session.rewind", params)
		hit := ""
		if done := o.Fake.Params("agentSession.rewind"); len(done) > 0 {
			hit, _ = done[0]["itemId"].(string)
		}
		var re *rpc.Error
		if hit != tc.hits || (err == nil) != (hit != "") || err != nil && (!errors.As(err, &re) || re.Code != rewindMismatch) {
			t.Errorf("%q of %q goes back to before %q, %v, want %q", tc.item, tc.history, hit, err, tc.hits)
		}
	}
}

// A rewind that restores the files too (#41193, Orca 1.4.292): Orca is asked for its checkpoint of the files first, and
// without one nothing changes. The answer says that the files came back; when Orca put back the conversation and not the
// files, it is an error that says so, and when Orca does not say what it did, one that leaves it open. An older Orca's
// chats do not offer it.
func TestOrcaRewindFiles(t *testing.T) {
	o := orcaisotest.NewChats(t)
	o.With(func(o *orcaisotest.Chats) {
		o.Claude = false
		o.Journal = []any{map[string]any{"itemId": "u-1", "revision": 1, "sequence": 2, "observedAt": 1793850000002, "body": said("user", "tidy up")}}
	})
	o.Fake.Handle("agentSession.options", func(map[string]any) any {
		return map[string]any{"current": map[string]any{}, "rewind": map[string]any{"supported": true}}
	})
	rewind := func(b *Bridge, restore string) (answer, code, reason string) {
		t.Helper()
		params, _ := json.Marshal(map[string]any{"session_id": orcaStartHubID, "prompt": "tidy up", "occurrence": 1, "prompts_after": 0, "restore": restore})
		out, err := b.request(t.Context(), "session.rewind", params)
		if err != nil {
			var re *rpc.Error
			var data chatErrorData
			if !errors.As(err, &re) {
				t.Fatalf("%s answers %v", restore, err)
			}
			_ = json.Unmarshal(re.Data, &data)
			return "", re.Code, data.Reason
		}
		raw, _ := json.Marshal(out)
		return string(raw), "", ""
	}
	offers := func(b *Bridge) (conversation, files bool) {
		t.Helper()
		var rows []orcawire.SessionRow
		if err := json.Unmarshal([]byte(b.pushed), &rows); err != nil || len(rows) != 1 || rows[0].Capabilities == nil {
			t.Fatalf("rows %s, %v", b.pushed, err)
		}
		return rows[0].Capabilities.Rewind, rows[0].Capabilities.RewindCode
	}

	o.Fake.SetStatus(map[string]any{"capabilities": orcaisotest.ControlsCaps})
	b := listingBridge(t, o.Fake)
	if conversation, files := offers(b); !conversation || files {
		t.Fatalf("an older Orca's chat offers to rewind %v, with the files %v", conversation, files)
	}
	if _, code, _ := rewind(b, restoreCodeAndConversation); code != rewindUnsupported || o.Fake.Count("agentSession.rewindCheckpoint")+o.Fake.Count("agentSession.rewind") != 0 {
		t.Fatalf("on an older Orca it answers %q", code)
	}
	o.Fake.SetStatus(map[string]any{"capabilities": orcaisotest.FilesCaps})
	b = listingBridge(t, o.Fake)
	if conversation, files := offers(b); !conversation || !files {
		t.Fatalf("the chat offers to rewind %v, with the files %v", conversation, files)
	}

	kept, went := map[string]any{"canRestoreFiles": true}, func(value map[string]any) any { return map[string]any{"ok": true, "value": value} }
	refused := func(code, why string) any {
		return map[string]any{"ok": false, "refusal": map[string]any{"code": code, "message": "agent_session_rewind:" + why}}
	}
	const invalid = "agent_session_operation_invalid"
	for _, tc := range []struct {
		name       string
		checkpoint any
		rewound    any
		rewinds    int // how often Orca was asked for it
		want       string
		code       string
		reason     string
	}{
		{"restored", kept, went(map[string]any{"filesRestored": true}), 1,
			`{"prompt":"tidy up","restore":"code_and_conversation","code_restored":true,"input_cleared":true}`, "", ""},
		{"no checkpoint", map[string]any{"canRestoreFiles": false, "reason": "no-checkpoint"}, nil, 0, "", rewindNoCheckpoint, "orca_rewind_no_checkpoint"},
		{"outside Git", map[string]any{"canRestoreFiles": false, "reason": "non-git"}, nil, 0, "", rewindUnsupported, "orca_rewind_not_git"},
		{"another chat at work", map[string]any{"canRestoreFiles": false, "reason": "workspace-busy"}, nil, 0, "", rewindBusy, "orca_rewind_folder_busy"},
		{"another chat since", kept, refused(invalid, "workspace-busy"), 1, "", rewindBusy, "orca_rewind_folder_busy"},
		{"the checkpoint gone since", kept, refused(invalid, "checkpoint-unavailable"), 1, "", rewindNoCheckpoint, "orca_rewind_no_checkpoint"},
		{"the files stayed", kept, went(map[string]any{"filesRestored": false}), 1, "", rewindFilesFailed, "orca_rewind_files_failed"},
		{"some of the files", kept, went(map[string]any{"filesRestored": false, "filesRollbackIncomplete": true}), 1, "", rewindFailed, "orca_rewind_files_partly"},
		{"Orca's answer lost", kept, orcarttest.Drop{}, 2, "", rewindFailed, ""},
		{"Orca not sure", kept, refused("agent_session_operation_unknown", "outcome-unknown"), 2, "", rewindFailed, ""},
	} {
		o.Fake.Reset()
		o.Fake.Handle("agentSession.rewindCheckpoint", func(map[string]any) any { return tc.checkpoint })
		o.Fake.Handle("agentSession.rewind", func(map[string]any) any { return tc.rewound })
		if answer, code, reason := rewind(b, restoreCodeAndConversation); answer != tc.want || code != tc.code || reason != tc.reason {
			t.Errorf("%s: answers %s, %s/%s", tc.name, answer, code, reason)
		}
		asked, done := o.Fake.Params("agentSession.rewindCheckpoint"), o.Fake.Params("agentSession.rewind")
		if len(asked) != 1 || asked[0]["sessionId"] != orcaisotest.CodexID || asked[0]["itemId"] != "u-1" || len(done) != tc.rewinds {
			t.Errorf("%s: asked %v, rewound %v", tc.name, asked, done)
		} else if tc.rewinds > 0 && (done[0]["itemId"] != "u-1" || done[0]["restoreFiles"] != true || fmt.Sprint(done[0]) != fmt.Sprint(done[len(done)-1])) {
			t.Errorf("%s: rewound %v", tc.name, done) // asked again, it is the same operation
		}
	}
	o.Fake.Reset()
	o.Fake.Handle("agentSession.rewind", func(map[string]any) any { return went(map[string]any{}) })
	if answer, code, _ := rewind(b, restoreConversation); !strings.Contains(answer, `"code_restored":false`) {
		t.Fatalf("the conversation alone: %s %s", answer, code)
	}
	if done := o.Fake.Params("agentSession.rewind"); len(done) != 1 || done[0]["restoreFiles"] != nil || o.Fake.Count("agentSession.rewindCheckpoint") != 0 {
		t.Fatalf("the conversation alone rewound %v", done)
	}
	if bad := o.Fake.Invalid(); len(bad) > 0 {
		t.Fatalf("Orca's schema refused %v", bad)
	}
}
