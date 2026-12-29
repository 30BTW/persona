package sessionops_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type ownerPlugin struct {
	client  *http.Client
	session string
	path    string
	mode    string
	cancel  context.CancelFunc
	done    chan struct{}
	errs    chan error
}

func ownerPluginPost(ctx context.Context, client *http.Client, operation string, body any, result any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://persona/claude-plugin/v1/"+operation, bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("plugin %s status %d", operation, res.StatusCode)
	}
	if result == nil {
		_, err = io.Copy(io.Discard, res.Body)
		return err
	}
	return json.NewDecoder(res.Body).Decode(result)
}

func appendOwnerTranscript(path string, line map[string]any) error {
	encoded, err := json.Marshal(line)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(encoded, '\n'))
	return err
}

func startOwnerPlugin(t *testing.T, n *testNode, inbox *claudeInbox, mode string) *ownerPlugin {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(filepath.Dir(n.socket), "hook.sock"))
	}}}
	p := &ownerPlugin{client: client, session: outsideID, path: inbox.transcript, mode: mode, done: make(chan struct{}), errs: make(chan error, 4)}
	poll := map[string]any{"session_id": outsideID, "plugin_version": "0.2.0", "engine_version": "2.1.329", "capabilities": []string{"busy_input"}, "wait_ms": 1}
	ctx, cancel := context.WithTimeout(n.ctx, patience)
	defer cancel()
	var initial struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := ownerPluginPost(ctx, client, "poll", poll, &initial); err != nil {
		t.Fatalf("register owner plugin: %v", err)
	}
	workerCtx, workerCancel := context.WithCancel(n.ctx)
	p.cancel = workerCancel
	go p.poll(workerCtx, poll)
	t.Cleanup(func() {
		workerCancel()
		client.Transport.(*http.Transport).CloseIdleConnections()
		select {
		case <-p.done:
		case <-time.After(patience):
			t.Error("owner plugin did not stop")
		}
	})
	return p
}

func (p *ownerPlugin) poll(ctx context.Context, poll map[string]any) {
	defer close(p.done)
	poll["wait_ms"] = 1000
	for ctx.Err() == nil {
		var answer struct {
			Messages []struct {
				ID   string `json:"id"`
				Text string `json:"text"`
			} `json:"messages"`
		}
		if err := ownerPluginPost(ctx, p.client, "poll", poll, &answer); err != nil {
			if ctx.Err() != nil || errors.Is(err, context.Canceled) {
				return
			}
			p.errs <- err
			return
		}
		for _, message := range answer.Messages {
			if err := p.take(ctx, message.ID, message.Text); err != nil {
				p.errs <- err
				return
			}
		}
	}
}

func (p *ownerPlugin) take(ctx context.Context, id, text string) error {
	switch p.mode {
	case "transcript":
		return appendOwnerTranscript(p.path, map[string]any{"type": "queue-operation", "operation": "enqueue", "content": text})
	case "ack":
		return ownerPluginPost(ctx, p.client, "ack", map[string]any{"session_id": p.session, "id": id, "submitted": true}, nil)
	case "direct":
		line := map[string]any{"type": "user", "origin": map[string]any{"kind": "plugin", "name": "persona", "asUser": true}, "message": map[string]any{"role": "user", "content": text}}
		if err := appendOwnerTranscript(p.path, line); err != nil {
			return err
		}
		return ownerPluginPost(ctx, p.client, "ack", map[string]any{"session_id": p.session, "id": id, "submitted": true}, nil)
	}
	return fmt.Errorf("unknown owner plugin mode %q", p.mode)
}

func (p *ownerPlugin) check(t *testing.T) {
	t.Helper()
	select {
	case err := <-p.errs:
		t.Fatalf("owner plugin: %v", err)
	default:
	}
}

func requireQueuedField(t *testing.T, got reply, want bool) map[string]any {
	t.Helper()
	if got.code != "" {
		t.Fatalf("session.send failed: %+v", got)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(got.result), &body); err != nil {
		t.Fatalf("session.send result %q: %v", got.result, err)
	}
	if body["ok"] != true {
		t.Fatalf("session.send body = %v", body)
	}
	queued, present := body["queued"]
	if want && (!present || queued != true) {
		t.Fatalf("queued receipt missing from %v", body)
	}
	if !want && present {
		t.Fatalf("queued must be absent, body = %v", body)
	}
	return body
}

func TestSendCCPluginQueueReceiptEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		queued     bool
	}{
		{name: "transcript enqueue without an ACK", mode: "transcript", queued: true},
		{name: "ACK without transcript evidence", mode: "ack"},
		{name: "direct plugin user record", mode: "direct"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := startNode(t, nil)
			home := filepath.Dir(n.codexHome)
			inbox := listenClaudeInbox(t, home)
			runOwnerClaude(t, home, inbox)
			n.configure()
			plugin := startOwnerPlugin(t, n, inbox, tc.mode)
			params := message("m-owner-" + tc.mode)
			params["text"] = "keep the owner turn moving"
			params["owner_input"] = true
			body := requireQueuedField(t, n.ask(send, outsideID, params), tc.queued)
			if body["delivered_as"] != "user_input" {
				t.Fatalf("delivery path = %v", body)
			}
			plugin.check(t)
		})
	}
}
