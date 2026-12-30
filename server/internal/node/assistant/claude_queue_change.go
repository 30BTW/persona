package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/rpc"
)

type queueChange struct {
	items   []agentexec.ProcessInput
	pending map[agentexec.MessageID]bool
	finish  func([]string) error
}

// stageChange records items under their original client identities. The CLI
// lifecycle UUID changes on every rewrite.
func stageChange(ctx context.Context, journal string, items []agentexec.ProcessInput) (*queueChange, error) {
	c := &queueChange{items: items, pending: map[agentexec.MessageID]bool{}}
	var lines []json.RawMessage
	for _, item := range items {
		line, err := json.Marshal(map[string]any{"uuid": string(item.ID), "sent_at": time.Now(), "client_msg_id": item.DeliveryID, "text": item.Text, "images": item.Images})
		if err != nil {
			return nil, err
		}
		lines = append(lines, line)
	}
	finish, err := tuisubmit.StageQueueChange(ctx, journal, lines)
	if err != nil {
		return nil, err
	}
	c.finish = finish
	return c, nil
}

// An acknowledged urgent write must never turn into a retryable send error.
// The original inputs have their own durable unconfirmed reports.
type acceptedUrgent struct{ error }

func UrgentAccepted(err error) bool {
	var accepted acceptedUrgent
	return errors.As(err, &accepted)
}

// UrgentRefused is err unless the urgent message went in: then only the moved ones are in doubt, and their reports say so.
func UrgentRefused(err error) error {
	if UrgentAccepted(err) {
		return nil
	}
	return err
}

// unplacedUrgent: an urgent message did not go in ahead of the ones that wait, or its receipt is lost. The process works
// on, so its sender neither ends it nor sends the message again.
type unplacedUrgent struct{ error }

func (e unplacedUrgent) Unwrap() error { return e.error }

// UrgentUnplaced: a send failed with that, and is to leave the process alone.
func UrgentUnplaced(err error) bool {
	var unplaced unplacedUrgent
	return errors.As(err, &unplaced)
}

func (c *queueChange) settle(accepted bool, failures ...error) error {
	cause := errors.Join(failures...)
	var ids []string
	for _, item := range c.items {
		if c.pending[item.ID] {
			ids = append(ids, string(item.DeliveryID))
		}
	}
	if err := c.finish(ids); err != nil {
		cause = errors.Join(cause, err)
		ids = nil
		for _, item := range c.items {
			ids = append(ids, string(item.DeliveryID))
		}
	}
	if cause == nil {
		return nil
	}
	if len(ids) == 0 {
		return fmt.Errorf("urgent input write unconfirmed: %w", cause)
	}
	message := fmt.Sprintf("queue outcome unconfirmed for %q: %v", ids, cause)
	if accepted {
		return acceptedUrgent{fmt.Errorf("urgent input accepted; %s", message)}
	}
	code := "assistant_control_failed"
	var refused *rpc.Error
	if errors.As(cause, &refused) {
		code = refused.Code
	}
	return errors.Join(queueRefusal(code, message, map[string]any{"delivered": "unknown"}), cause)
}

// Cancel from the tail. If a cancellation fails, the untouched prefix is
// already in place and the confirmed suffix can simply be appended.
func (p *Process) insertUrgent(ctx context.Context, in agentexec.ProcessInput, items []agentexec.ProcessInput, journal string) (requeued bool, err error) {
	c, err := stageChange(ctx, journal, items)
	if err != nil {
		return false, err
	}
	var displaced []agentexec.ProcessInput
	var cause error
	for _, w := range slices.Backward(items) {
		ok, err := p.CancelQueued(ctx, string(w.ID))
		if ok || err != nil {
			c.pending[w.ID] = true
		}
		if err != nil {
			cause = err
			break
		}
		if ok {
			displaced = append(displaced, w)
		}
	}
	accepted := false
	if cause == nil {
		cause = p.writeInput(in)
		accepted = cause == nil
	}
	for _, w := range slices.Backward(displaced) {
		if err := p.writeQueuedAgain(w); err != nil {
			cause = errors.Join(cause, err)
			continue
		}
		delete(c.pending, w.ID)
	}
	return true, c.settle(accepted, cause)
}

// CancellationResult distinguishes a negative answer from a missing one.
func CancellationResult(raw json.RawMessage, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	var answer struct {
		Cancelled *bool `json:"cancelled"`
	}
	if json.Unmarshal(raw, &answer) != nil || answer.Cancelled == nil {
		return false, errors.New("missing cancellation acknowledgement")
	}
	return *answer.Cancelled, nil
}
