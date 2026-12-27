package codexdaemon

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// WhenBusy is what becomes of a message to a thread whose turn still runs. A thread at rest starts a turn with it,
// whichever it is.
type WhenBusy struct{ name string }

var (
	// Wait, the zero value, puts the message behind the turn, or into it when the app-server refuses to queue.
	Wait = WhenBusy{}
	// WaitOnly puts the message behind the turn or nowhere: its sender asked for that, or the turn waits for an answer.
	WaitOnly = WhenBusy{"wait only"}
	// Join puts the message into the turn. When that has just ended, the message starts the next one.
	Join = WhenBusy{"join"}
	// JoinOnly puts the message into the turn or nowhere: it answers what that turn asked.
	JoinOnly = WhenBusy{"join only"}
	// GiveWay sends nothing: ErrBusy.
	GiveWay = WhenBusy{"give way"}
	// CarryOutPlan sends nothing, for the confirmed plan is not the thread's last word any more: ErrPlanSuperseded. The
	// turn it starts at rest must have an id.
	CarryOutPlan = WhenBusy{"carry out plan"}
)

var (
	// ErrBusy: a message that gives way met a running turn. Nothing was sent.
	ErrBusy = errors.New("the Codex thread runs a turn")
	// ErrPlanSuperseded: the thread moved on since its plan was offered. Nothing was sent.
	ErrPlanSuperseded = errors.New("Codex plan is no longer pending")
)

// Message is one message to a thread, ready to be sent. It is not an agentexec.SendRequest: that one carries pictures
// and a choice between waiting and joining, and has no place for a skill, a saved picture or the rest of WhenBusy.
type Message = message

type message struct {
	Session string // whose thread it is, for BeginTurn
	Thread  string
	Now     ThreadState         // the thread as the caller read it once nothing else could change its settings
	ID      wireids.ClientMsgID // goes with a message that waits; the other two requests have no field for it
	// Skills, Text and Pictures are the input, in this order. An empty text is left out.
	Skills   []Skill
	Text     string
	Pictures []string // files on the app-server's computer
	WhenBusy WhenBusy
}

// Skill is a skill the message names, as the app-server lists it.
type Skill = skill

type skill struct{ Name, Path string }

// TurnSettings go with the message that starts a turn. A zero field is not sent.
type TurnSettings = turnSettings

type turnSettings struct {
	Model, Effort string
	Policy        codex.Turn
	Collaboration *codex.CollaborationMode
	// LeavesReadOnly is the caller's own note, never sent: the session only read until this turn.
	LeavesReadOnly bool
}

// Answer is how far a message got. Outcome is zero beside an error, which says whether the message may have arrived.
type Answer = answer

type answer struct {
	Outcome agentexec.SendOutcome
	// Began: BeginTurn marked the thread, with these settings. The caller takes the mark back, whatever came of it.
	Began    bool
	Settings TurnSettings
	Refused  bool   // the app-server itself refused the turn
	Turn     string // the turn the message started, "" when the app-server did not say
}

// Send puts m to its thread: behind the running turn, into it, or as a turn of its own. It has no time limit, and sends
// nothing again that may have arrived.
func (d TurnDriver) Send(ctx context.Context, m Message) (Answer, error) {
	if m.Now.status == proto.StatusWorking || m.Now.status == proto.StatusBlocked {
		if outcome, err := d.sendBusy(ctx, m); !errors.Is(err, errTurnEnded) {
			return Answer{Outcome: outcome}, err
		}
	}
	settings, err := d.conn.BeginTurn(ctx, m.Session, m.Thread)
	if err != nil {
		return Answer{}, err
	}
	sent := Answer{Began: true, Settings: settings}
	params := turnStart{Collaboration: settings.Collaboration, Effort: settings.Effort, Input: m.input(), Model: settings.Model, ThreadID: m.Thread}
	if approval, sandbox := settings.Policy.ProjectTurn(); approval != "" {
		params.Approval, params.Sandbox = approval, &sandbox
	}
	var reply struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	err = d.conn.Call(ctx, "turn/start", params, &reply)
	if err == nil && m.WhenBusy == CarryOutPlan && reply.Turn.ID == "" {
		err = errors.New("Codex returned no turn ID for the plan continuation")
	}
	if err != nil {
		_, sent.Refused = errors.AsType[refusedError](err)
		return sent, SendError(err)
	}
	sent.Outcome, sent.Turn = agentexec.SendDelivered, reply.Turn.ID
	return sent, nil
}

// errTurnEnded: the turn a message was to join had ended, so the message starts one.
var errTurnEnded = errors.New("the turn has ended")

func (d TurnDriver) sendBusy(ctx context.Context, m Message) (agentexec.SendOutcome, error) {
	switch m.WhenBusy {
	case CarryOutPlan:
		return 0, ErrPlanSuperseded
	case GiveWay:
		return 0, ErrBusy
	case Wait, WaitOnly:
		err := d.queue(ctx, m)
		if err == nil {
			return agentexec.SendQueued, nil
		}
		if _, refused := errors.AsType[refusedError](err); !refused {
			return 0, sessionexec.Uncertain(err)
		}
		if m.WhenBusy == WaitOnly {
			return 0, notSent("codex_refused", err.Error(), "")
		}
	}
	params := turnSteer{ExpectedTurnID: m.Now.turn, Input: m.input(), ThreadID: m.Thread}
	if params.ExpectedTurnID == "" {
		params.ExpectedTurnID = d.conn.ReadTurn(ctx, m.Thread) // one that already ran when Persona joined
	}
	if params.ExpectedTurnID == "" {
		return 0, notSent("codex_busy", "这个轮次仍在运行，但尚未收到轮次标识：稍后再发", "") // i18n-ignore
	}
	err := d.conn.Call(ctx, "turn/steer", params, nil)
	switch {
	case err == nil:
		return agentexec.SendDelivered, nil
	case m.WhenBusy != JoinOnly && TurnEnded(err):
		return 0, errTurnEnded
	}
	return 0, SendError(err)
}

// queue puts m behind the running turn. An error that is not the app-server's refusal leaves open whether it is there.
func (d TurnDriver) queue(ctx context.Context, m Message) error {
	var receipt struct {
		QueuedSubmission struct {
			ID string `json:"id"`
		} `json:"queuedSubmission"`
	}
	err := d.conn.Call(ctx, "thread/queue/add", queueAdd{ClientID: m.ID, Input: m.input(), ThreadID: m.Thread}, &receipt)
	if err == nil && receipt.QueuedSubmission.ID == "" {
		return errors.New("Codex returned no queued message receipt")
	}
	return err
}

type turnStart struct {
	Approval      string                   `json:"approvalPolicy,omitempty"`
	Collaboration *codex.CollaborationMode `json:"collaborationMode,omitempty"`
	Effort        string                   `json:"effort,omitempty"`
	Input         []inputItem              `json:"input"`
	Model         string                   `json:"model,omitempty"`
	Sandbox       *codex.SandboxPolicy     `json:"sandboxPolicy,omitempty"`
	ThreadID      string                   `json:"threadId"`
}

type turnSteer struct {
	ExpectedTurnID string      `json:"expectedTurnId"`
	Input          []inputItem `json:"input"`
	ThreadID       string      `json:"threadId"`
}

type queueAdd struct {
	ClientID wireids.ClientMsgID `json:"clientUserMessageId"`
	Input    []inputItem         `json:"input"`
	ThreadID string              `json:"threadId"`
}

// inputItem is one element of a request's input: a nil field is not one of its type.
type inputItem struct {
	Name         *string     `json:"name,omitempty"`
	Path         *string     `json:"path,omitempty"`
	Text         *string     `json:"text,omitempty"`
	TextElements *[]struct{} `json:"text_elements,omitempty"`
	Type         string      `json:"type"`
}

func (m Message) input() []inputItem {
	input := []inputItem{}
	for _, s := range m.Skills {
		input = append(input, inputItem{Type: "skill", Name: new(s.Name), Path: new(s.Path)})
	}
	if m.Text != "" {
		input = append(input, inputItem{Type: "text", Text: new(m.Text), TextElements: &[]struct{}{}})
	}
	for _, path := range m.Pictures {
		input = append(input, inputItem{Type: "localImage", Path: new(path)})
	}
	return input
}

// refusedError is an error the app-server answered with, unlike a connection that ended or a caller that gave up.
type refusedError interface {
	error
	RPCCode() int
}

// TurnEnded reports whether the app-server refused to put a message into a turn because none runs. Only then may the
// message start one: a lost answer could follow a delivery.
func TurnEnded(err error) bool {
	refused, ok := errors.AsType[refusedError](err)
	return ok && NoActiveTurn(refused.RPCCode(), refused.Error())
}

// WriterBusy is the refusal for an app-server that does not have the thread to itself, nil for any other error.
func WriterBusy(err error) error {
	refused, ok := errors.AsType[refusedError](err)
	if !ok || !WriterConflict(refused.RPCCode(), refused.Error()) {
		return nil
	}
	return notSent(assistantwire.CodeCodexWriterBusy, WriterBusyMessage, refused.Error())
}

// SendError says of a failed turn/start or turn/steer whether the message may have arrived. It surely did not when
// another process writes the thread, or when the app-server does not know the method or its parameters.
func SendError(err error) error {
	if busy := WriterBusy(err); busy != nil {
		return busy
	}
	if refused, ok := errors.AsType[refusedError](err); ok && (refused.RPCCode() == -32601 || refused.RPCCode() == -32602) {
		return notSent("codex_refused", refused.Error(), "")
	}
	return sessionexec.Uncertain(err)
}

func notSent(code, message, detail string) error {
	data, _ := json.Marshal(struct {
		Delivered string `json:"delivered"`
		Detail    string `json:"detail,omitempty"`
	}{sessionexec.DeliveredNone, detail})
	return &rpc.Error{Code: code, Message: message, Data: data}
}
