package autonomy

import (
	"testing"
)

type recordedTurn struct {
	machine, session, clientMsgID, process string
	turn                                   uint64
	ended                                  bool
}

type turnObserver struct {
	turns []recordedTurn
}

func (o *turnObserver) ObserveNodeTurn(machine, sessionID, clientMsgID, process string, turn uint64, ended bool) {
	o.turns = append(o.turns, recordedTurn{
		machine: machine, session: sessionID, clientMsgID: clientMsgID,
		process: process, turn: turn, ended: ended,
	})
}

func TestNoteNodeTurnJSONFansOutToObservers(t *testing.T) {
	engine := NewEngine()
	observer := &turnObserver{}
	engine.NoteNodeTurnJSON("box", []byte(`{"session_id":"conv-1","client_msg_id":"health-tell:t1","process":"p1","turn":2}`), observer)
	engine.NoteNodeTurnJSON("box", []byte(`{"session_id":"conv-1","process":"p1","turn":2,"ended":true}`), observer)

	if len(observer.turns) != 2 {
		t.Fatalf("observer reports = %+v", observer.turns)
	}
	start := observer.turns[0]
	if start.session != "conv-1" || start.clientMsgID != "health-tell:t1" ||
		start.process != "p1" || start.turn != 2 || start.ended {
		t.Fatalf("start report = %+v", start)
	}
	end := observer.turns[1]
	if !end.ended || end.session != "conv-1" || end.process != "p1" || end.turn != 2 {
		t.Fatalf("end report = %+v", end)
	}

	// Invalid JSON moves nothing and does not panic.
	engine.NoteNodeTurnJSON("box", []byte(`{not json`), observer)
	if len(observer.turns) != 2 {
		t.Fatalf("invalid report appended: %+v", observer.turns)
	}

	// Held and queued inputs wait behind the running turn: observers must not
	// bind them to that turn (the taint tracker still records its own state).
	engine.NoteNodeTurnJSON("box", []byte(`{"session_id":"conv-1","client_msg_id":"health-tell:t2","process":"p1","turn":2,"held":true}`), observer)
	engine.NoteNodeTurnJSON("box", []byte(`{"session_id":"conv-1","client_msg_id":"health-tell:t3","process":"p1","turn":2,"queued":true}`), observer)
	if len(observer.turns) != 2 {
		t.Fatalf("held/queued reports notified observers: %+v", observer.turns)
	}
}
