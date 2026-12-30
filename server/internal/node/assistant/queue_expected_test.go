package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/rpc"
)

type zhWriter struct{ *httptest.ResponseRecorder }

func (zhWriter) Lang() i18n.Lang { return i18n.ZhHans }

// wantQueueChanged fails unless err reaches a Chinese client as queue_changed, in its language.
func wantQueueChanged(t *testing.T, err error) {
	t.Helper()
	var refused *rpc.Error
	if !errors.As(err, &refused) {
		t.Fatalf("edit = %v, want a refusal", err)
	}
	rec := httptest.NewRecorder()
	apierr.Call(zhWriter{rec}, err)
	var body struct{ Code, Error string }
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	const words = "排队消息在此期间已有变化，因此没有进行任何更改。请查看最新的排队消息后再试。" // i18n-ignore
	if rec.Code != http.StatusConflict || body.Code != "queue_changed" || body.Error != words {
		t.Fatalf("a Chinese client hears %d %+v", rec.Code, body)
	}
}

// queueCLI is Claude Code with messages waiting: it takes back the ones it is asked for, and queues what is written.
type queueCLI struct {
	p    *Process
	ids  []string
	tags []string // of the messages that wait, each its content
}

func (c *queueCLI) Write(b []byte) (int, error) {
	var line struct {
		UUID      string
		RequestID string `json:"request_id"`
		Request   struct {
			MessageUUID string `json:"message_uuid"`
		}
		Message struct{ Content []struct{ Text string } }
	}
	if err := json.Unmarshal(b, &line); err != nil {
		return 0, err
	}
	if line.UUID != "" {
		c.ids, c.tags = append(c.ids, line.UUID), append(c.tags, line.Message.Content[0].Text)
		c.p.CommandLifecycle(line.UUID, "queued")
		return len(b), nil
	}
	i := slices.Index(c.ids, line.Request.MessageUUID)
	if i >= 0 {
		c.ids, c.tags = slices.Delete(c.ids, i, i+1), slices.Delete(c.tags, i, i+1)
	}
	c.p.ControlResponse(agentexec.ControlResponse{RequestID: agentexec.ControlRequestID(line.RequestID), Subtype: "success", Response: agentexec.ControlPayload(json.RawMessage(fmt.Sprintf(`{"cancelled":%v}`, i >= 0)))})
	return len(b), nil
}
func (c *queueCLI) Close() error { return nil }

// queueOf is a process whose CLI holds a message for each text, tagged with its place.
func queueOf(t interface{ Fatal(...any) }, texts ...string) (*Process, *queueCLI) {
	c := &queueCLI{}
	c.p = newProcess(agentexec.ProcessStart{Agent: "claude", Stdin: c})
	for i, text := range texts {
		in := agentexec.ProcessInput{Text: text, Content: agentexec.MessageContent(contentOf([]map[string]any{{"type": "text", "text": fmt.Sprint(i)}}))}
		if err := c.p.WriteInput(in); err != nil {
			t.Fatal(err)
		}
	}
	return c.p, c
}

// An edit chosen on a queue that is another by now is refused with nothing changed, and one made on the new queue takes
// out only its target.
func TestQueueEditRefusesAnotherQueueThanExpected(t *testing.T) {
	p, cli := queueOf(t, "A", "B")
	_, edited, err := p.EditQueue(t.Context(), []int{}, []string{"A"})
	if wantQueueChanged(t, err); edited || !slices.Equal(cli.tags, []string{"0", "1"}) {
		t.Fatalf("queue %q; want both kept", cli.tags)
	}
	if edit, edited, err := p.EditQueue(t.Context(), []int{1}, []string{"A", "B"}); err != nil || !edited || !slices.Equal(edit.Queue, []string{"A", "B"}) || !slices.Equal(cli.tags, []string{"1"}) {
		t.Fatalf("edit = %+v, %v, queue %q; want only B kept", edit, err, cli.tags)
	}
	_, _, err = p.EditQueue(t.Context(), []int{}, []string{}) // an empty expected queue is one too
	wantQueueChanged(t, err)
	if _, _, err := p.EditQueue(t.Context(), []int{}, nil); err != nil || len(cli.tags) != 0 {
		t.Fatalf("an app that names no queue = %v, queue %q; want it emptied as before", err, cli.tags)
	}
}

// The Codex queue is checked against the same read its deletions come from.
func TestCodexQueueEditRefusesAnotherQueueThanExpected(t *testing.T) {
	var methods []string
	call := func(_ context.Context, method string, _ json.RawMessage, out any) error {
		methods = append(methods, method)
		return json.Unmarshal([]byte(`{"data":[{"id":"1","input":[{"type":"text","text":"A"}]},{"id":"2","input":[{"type":"text","text":"B"}]}]}`), out)
	}
	_, err := CodexEditQueue(t.Context(), call, nil, "thread", []int{1}, []string{"B"}, func() string { return "" })
	if wantQueueChanged(t, err); len(methods) != 1 {
		t.Fatalf("calls %q; want the read only", methods)
	}
}

// contentOf is a message's content as it goes into Claude Code.
func contentOf(blocks []map[string]any) agentexec.MessageContent {
	b, _ := json.Marshal(blocks)
	return agentexec.MessageContent(b)
}
