// Wave 12-3b Codex queue wire reads behind a raw-JSON call seam: page
// pagination and the running-turn state. CodexConn.Call takes the legacy
// untyped request map, which its caller converts to.
package assistant

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
)

// CodexInputTextRaw joins the text items of an outgoing input payload the
// same way CodexQueueEntry.Text does, for the optimistic queue cache warm.
func CodexInputTextRaw(raw []byte) string {
	var input []map[string]any
	if json.Unmarshal(raw, &input) != nil {
		return ""
	}
	var out []string
	for _, in := range input {
		if t, _ := in["type"].(string); t != "text" {
			continue
		}
		if txt, _ := in["text"].(string); txt != "" {
			out = append(out, txt)
		}
	}
	return strings.Join(out, "\n")
}

// CodexQueueCallFunc performs one app-server JSON-RPC call, decoding the
// response into out. params is the already-marshaled request document.
type CodexQueueCallFunc func(ctx context.Context, method string, params json.RawMessage, out any) error

// ErrCodexQueueTooManyPages reports that the queue exceeded the shared page
// cap while looking for a unique message.
var ErrCodexQueueTooManyPages = codexQueueTooManyPagesError{}

type codexQueueTooManyPagesError struct{}

func (codexQueueTooManyPagesError) Error() string {
	return "Codex's queue has too many pages to check for a unique message."
}

// ListCodexQueue pages through thread/queue/list until the cursor is empty or
// the shared page cap is reached.
func ListCodexQueue(ctx context.Context, call CodexQueueCallFunc, threadID string) ([]CodexQueueEntry, error) {
	var all []CodexQueueEntry
	cursor := ""
	for range codexqueue.MaxQueuePages {
		params := map[string]any{"threadId": threadID}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, _ := json.Marshal(params)
		var page CodexQueuePage
		if err := call(ctx, "thread/queue/list", raw, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Entries()...)
		if page.NextCursor() == "" {
			return all, nil
		}
		cursor = page.NextCursor()
	}
	return nil, ErrCodexQueueTooManyPages
}

// CodexTurnState resolves a running turn id and the paused-after-interruption
// flag from the app-server's thread/read, mirroring codexRemote.turnState.
func CodexTurnState(ctx context.Context, call CodexQueueCallFunc, threadID string) (turnID string, interrupted bool, ok bool) {
	var reply struct {
		Thread struct {
			Turns []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"turns"`
		} `json:"thread"`
	}
	params, _ := json.Marshal(map[string]any{
		"threadId": threadID, "includeTurns": true,
	})
	if err := call(ctx, "thread/read", params, &reply); err != nil {
		return "", false, false
	}
	for _, t := range reply.Thread.Turns {
		if t.Status == "inProgress" {
			return t.ID, false, true
		}
	}
	if n := len(reply.Thread.Turns); n > 0 {
		return "", reply.Thread.Turns[n-1].Status == "interrupted", true
	}
	return "", false, true
}
