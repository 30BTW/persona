package integration_test

import "os"

// What the drill's brief allows of a kind of message.
const (
	once        = "once"
	atLeastOnce = "at least once"
	never       = "never"
	onceOrShown = "once, or shown as unknown"
)

// today is how often a message arrives now, for the cells where that is not exactly once ("never": not zero times). It
// is what the code does, not what it should do: some of these counts are known faults (#44214), and judge says which
// ones break the brief. A cell that changes fails the drill, so a move of the delivery code shows what it changed, and
// the fix of a fault corrects its count here.
var today = map[string]int{
	"TestQueuedAnswerLost/node_restarted,_transcript_25s_late":                                     2,
	"TestQueuedAnswerLost/node_restarted,_transcript_60s_late":                                     2,
	"TestQueuedAnswerLost/node_restarted,_transcript_unreadable":                                   2,
	"TestQueuedApprovalAnswerLost/node_restarted,_transcript_1m0s_late":                            2,
	"TestDirectApprovalAnswerLost/node_restarted,_conversation_idle":                               2,
	"TestDirectApprovalAnswerLost/node_up,_31m_turn":                                               2,
	"TestDirectApprovalAnswerLost/node_restarted,_5m_turn":                                         2,
	"approval result/2c answer lost, node restarted, transcript 60s late":                          2,
	"answer to a question/2c answer lost, node restarted, transcript 60s late":                     2,
	"answer to a question/4c queueing refused by the database, manager stopped":                    0,
	"card handed over/2a answer lost, node up":                                                     2,
	"card handed over/2b answer lost, node restarted":                                              2,
	"card handed over/2c answer lost, node restarted, transcript 60s late":                         2,
	"card handed over/3 delivered, removal not saved":                                              2,
	"card handed over/4c queueing refused by the database, manager stopped":                        0,
	"card handed over/4d queued, answer lost, manager stopped":                                     0,
	"card handed over/6 restart after everything was saved":                                        2,
	"card handed over/5 lease handed over during the send":                                         2,
	"quiet message woken on time/2c answer lost, node restarted, transcript 60s late":              2,
	"supervision that still holds/2c answer lost, node restarted, transcript 60s late":             2,
	"supervision that still holds/4c queueing refused by the database, manager stopped":            0,
	"message from another conversation/2c answer lost, node restarted, transcript 60s late":        2,
	"message from another conversation/4c queueing refused by the database, manager stopped":       0,
	"deployment failure/2c answer lost, node restarted, transcript 60s late":                       2,
	"deployment failure/4c queueing refused by the database, manager stopped":                      0,
	"real process killed/approval result sent at once, node restarted":                             2,
	"real process killed/message from another conversation, node restarted, transcript unreadable": 2,
	"TestUnsavedOwnerAnswer/database_error,_manager_stopped":                                       0,
	"approval continuation arrived twice/always allowed, the call":                                 2, // known fault: the grant, then the standing rule (#44214, fault 5)
	"TestUnsavedRefusalNotice":                                                                     0,
}

// judge compares cell with the brief and with today.
func (r *rig) judge(cell, class string, n int, note string) {
	r.t.Helper()
	kept := n == 1
	want := 1
	switch class {
	case atLeastOnce:
		kept = n >= 1
	case onceOrShown:
		kept, want = n <= 1, 0
	case never:
		kept, want = n == 0, 0
	}
	if v, ok := today[cell]; ok {
		want = v
	}
	verdict := "KEEPS"
	if !kept {
		verdict = "BREAKS"
	}
	layout := "document"
	if os.Getenv("PERSONA_RELAY_ROW_WRITES") == "1" {
		layout = "rows"
	}
	r.t.Logf("CELL\t%s\t%s\t%s\tarrived %d\t%s\t%s", cell, layout, class, n, verdict, note)
	if n != want {
		r.t.Errorf("CHANGED %s (%s): arrived %d time(s), today it is %d", cell, layout, n, want)
	}
}
