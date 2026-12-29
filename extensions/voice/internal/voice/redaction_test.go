package voice

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket"
)

type errorFrameLink struct {
	frame string
}

func (l *errorFrameLink) Read(context.Context) (websocket.MessageType, []byte, error) {
	return websocket.MessageText, []byte(l.frame), nil
}
func (l *errorFrameLink) Write(context.Context, websocket.MessageType, []byte) error { return nil }
func (l *errorFrameLink) Close(websocket.StatusCode, string) error                   { return nil }
func (l *errorFrameLink) CloseNow() error                                            { return nil }

func TestProviderErrorsRedactKey(t *testing.T) {
	const secret = "sk-provider-secret-123"
	t.Run("handshake error body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"message":"rejected key `+secret+`"}}`)
		}))
		defer srv.Close()
		p := &Provider{ID: "rt", URL: strings.Replace(srv.URL, "http://", "ws://", 1) + "/v1/live", Dialect: DialectLive, Key: secret}
		up, err := dialUpstream(context.Background(), p, liveWire{}, "m")
		if up != nil {
			_ = up.CloseNow()
		}
		if err == nil || !strings.Contains(err.Error(), "[redacted]") || strings.Contains(err.Error(), secret) {
			t.Fatalf("dialUpstream error leaked or did not redact key: %v", err)
		}
	})
	t.Run("session start error event", func(t *testing.T) {
		up := &errorFrameLink{frame: `{"type":"error","error":{"message":"rejected key ` + secret + `","code":"invalid_request"}}`}
		p := &Provider{ID: "rt", Dialect: DialectLive, Key: secret}
		_, err := startUpstream(context.Background(), up, liveWire{}, p, session{Model: "m"})
		if err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "[redacted]") {
			t.Fatalf("startUpstream error leaked or did not redact key: %v", err)
		}
	})
	t.Run("session error log and down text", func(t *testing.T) {
		var logs bytes.Buffer
		c := &conversation{
			pl:      &Plugin{logger: log.New(&logs, "", 0)},
			p:       &Provider{Key: secret},
			out:     make(chan outFrame, 8),
			unacked: map[string]*sentWords{},
		}
		c.mu.Lock()
		c.handleLocked(0, event{kind: evError, code: "invalid_request", param: "key=" + secret, text: "rejected key " + secret})
		down := c.down.text
		c.mu.Unlock()
		if strings.Contains(logs.String(), secret) || strings.Contains(down, secret) || !strings.Contains(logs.String(), "[redacted]") {
			t.Fatalf("log or down text leaked key: log=%q down=%q", logs.String(), down)
		}
	})
	t.Run("dictation error log param", func(t *testing.T) {
		var logs bytes.Buffer
		c := &conversation{
			pl:        &Plugin{logger: log.New(&logs, "", 0)},
			p:         &Provider{Key: secret},
			out:       make(chan outFrame, 8),
			dictation: true,
		}
		c.mu.Lock()
		c.handleLocked(0, event{kind: evError, code: "invalid_request", param: "key=" + secret, text: "plain"})
		c.mu.Unlock()
		if strings.Contains(logs.String(), secret) || !strings.Contains(logs.String(), "[redacted]") {
			t.Fatalf("dictation log leaked param key: log=%q", logs.String())
		}
	})
	t.Run("models status body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"message":"rejected key `+secret+`"}}`)
		}))
		defer srv.Close()
		p := &Provider{ID: "rt", URL: strings.Replace(srv.URL, "http://", "ws://", 1) + "/v1/live", Key: secret}
		var out map[string]any
		err := getJSON(context.Background(), p, "/models", nil, &out)
		if err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "[redacted]") {
			t.Fatalf("getJSON error leaked or did not redact key: %v", err)
		}
	})
}

func TestPipelineErrorsRedactKeys(t *testing.T) {
	const chatKey, sttKey = "sk-chat-secret-123", "sk-stt-secret-456"
	p := &pipelineLink{
		chatKey:      chatKey,
		sttKey:       sttKey,
		out:          make(chan []byte, 8),
		closed:       make(chan struct{}),
		sessionCtx:   context.Background(),
		pendingTools: map[string]bool{},
	}
	p.emitError(codeUpstreamFailed, "chat: rejected key "+chatKey+" and "+sttKey)
	select {
	case raw := <-p.out:
		var f map[string]any
		if err := json.Unmarshal(raw, &f); err != nil {
			t.Fatal(err)
		}
		msg, _ := f["message"].(string)
		if strings.Contains(msg, chatKey) || strings.Contains(msg, sttKey) || !strings.Contains(msg, "[redacted]") {
			t.Fatalf("emitError message leaked or did not redact: %q", msg)
		}
	default:
		t.Fatal("emitError wrote nothing")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":{"message":"rejected key `+sttKey+`"}}`)
	}))
	defer srv.Close()
	p.sttURL, p.sttClient, p.sttModel = srv.URL, srv.Client(), "m"
	_, err := p.transcribePCM(context.Background(), 16000, make([]byte, 320))
	if err == nil || strings.Contains(err.Error(), sttKey) || !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("transcribePCM error leaked or did not redact: %v", err)
	}

	_, err = p.readSSEChatResponse(context.Background(),
		strings.NewReader(`data: {"error":{"message":"rejected key `+chatKey+`"}}`+"\n"), "pipe-1", &strings.Builder{})
	if err == nil || strings.Contains(err.Error(), chatKey) || !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("readSSEChatResponse error leaked or did not redact: %v", err)
	}
}
