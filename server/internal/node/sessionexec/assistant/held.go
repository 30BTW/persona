package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type sendingHeldKey struct{}

// HeldID is the held message ctx sends (SendHeld), which waits for none of them; "" for any other send.
func HeldID(ctx context.Context) assistantwire.RewindHeldID {
	id, _ := ctx.Value(sendingHeldKey{}).(assistantwire.RewindHeldID)
	return id
}

// HeldRecords is where the messages held for a conversation are stored. Each change is one write.
type HeldRecords interface {
	// NextHeld is the first message still to be sent. A message from before they had ids gets one.
	NextHeld(session string) (assistantwire.RewindHeld, bool)
	HeldMessages(session string) []assistantwire.RewindHeld
	// FailedHeld notes that a try of the message, begun at started, failed for reason, and says whether it is given up:
	// it was the last one (final), or its time is up.
	FailedHeld(session string, id assistantwire.RewindHeldID, started time.Time, reason string, final bool) (over bool)
	// DropHeld forgets the message: it went in, or the manager has it.
	DropHeld(session string, id assistantwire.RewindHeldID)
}

// A held message ends in one of two ways, once: it went in, or the manager lists it as not delivered. Until then the stored list has
// it. The steps, in this order:
//
//  1. It is sent while it has no Refused, in its order (SendHeld).
//  2. Giving it up is a decision of the store: only once the manager has stored it (storedHeld) does anything behind it move on, and is
//     the manager asked to list it. A later node that reads the store decides the same.
//  3. The manager is asked apart from that (GiveBackHeld), for as long as it takes. No message waits for it.

// HeldWaits says whether any of held is still to be sent.
func HeldWaits(held []assistantwire.RewindHeld) bool {
	return slices.ContainsFunc(held, func(m assistantwire.RewindHeld) bool { return m.Refused == "" })
}

// BeginBehindHeld is begin, the turn of a newer message at conversation's input, once nothing is held any more: messages may
// be held again while it waits for its turn. replay sends them and says whether one is left that it has to stay behind; then it is
// refused as busy, which the manager keeps for later. waits says whether one came since.
func BeginBehindHeld(waits func() bool, replay func() error, begin func() (func(), error), lang i18n.Lang) (func(), error) {
	for {
		if err := replay(); err != nil {
			data, _ := json.Marshal(struct {
				Delivered string                   `json:"delivered"`
				Reason    assistantwire.BusyReason `json:"reason"`
				Retryable bool                     `json:"retryable"`
			}{"none", assistantwire.BusyReasonTurn, true})
			return nil, &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: i18n.T(lang, "rpc-errors.assistant_held_ahead"), Data: data}
		}
		release, err := begin()
		if err != nil || !waits() {
			return release, err
		}
		release()
	}
}

const (
	heldSendTimeout  = 150 * time.Second // as a lost task's message
	heldStoreTimeout = 20 * time.Second  // as state.load
	heldKeepTimeout  = 30 * time.Second
)

var errNoManager = errors.New("no manager to keep the refused messages")

// SendHeld sends conversation session its held messages, one at a time and in order, while the connection conn lasts (nil: the node never
// served). It returns nil once each went in or is given up; after an error the caller tries again (sessionexec.Again), and what is
// newer waits. send returns nil for a message that is in already, and its context ends when the message's time is up, so a try after
// that only finds out whether it went in. Never sent are Persona's own automatic "Continue", since the rewind cut or stopped the turn
// it is for and nobody's words are lost with it, and one that the conversation refuses for good or that may have arrived.
func SendHeld(conn context.Context, rows HeldRecords, peer *rpc.Peer, session string, send func(context.Context, assistantwire.RewindHeld) error) error {
	if conn == nil {
		conn = context.Background()
	}
	for sure := []assistantwire.RewindHeldID(nil); ; {
		m, more := rows.NextHeld(session)
		var err error
		if sure, err = storedHeld(conn, rows, peer, session, sure); err != nil || !more {
			return err
		}
		if conn.Err() != nil {
			return conn.Err()
		}
		if strings.HasPrefix(string(m.ClientMsgID), "model-retry:") {
			rows.DropHeld(session, m.ID)
			continue
		}
		started := time.Now()
		until := started.Add(heldSendTimeout)
		if m.FailedAt != 0 && record.HeldDeadline(m).Before(until) {
			until = record.HeldDeadline(m)
		}
		ctx, cancel := context.WithDeadline(context.WithValue(conn, sendingHeldKey{}, m.ID), until)
		err = send(ctx, m)
		cancel()
		switch {
		case err == nil, !record.HasHeld(rows.HeldMessages(session), m.ID): // recorded as in, whatever failed after that
			rows.DropHeld(session, m.ID)
		case conn.Err() != nil:
			return conn.Err()
		case !rows.FailedHeld(session, m.ID, started, reasonOf(err), heldRefused(err) || sessionexec.MaybeDelivered(err)):
			return err
		}
	}
}

// storedHeld returns the messages that are given up once the manager's store says so too, or an error. sure are the ones it said so of
// before. state.put has no answer, but state.load reads what was put before it (as saveStopCause goes by). A stored message whose
// time is up is given up for whoever reads it, with or without Refused.
func storedHeld(conn context.Context, rows HeldRecords, peer *rpc.Peer, session string, sure []assistantwire.RewindHeldID) ([]assistantwire.RewindHeldID, error) {
	var ids []assistantwire.RewindHeldID
	for _, m := range record.RefusedHeld(rows.HeldMessages(session)) {
		ids = append(ids, m.ID)
	}
	if !slices.ContainsFunc(ids, func(id assistantwire.RewindHeldID) bool { return !slices.Contains(sure, id) }) {
		return ids, nil
	}
	if peer == nil {
		return nil, errNoManager
	}
	ctx, cancel := context.WithTimeout(conn, heldStoreTimeout)
	defer cancel()
	var saved struct {
		Sessions map[string]struct {
			Held []assistantwire.RewindHeld `json:"rewind_held"`
		} `json:"sessions"`
	}
	if err := peer.Call(ctx, "state.load", map[string]string{"stop_session_id": session}, &saved); err != nil {
		return nil, fmt.Errorf("whether a given up message is stored: %w", err)
	}
	held := saved.Sessions[session].Held
	for _, id := range ids {
		i := slices.IndexFunc(held, func(m assistantwire.RewindHeld) bool { return m.ID == id })
		if i < 0 && !record.HasHeld(rows.HeldMessages(session), id) {
			continue // the manager listed it, and it was forgotten since
		}
		// One the list does not have is not stored either: the write that added it failed, and is tried again.
		if i < 0 || held[i].Refused == "" && (held[i].FailedAt == 0 || time.Now().Before(record.HeldDeadline(held[i]))) {
			return nil, errors.New("the manager has not stored yet that a message is given up")
		}
	}
	return ids, nil
}

// RunHeld is SendHeld for one caller at a time, waiting for its turn while ctx lasts. What did not go in is tried again as long as conn lasts,
// by itself, and so is having the manager list what is given up: that is apart (GiveBackHeld), and RunHeld does not wait for it.
func RunHeld(ctx, conn context.Context, rows HeldRecords, peer *rpc.Peer, x *sessionexec.Directory, session string, logf func(string, ...any), send func(context.Context, assistantwire.RewindHeld) error) error {
	release, err := x.Held().Enter(ctx, session)
	if err != nil {
		return err
	}
	err = SendHeld(conn, rows, peer, session, send)
	release()
	if err != nil {
		logf("assistant %s: messages held for a rewind did not go in again yet: %v", session, err)
		x.HeldAgain().Run(conn, session, func() bool { return RunHeld(conn, conn, rows, peer, x, session, logf, send) == nil })
	}
	if len(record.RefusedHeld(rows.HeldMessages(session))) > 0 {
		x.HeldAgain().Now(conn, "given up: "+session, func() bool {
			err := GiveBackHeld(conn, rows, peer, session)
			if err != nil {
				logf("assistant %s: %v", session, err)
			}
			return err == nil
		})
	}
	return err
}

// GiveBackHeld has the manager on peer list every message that is given up, and forgets it. The manager knows one it has already by its id,
// so a call whose answer was lost is made again.
func GiveBackHeld(conn context.Context, rows HeldRecords, peer *rpc.Peer, session string) error {
	if conn == nil {
		conn = context.Background()
	}
	ids, err := storedHeld(conn, rows, peer, session, nil)
	if err != nil {
		return err
	}
	for _, m := range record.RefusedHeld(rows.HeldMessages(session)) {
		if !slices.Contains(ids, m.ID) { // given up since: whoever did that asks again
			continue
		}
		q := assistantwire.HeldRefused{SessionID: wireids.SessionID(session), Message: m, Reason: m.Refused}
		ctx, cancel := context.WithTimeout(conn, heldKeepTimeout)
		err := peer.Call(ctx, assistantwire.NodeHeldRefused, q, nil)
		cancel()
		if err != nil {
			return fmt.Errorf("the manager did not keep a refused message: %w", err)
		}
		rows.DropHeld(session, m.ID)
	}
	return nil
}

// heldRefused says err refuses the message itself, and would every time: the conversation takes no more input, a file or skill
// it names is gone, or the refusal says that a retry does not help. Anything else (a start that failed, a manager that does not
// answer) passes, and the message waits.
func heldRefused(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) {
		return false
	}
	switch re.Code {
	case "conversation_retired", "file_unavailable", "skill_unavailable", proto.CodeLauncherIncompatible:
		return true
	}
	var data struct {
		Retryable *bool `json:"retryable"`
	}
	return json.Unmarshal(re.Data, &data) == nil && data.Retryable != nil && !*data.Retryable
}

func reasonOf(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Message
	}
	return err.Error()
}
