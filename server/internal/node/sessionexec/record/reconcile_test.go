package record

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"pgregory.net/rapid"
)

func TestReconcileRemoteTwoGenerationReconnect(t *testing.T) {
	type row struct {
		Launcher      string   `json:"launcher"`
		Cwd           string   `json:"cwd"`
		Model         string   `json:"model,omitempty"`
		SegmentInputs []string `json:"segment_inputs,omitempty"`
		Guest         []string `json:"guest"`
		GuestKind     string   `json:"guest_kind,omitempty"`
	}
	mustJSON := func(v row) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	type store struct {
		rows    map[string]row
		revoked map[string]bool
	}
	newStore := func() *store {
		return &store{rows: map[string]row{}, revoked: map[string]bool{}}
	}
	merge := func(st *store) func(map[string]row) {
		return func(src map[string]row) {
			for id, v := range src {
				if st.revoked[id] {
					continue
				}
				cur, ok := st.rows[id]
				if !ok {
					if v.Guest != nil && len(v.Guest) == 0 {
						st.revoked[id] = true
					}
					st.rows[id] = v
					continue
				}
				for _, seg := range v.SegmentInputs {
					if !slices.Contains(cur.SegmentInputs, seg) {
						cur.SegmentInputs = append(cur.SegmentInputs, seg)
					}
				}
				if v.Guest != nil && len(v.Guest) == 0 {
					cur.Guest = []string{}
					cur.GuestKind = "revoked"
					st.revoked[id] = true
				}
				st.rows[id] = cur
			}
		}
	}

	pending := []recordwire.PendingWrite{
		{Session: "s-new-dropped", Version: 1, Payload: mustJSON(row{Launcher: "claude", Cwd: "/new", Model: "opus"})},
		{Session: "s-updated-merged", Version: 2, Payload: mustJSON(row{Launcher: "claude", Cwd: "/upd", Model: "opus"})},
		{Session: "g-local-revoked", Version: 3, Payload: mustJSON(row{Launcher: "claude", Cwd: "/g-loc", Guest: []string{}, GuestKind: "meeting"})},
		{Session: "g-remote-revoked", Version: 4, Payload: mustJSON(row{Launcher: "claude", Cwd: "/g-rem", Guest: []string{"Read"}})},
	}
	remote := map[string]row{
		"s-updated-merged": {Launcher: "claude", Cwd: "/upd", Model: "sonnet", SegmentInputs: []string{"hub-in"}},
		"g-local-revoked":  {Launcher: "claude", Cwd: "/g-loc", Guest: []string{"Read"}},
		"g-remote-revoked": {Launcher: "claude", Cwd: "/g-rem", Guest: []string{}, GuestKind: "revoked"},
	}

	st := newStore()
	pushed := map[string]row{}
	var order []string
	cleared := map[string]uint64{}
	reconcileRemote(remote, remoteReconcileDeps[row]{
		pending, 2,
		merge(st),
		func(id string) (row, bool, bool) {
			v, ok := st.rows[id]
			return v, ok, st.revoked[id]
		},
		func(v row) bool { return v.Guest != nil && len(v.Guest) == 0 },
		func(a, b row) bool { return reflect.DeepEqual(a, b) },
		func(id string, ver uint64) { cleared[id] = ver },
		func(id string, v row, _, epoch uint64) {
			if epoch != 2 {
				t.Errorf("epoch = %d, want 2", epoch)
			}
			order = append(order, id)
			pushed[id] = v
		},
	})

	wantOrder := []string{"s-new-dropped", "s-updated-merged", "g-local-revoked"}
	if !slices.Equal(order, wantOrder) {
		t.Fatalf("pushed = %v, want %v", order, wantOrder)
	}
	if got, ok := st.rows["s-new-dropped"]; !ok || got.Model != "opus" {
		t.Fatalf("(a) dropped new session not restored: ok=%v %+v", ok, got)
	}
	if got := st.rows["s-updated-merged"]; got.Model != "opus" || !slices.Equal(got.SegmentInputs, []string{"hub-in"}) {
		t.Fatalf("(b) merged row = %+v, want opus + [hub-in]", got)
	}
	if got := pushed["s-updated-merged"]; got.Model != "opus" || !slices.Equal(got.SegmentInputs, []string{"hub-in"}) {
		t.Fatalf("(b) pushed row = %+v, want opus + [hub-in]", got)
	}
	if !st.revoked["g-local-revoked"] || len(st.rows["g-local-revoked"].Guest) != 0 || pushed["g-local-revoked"].Guest == nil || len(pushed["g-local-revoked"].Guest) != 0 {
		t.Fatalf("(c) local guest revocation lost: revoked=%v row=%+v pushed=%+v", st.revoked["g-local-revoked"], st.rows["g-local-revoked"], pushed["g-local-revoked"])
	}
	if !st.revoked["g-remote-revoked"] || len(st.rows["g-remote-revoked"].Guest) != 0 || cleared["g-remote-revoked"] != 4 {
		t.Fatalf("(e) remote guest revocation not latched/cleared: revoked=%v row=%+v cleared=%v", st.revoked["g-remote-revoked"], st.rows["g-remote-revoked"], cleared)
	}
}

func TestReconcileRemoteReadonlyLostWriteAndProperty(t *testing.T) {
	type roRow struct {
		Model    string `json:"model"`
		Dispatch bool   `json:"dispatch_readonly,omitempty"`
		Runtime  string `json:"enforce_readonly_runtime,omitempty"`
		Sandbox  bool   `json:"enforce_readonly_os_sandbox,omitempty"`
	}
	runPass := func(pending []recordwire.PendingWrite, remote roRow) (cur roRow, sent []roRow, cleared bool) {
		reconcileRemote(map[string]roRow{"s": remote}, remoteReconcileDeps[roRow]{
			pending, 1,
			func(rows map[string]roRow) {
				if cur == (roRow{}) {
					cur = rows["s"]
				}
			},
			func(string) (roRow, bool, bool) { return cur, cur != (roRow{}), false },
			func(roRow) bool { return false },
			func(a, b roRow) bool { return a == b },
			func(string, uint64) { cleared = true },
			func(_ string, v roRow, _, _ uint64) { sent = append(sent, v) },
		})
		return cur, sent, cleared
	}

	local := roRow{Model: "m", Dispatch: true, Runtime: "agy", Sandbox: true}
	raw, _ := json.Marshal(local)
	pending := []recordwire.PendingWrite{{Session: "s", Version: 1, Payload: raw}}
	stored := roRow{Model: "m"}
	for i, wantSends := range []int{1, 1, 0} {
		cur, sent, cleared := runPass(pending, stored)
		if cur != local || len(sent) != wantSends || (wantSends > 0 && sent[0] != local) {
			t.Fatalf("reconnect %d: cur=%+v sent=%+v want=%+v sends=%d", i+1, cur, sent, local, wantSends)
		}
		if i == 1 {
			stored = sent[0]
		}
		if (i == 2) != cleared {
			t.Fatalf("reconnect %d: cleared=%v want=%v", i+1, cleared, i == 2)
		}
	}

	for name, want := range map[string]roRow{
		"builtin":  {Model: "m", Dispatch: true},
		"external": {Model: "m", Dispatch: true, Runtime: "agy", Sandbox: true},
	} {
		t.Run(name, func(t *testing.T) {
			rapid.Check(t, func(rt *rapid.T) {
				b, _ := json.Marshal(want)
				p := []recordwire.PendingWrite{{Session: "s", Version: 1, Payload: b}}
				for range rapid.IntRange(1, 5).Draw(rt, "reconnects") {
					var rem roRow
					switch rapid.IntRange(0, 2).Draw(rt, "remote") {
					case 0:
						rem = roRow{Model: "m"}
					case 1:
						rem = roRow{Model: "older"}
					case 2:
						rem = roRow{Model: "m", Runtime: "other"}
					}
					cur, sent, cleared := runPass(p, rem)
					if cur != want || len(sent) != 1 || sent[0] != want || cleared {
						rt.Fatalf("remote %+v: cur=%+v sent=%+v cleared=%v", rem, cur, sent, cleared)
					}
				}
				cur, sent, cleared := runPass(p, want)
				if cur != want || len(sent) != 0 || !cleared {
					rt.Fatalf("confirmed remote did not clear: cur=%+v sent=%+v cleared=%v", cur, sent, cleared)
				}
			})
		})
	}
}
