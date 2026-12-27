package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Home Assistant's WebSocket API (https://developers.home-assistant.io/docs/api/websocket): what the REST API does
// not have. The registries (entity_category, the device of an entity), the recorder's long-term statistics, the
// energy settings, and state changes as they happen (the watches, watch.go).
//
// One connection carries the commands (dialed when first needed, again after it drops); the watches hold their own.

var errWSAuth = errors.New("Home Assistant 的 WebSocket 不认这个令牌")

// wsMsg is one message from Home Assistant: a command's result, or an event of a subscription.
type wsMsg struct {
	ID      int             `json:"id"`
	Type    string          `json:"type"`
	Success bool            `json:"success"`
	Result  json.RawMessage `json:"result"`
	Event   json.RawMessage `json:"event"`
	Error   *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// wsConn is one authenticated connection: commands by id, their answers to whoever waits, events to the
// subscription's handler.
type wsConn struct {
	c     *websocket.Conn
	token string

	mu         sync.Mutex
	next       int
	pending    map[int]chan wsMsg
	subs       map[int]func(json.RawMessage)
	err        error // why it closed
	closedFlag bool
	done       chan struct{}
}

type wsAuthMsg struct {
	Type        string `json:"type"`
	AccessToken string `json:"access_token"`
}

type wsSubscribeMsg struct {
	ID        int    `json:"id"`
	Type      string `json:"type"`
	EventType string `json:"event_type"`
}

type wsDialFlight struct {
	done           chan struct{}
	w              *wsConn
	err            error
	leaderCanceled bool
}

// wsURL is the API's address: ws(s)://host[:port][/path]/api/websocket.
func (h *ha) wsURL() string {
	u := h.base
	switch {
	case strings.HasPrefix(u, "https://"):
		u = "wss://" + strings.TrimPrefix(u, "https://")
	case strings.HasPrefix(u, "http://"):
		u = "ws://" + strings.TrimPrefix(u, "http://")
	}
	return u + "/api/websocket"
}

// dialWS connects and signs in with the token.
func (h *ha) dialWS(ctx context.Context) (*wsConn, error) {
	if !h.configured() {
		return nil, errNotConfigured
	}
	if last, refused := h.authRefused(); refused {
		return nil, last
	}
	if strings.ContainsAny(h.token, "\r\n") {
		h.note(errWSAuth)
		return nil, errWSAuth
	}
	dctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	// Never follow a redirect on the handshake: the WebSocket upgrade itself carries no token,
	// but the first auth message sends the long-lived access_token to whatever host the
	// handshake lands on. A 3xx answer is returned as a dial error below.
	c, resp, err := websocket.Dial(dctx, h.wsURL(), &websocket.DialOptions{HTTPClient: &http.Client{
		Transport:     h.http.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}})
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("连不上 Home Assistant 的 WebSocket（%s）：%s", h.host(), redactText(unwrapURL(err).Error(), h.token))
	}
	c.SetReadLimit(64 << 20) // the entity registry of a big home is a few MB
	read := func() (wsMsg, error) {
		var m wsMsg
		_, b, err := c.Read(dctx)
		if err == nil {
			err = json.Unmarshal(b, &m)
		}
		return m, err
	}
	m, err := read()
	if err == nil && m.Type == "auth_required" {
		b, _ := json.Marshal(wsAuthMsg{Type: "auth", AccessToken: h.token})
		if err = c.Write(dctx, websocket.MessageText, b); err == nil {
			m, err = read()
		}
	}
	switch {
	case err != nil:
		_ = c.CloseNow()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("Home Assistant 的 WebSocket 没有应答：%s", redactText(err.Error(), h.token))
	case m.Type == "auth_invalid":
		_ = c.CloseNow()
		h.note(errWSAuth)
		return nil, errWSAuth
	case m.Type != "auth_ok":
		_ = c.CloseNow()
		return nil, fmt.Errorf("Home Assistant 的 WebSocket 回了 %q", clip(redactText(m.Type, h.token), 80))
	}
	w := &wsConn{c: c, token: h.token, pending: map[int]chan wsMsg{}, subs: map[int]func(json.RawMessage){}, done: make(chan struct{})}
	go w.readLoop()
	return w, nil
}

func (w *wsConn) readLoop() {
	var err error
	for {
		var b []byte
		if _, b, err = w.c.Read(context.Background()); err != nil {
			break
		}
		var m wsMsg
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		w.mu.Lock()
		switch m.Type {
		case "result":
			if ch, ok := w.pending[m.ID]; ok {
				delete(w.pending, m.ID)
				ch <- m
			}
		case "event":
			if fn := w.subs[m.ID]; fn != nil {
				w.mu.Unlock()
				fn(m.Event)
				continue
			}
		}
		w.mu.Unlock()
	}
	w.mu.Lock()
	w.err = err
	for id, ch := range w.pending {
		close(ch)
		delete(w.pending, id)
	}
	clear(w.subs)
	if !w.closedFlag {
		w.closedFlag = true
		close(w.done)
	}
	w.mu.Unlock()
}

func (w *wsConn) closed() bool {
	select {
	case <-w.done:
		return true
	default:
		return false
	}
}

// close terminates the underlying connection immediately without blocking on a peer close handshake
// while readLoop holds coder/websocket's read mutex.
func (w *wsConn) close() { _ = w.c.CloseNow() }

// closeAndWait tears down the connection and waits until readLoop and any active event callback exit.
func (w *wsConn) closeAndWait() {
	if w == nil {
		return
	}
	w.close()
	<-w.done
}

// subscribe sends a typed subscribe_events command without allocating an untyped parameter map.
func (w *wsConn) subscribe(ctx context.Context, eventType string, on func(json.RawMessage)) error {
	id, ch, err := w.reserve(on)
	if err != nil {
		return err
	}
	b, err := json.Marshal(wsSubscribeMsg{ID: id, Type: "subscribe_events", EventType: eventType})
	return w.writeAndWait(ctx, id, "subscribe_events", ch, b, err, nil)
}

// send sends one command (typ with params) and waits for its result; on subscribes fn gets its events.
func (w *wsConn) send(ctx context.Context, typ string, params map[string]any, out any, on func(json.RawMessage)) error {
	ch := make(chan wsMsg, 1)
	w.mu.Lock()
	if w.closedFlag {
		w.mu.Unlock()
		return errors.New("Home Assistant 的 WebSocket 断了")
	}
	w.next++
	id := w.next
	w.pending[id] = ch
	if on != nil {
		w.subs[id] = on
	}
	w.mu.Unlock()
	msg := map[string]any{}
	for k, v := range params {
		msg[k] = v
	}
	msg["id"], msg["type"] = id, typ
	b, err := json.Marshal(msg)
	return w.writeAndWait(ctx, id, typ, ch, b, err, out)
}

func (w *wsConn) reserve(on func(json.RawMessage)) (int, chan wsMsg, error) {
	ch := make(chan wsMsg, 1)
	w.mu.Lock()
	if w.closedFlag {
		w.mu.Unlock()
		return 0, nil, errors.New("Home Assistant 的 WebSocket 断了")
	}
	w.next++
	id := w.next
	w.pending[id] = ch
	if on != nil {
		w.subs[id] = on
	}
	w.mu.Unlock()
	return id, ch, nil
}

func (w *wsConn) writeAndWait(ctx context.Context, id int, typ string, ch chan wsMsg, b []byte, err error, out any) error {
	if err == nil {
		err = w.c.Write(ctx, websocket.MessageText, b)
	}
	if err != nil {
		w.forget(id)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("发给 Home Assistant 的 WebSocket 出错：%s", redactText(err.Error(), w.token))
	}
	select {
	case m, ok := <-ch:
		switch {
		case !ok:
			return errors.New("Home Assistant 的 WebSocket 断了")
		case !m.Success:
			w.forget(id)
			if m.Error != nil {
				msg := redactText(m.Error.Message, w.token)
				code := redactText(m.Error.Code, w.token)
				if m.Error.Code == "unauthorized" {
					return fmt.Errorf("%s：这个令牌的用户不是管理员（%s）", typ, clip(msg, 200))
				}
				return fmt.Errorf("Home Assistant 不做 %s：%s（%s）", typ, clip(msg, 200), code)
			}
			return fmt.Errorf("Home Assistant 不做 %s", typ)
		case out != nil:
			if err := json.Unmarshal(m.Result, out); err != nil {
				return fmt.Errorf("Home Assistant 的 %s 读不懂：%s", typ, redactText(err.Error(), w.token))
			}
		}
		return nil
	case <-w.done:
		w.forget(id)
		return errors.New("Home Assistant 的 WebSocket 断了")
	case <-ctx.Done():
		w.forget(id)
		return ctx.Err()
	}
}

func (w *wsConn) forget(id int) {
	w.mu.Lock()
	delete(w.pending, id)
	delete(w.subs, id)
	w.mu.Unlock()
}

// WS runs one command on the shared connection (dialing it when there is none or it dropped).
func (h *ha) WS(ctx context.Context, typ string, params map[string]any, out any) error {
	w, err := h.getWS(ctx)
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err = w.send(cctx, typ, params, out, nil)
	if err == nil {
		h.note(nil)
	}
	return err
}

// getWS returns the shared WebSocket connection, dialing it without holding wsMu across network I/O
// so closeWS and reconfiguration never stall behind a hung handshake.
func (h *ha) getWS(ctx context.Context) (*wsConn, error) {
	for {
		h.wsMu.Lock()
		if h.wsClosed {
			h.wsMu.Unlock()
			return nil, errors.New("Home Assistant 的 WebSocket 断了")
		}
		if w := h.wsc; w != nil && !w.closed() {
			h.wsMu.Unlock()
			return w, nil
		}
		if flight := h.wsDial; flight != nil {
			h.wsMu.Unlock()
			select {
			case <-flight.done:
				if flight.w != nil && !flight.w.closed() {
					return flight.w, nil
				}
				if flight.err != nil && !flight.leaderCanceled {
					return nil, flight.err
				}
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		dialCtx, dialCancel := context.WithCancel(ctx)
		flight := &wsDialFlight{done: make(chan struct{})}
		h.wsDial = flight
		h.wsDialCancel = dialCancel
		h.wsMu.Unlock()

		w, err := h.dialWS(dialCtx)
		dialCancel()

		h.wsMu.Lock()
		closed := h.wsClosed
		flight.leaderCanceled = !closed && ctx.Err() != nil
		if err == nil && !closed {
			h.wsc = w
			flight.w = w
		} else if closed {
			flight.err = errors.New("Home Assistant 的 WebSocket 断了")
		} else {
			flight.err = err
		}
		h.wsDial = nil
		h.wsDialCancel = nil
		close(flight.done)
		h.wsMu.Unlock()

		if err == nil && closed {
			w.closeAndWait()
			return nil, flight.err
		}
		if err != nil {
			if closed {
				return nil, flight.err
			}
			h.note(err)
			return nil, err
		}
		return w, nil
	}
}

// closeWS ends the shared connection and aborts any in-flight dial without holding wsMu across teardown.
func (h *ha) closeWS() {
	h.wsMu.Lock()
	h.wsClosed = true
	cancel := h.wsDialCancel
	w := h.wsc
	h.wsc = nil
	h.wsMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if w != nil {
		w.closeAndWait()
	}
}
