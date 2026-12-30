package assistant

import (
	"context"
	"encoding/json"
	"errors"
)

type codexThreadReadParams struct {
	ThreadID     string `json:"threadId"`
	IncludeTurns bool   `json:"includeTurns"`
}

type codexThreadReadReply struct {
	Thread struct {
		ID     string            `json:"id"`
		Turns  []codexThreadTurn `json:"turns"`
		Status json.RawMessage   `json:"status"`
	} `json:"thread"`
}

type codexThreadStatus struct {
	Type        string   `json:"type"`
	ActiveFlags []string `json:"activeFlags"`
}

type codexThreadTurn struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// ThreadInProgress queries the thread and reports whether it still has an
// in-progress turn.
func (c *CodexConn) ThreadInProgress(ctx context.Context) (bool, error) {
	c.mu.Lock()
	thread, turnID := c.threadID, c.turnID
	c.mu.Unlock()
	if thread == "" {
		return false, errors.New("no Codex thread to read")
	}
	var reply codexThreadReadReply
	// Full history can exceed the runner stdout line limit and stop a live app-server.
	if err := c.Call(ctx, "thread/read", codexThreadReadParams{ThreadID: thread, IncludeTurns: false}, &reply); err != nil {
		return false, err
	}
	if reply.Thread.ID != thread || reply.Thread.Turns == nil {
		return false, errors.New("incomplete or mismatched Codex thread/read response")
	}
	if reply.Thread.Status != nil {
		var status codexThreadStatus
		if err := json.Unmarshal(reply.Thread.Status, &status); err != nil {
			return false, err
		}
		switch status.Type {
		case "active", "notLoaded", "systemError":
			return true, nil
		case "idle":
			if len(status.ActiveFlags) != 0 {
				return true, nil
			}
		default:
			return false, errors.New("Codex thread/read returned an unknown thread status")
		}
	}
	inProgress, localTurnEnded := false, false
	for _, turn := range reply.Thread.Turns {
		if turn.ID == "" {
			return false, errors.New("Codex thread/read returned a turn without an ID")
		}
		switch turn.Status {
		case "inProgress":
			inProgress = true
		case "completed", "interrupted", "failed":
			localTurnEnded = localTurnEnded || turn.ID == turnID
		default:
			return false, errors.New("Codex thread/read returned an unknown turn status")
		}
	}
	if reply.Thread.Status == nil && !inProgress && !localTurnEnded {
		return false, errors.New("Codex thread/read omitted thread status and the tracked terminal turn")
	}
	return inProgress, nil
}
