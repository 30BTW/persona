package noderunner

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
)

// Client serializes writes. The owner reads Events and persists its last applied
// sequence, then uses that cursor when dialing a replacement control connection.
type Client struct {
	conn  net.Conn
	scan  *bufio.Scanner
	mu    sync.Mutex
	ready runnerproto.Event // the host's ready answer: its output and input watermarks
}

func Dial(ctx context.Context, m runnerproto.Metadata, last uint64) (*Client, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, "unix", m.Socket)
	if err != nil {
		return nil, err
	}
	client := &Client{conn: c, scan: bufio.NewScanner(c)}
	client.scan.Buffer(make([]byte, 4096), maxFrame)
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if err = json.NewEncoder(c).Encode(m.Handshake(last)); err == nil {
		var e runnerproto.Event
		e, err = client.Next()
		if err == nil && e.Type != runnerproto.EventReady {
			err = errors.New(e.Message)
		}
		client.ready = e
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	_ = c.SetDeadline(time.Time{})
	return client, nil
}
func (c *Client) Send(r runnerproto.Request) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return json.NewEncoder(c.conn).Encode(r)
}
func (c *Client) Next() (runnerproto.Event, error) {
	var e runnerproto.Event
	if !c.scan.Scan() {
		if err := c.scan.Err(); err != nil {
			return e, err
		}
		return e, errors.New("runner connection closed")
	}
	err := json.Unmarshal(c.scan.Bytes(), &e)
	return e, err
}
func (c *Client) Close() error { return c.conn.Close() }

// InSeq is the last numbered input the host had written to the child when this client attached (0 from a host that
// predates input sequences): a controller numbers its next input above it.
func (c *Client) InSeq() uint64 { return c.ready.InSeq }
