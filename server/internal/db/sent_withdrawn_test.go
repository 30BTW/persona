package db

import (
	"encoding/json"
	"testing"
)

// A message Claude Code took back before answering it (#24231): the node's echo record says so (its `withdrawn`
// time), the hub stores that record as it is, and the send stays delivered. It went into the terminal, and every hub
// version reads delivered as "never type a retry of this id again". A new state value would be taken for an unclaimed
// send by an older hub after a rollback, which would type the retry again (docs/protocol/rolling-upgrade-compatibility.md
// "Withdrawn messages").
func TestWithdrawnEchoKeepsTheSendDelivered(t *testing.T) {
	for _, tc := range []struct {
		name string
		sets Sets
	}{
		{"hub", HubSet},
		{"manager", ManagerSet},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			d, err := Attach(ctx, freshDatabase(t), tc.sets)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(d.Close)
			if err := d.migrate(ctx); err != nil {
				t.Fatal(err)
			}
			if state, err := d.ClaimSend(ctx, "m1", "box", "s1"); err != nil || state != "" {
				t.Fatalf("claim: %q %v", state, err)
			}
			if err := d.SettleSend(ctx, "m1", SendStateDelivered); err != nil {
				t.Fatal(err)
			}
			for _, echo := range []string{
				`{"session_id":"s1","client_msg_id":"m1","line":"u2"}`,
				`{"session_id":"s1","client_msg_id":"m1","line":"u2","withdrawn":"2026-12-06T10:00:00Z"}`,
			} {
				if err := d.RecordEcho(ctx, "m1", "box", json.RawMessage(echo)); err != nil {
					t.Fatal(err)
				}
			}
			var state, withdrawn string
			if err := d.pool.QueryRow(ctx, `SELECT state, coalesce(echo->>'withdrawn', '') FROM sent_messages
				WHERE client_msg_id = 'm1'`).Scan(&state, &withdrawn); err != nil {
				t.Fatal(err)
			}
			if state != SendStateDelivered || withdrawn == "" {
				t.Fatalf("state %q, withdrawn %q: want delivered with the withdrawal kept", state, withdrawn)
			}
			// What any hub's send path does with a retry of the id: it reads delivered (hub/send.go), never retypes.
			if again, err := d.ClaimSend(ctx, "m1", "box", "s1"); err != nil || again != SendStateDelivered {
				t.Fatalf("a retry claims %q %v", again, err)
			}
			// Handed back to a node that started again, with the withdrawal.
			echoes, err := d.Echoes(ctx, "box")
			if err != nil || len(echoes) != 1 {
				t.Fatalf("echoes: %v %v", echoes, err)
			}
			var back struct {
				Withdrawn string `json:"withdrawn"`
			}
			if json.Unmarshal(echoes[0], &back) != nil || back.Withdrawn == "" {
				t.Fatalf("handed back without the withdrawal: %s", echoes[0])
			}
		})
	}
}
