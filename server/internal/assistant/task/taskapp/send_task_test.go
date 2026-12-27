package taskapp

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestRapidCheckSendTaskPreconditions(t *testing.T) {
	statuses := []string{
		"",
		proto.StatusIdle,
		proto.StatusDone,
		proto.StatusWorking,
		proto.StatusBlocked,
		proto.StatusOffline,
		proto.StatusInterrupted,
		proto.StatusUnknown,
	}
	states := []string{
		"",
		proto.StateIdle,
		proto.StateUnread,
		proto.StateWorking,
		proto.StateNeedsYou,
		proto.StateOffline,
		proto.StateUnknown,
	}

	rapid.Check(t, func(t *rapid.T) {
		stopped := rapid.Bool().Draw(t, "stopped")
		archived := rapid.Bool().Draw(t, "archived")
		deleted := rapid.Bool().Draw(t, "deleted")
		open := rapid.Bool().Draw(t, "open")
		createOnly := rapid.Bool().Draw(t, "createOnly")
		withNoSent := rapid.Bool().Draw(t, "withNoSent")
		starting := rapid.Bool().Draw(t, "starting")
		status := rapid.SampledFrom(statuses).Draw(t, "status")
		state := rapid.SampledFrom(states).Draw(t, "state")
		bgWorking := rapid.Bool().Draw(t, "backgroundWorking")
		pending := rapid.IntRange(-1, 5).Draw(t, "pendingInteractions")

		sess := proto.Session{
			SessionID:           "wrk00001",
			Archived:            archived,
			Starting:            starting,
			Status:              status,
			State:               state,
			BackgroundWorking:   bgWorking,
			PendingInteractions: pending,
		}
		if deleted {
			sess.SetDeleted(true)
		}

		label := "Agent wrk00001"
		err := CheckSendTaskPreconditions(label, sess, stopped, open, createOnly, withNoSent)

		wantArchivedOrDeleted := !stopped && (archived || deleted)
		wantBusyOrWaiting := starting ||
			status == proto.StatusWorking ||
			status == proto.StatusBlocked ||
			state == proto.StateWorking ||
			state == proto.StateNeedsYou ||
			bgWorking ||
			pending > 0
		wantErr := wantArchivedOrDeleted || (createOnly && (open || wantBusyOrWaiting))

		if (err != nil) != wantErr {
			t.Fatalf("err=%v, wantErr=%v (stopped=%v archived=%v deleted=%v open=%v createOnly=%v starting=%v status=%q state=%q bg=%v pending=%d)",
				err, wantErr, stopped, archived, deleted, open, createOnly, starting, status, state, bgWorking, pending)
		}
		if err == nil {
			return
		}
		msg := err.Error()
		if !strings.HasPrefix(msg, label+" ") {
			t.Fatalf("error %q missing label prefix %q", msg, label)
		}
		if gotSuffix := strings.HasSuffix(msg, "; nothing was sent"); gotSuffix != withNoSent {
			t.Fatalf("error %q suffix=%v, want withNoSent=%v", msg, gotSuffix, withNoSent)
		}
		switch {
		case wantArchivedOrDeleted:
			if !strings.Contains(msg, "archived or deleted") {
				t.Fatalf("expected archived/deleted reason, got %q", msg)
			}
		case open:
			if !strings.Contains(msg, "already assigned to an open task") || !strings.Contains(msg, "create_only") {
				t.Fatalf("expected open-task create_only reason, got %q", msg)
			}
		default:
			if !strings.Contains(msg, "busy or waiting for input") || !strings.Contains(msg, "create_only") {
				t.Fatalf("expected busy/waiting create_only reason, got %q", msg)
			}
		}
	})
}

// Regression cases recorded from #44570 / #44671: node startup rows carry StatusIdle with Starting=true
// (server/internal/node/starting.go), and blocked sessions can carry StatusBlocked without a derived StateNeedsYou.
func TestCheckSendTaskPreconditionsStartingAndBlockedRegressions(t *testing.T) {
	t.Run("starting session with StatusIdle rejected under create_only", func(t *testing.T) {
		sess := proto.Session{
			SessionID:        "wrk00001",
			Status:           proto.StatusIdle,
			State:            proto.StateIdle,
			Starting:         true,
			StartedByPersona: true,
		}
		err := CheckSendTaskPreconditions("Agent wrk00001", sess, false, false, true, true)
		if err == nil || !strings.Contains(err.Error(), "busy or waiting for input") || !strings.Contains(err.Error(), "create_only") || !strings.HasSuffix(err.Error(), "; nothing was sent") {
			t.Fatalf("expected create_only busy/waiting refusal for starting session, got %v", err)
		}
		if err := CheckSendTaskPreconditions("Agent wrk00001", sess, false, false, false, true); err != nil {
			t.Fatalf("non-create_only send should not reject starting session: %v", err)
		}
	})

	t.Run("StatusBlocked without StateNeedsYou rejected under create_only", func(t *testing.T) {
		for _, state := range []string{"", proto.StateIdle, proto.StateUnread} {
			sess := proto.Session{
				SessionID: "wrk00001",
				Status:    proto.StatusBlocked,
				State:     state,
			}
			err := CheckSendTaskPreconditions("Agent wrk00001", sess, false, false, true, false)
			if err == nil || !strings.Contains(err.Error(), "busy or waiting for input") || !strings.Contains(err.Error(), "create_only") || strings.HasSuffix(err.Error(), "; nothing was sent") {
				t.Fatalf("state=%q: expected create_only busy/waiting refusal for StatusBlocked, got %v", state, err)
			}
			if err := CheckSendTaskPreconditions("Agent wrk00001", sess, false, false, false, false); err != nil {
				t.Fatalf("state=%q: non-create_only send should not reject StatusBlocked: %v", state, err)
			}
		}
	})

	t.Run("idle unassigned non-starting session admitted under create_only", func(t *testing.T) {
		for _, status := range []string{proto.StatusIdle, proto.StatusDone} {
			sess := proto.Session{
				SessionID: "wrk00001",
				Status:    status,
				State:     proto.StateIdle,
			}
			if err := CheckSendTaskPreconditions("Agent wrk00001", sess, false, false, true, true); err != nil {
				t.Fatalf("status=%q: idle unassigned session should be admitted, got %v", status, err)
			}
		}
	})
}
