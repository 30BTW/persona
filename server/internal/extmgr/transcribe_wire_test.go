// Test-only wire-format client for the host transcription bridge. It speaks
// the frozen SDK WebSocket/JSON transcription protocol directly over the
// granted Unix socket; it is a test helper in this package, not a relocated
// client package, and production code never imports it.
package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/coder/websocket"
	"github.com/nwverse/persona/sdk/go/wire"
	"io"
	"net"
	"net/http"
	"os"
	"time"
)

// Environment variables the host injects into one authorized recording run.
// They are the only way the extension learns where the seam is; the token is
// per run instance and is revoked when the run exits or is replaced.
const (
	wireTranscribeEnvSocket = "PERSONA_TRANSCRIPTION_BRIDGE_SOCKET"
	wireTranscribeEnvToken  = "PERSONA_TRANSCRIPTION_BRIDGE_TOKEN"
)

// Paths on the host seam. They mirror the transcription point's own paths so
// the frame contract is identical end to end; the host maps them onto the
// owner's selected provider contribution.
const (
	wireTranscribePathInfo = "/transcription/info"
	wireTranscribePathWS   = "/transcription/ws"
)

// bridgeHost is the synthetic HTTP host name carried in the request URLs. The
// transport ignores it and dials the granted Unix socket.
const wireTranscribebridgeHost = "persona-transcription-bridge"

// writeWait bounds one frame write, matching the hub's job client.
const wireTranscribewriteWait = 10 * time.Second

// ErrConfigMissing says the host did not grant a socket path or token.
var wireTranscribeErrConfigMissing = errors.New("transcription bridge: host did not grant a bridge socket and token")

// defaultDialTimeout bounds the local socket connect when no option sets one.
const wireTranscribedefaultDialTimeout = 5 * time.Second

// Option customizes a Client.
type wireTranscribeOption func(*wireTranscribeclientConfig)

// clientConfig holds the optional connection settings. It stays unexported with
// unexported fields: this technical client carries no domain record.
type wireTranscribeclientConfig struct {
	dialTimeout time.Duration
}

// WithDialTimeout bounds the local Unix socket connect; a non-positive value
// keeps the default.
func wireTranscribeWithDialTimeout(d time.Duration) wireTranscribeOption {
	return func(c *wireTranscribeclientConfig) { c.dialTimeout = d }
}

// Client is a connection-free handle to the host seam. It is safe for
// concurrent use: Info and Dial open independent sessions.
type wireTranscribeClient struct {
	socketPath  string
	token       string
	dialTimeout time.Duration
	http        *http.Client
}

// New validates the explicit grant and builds a client that dials socketPath
// with the per-run token. The socket path and token come from the host grant
// (environment variables in production, see FromEnv).
func wireTranscribeNew(socketPath, token string, opts ...wireTranscribeOption) (*wireTranscribeClient, error) {
	if socketPath == "" || token == "" {
		return nil, wireTranscribeErrConfigMissing
	}
	cfg := wireTranscribeclientConfig{dialTimeout: wireTranscribedefaultDialTimeout}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.dialTimeout <= 0 {
		cfg.dialTimeout = wireTranscribedefaultDialTimeout
	}
	dial := (&net.Dialer{Timeout: cfg.dialTimeout}).DialContext
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dial(ctx, "unix", socketPath)
		},
	}
	return &wireTranscribeClient{
		socketPath:  socketPath,
		token:       token,
		dialTimeout: cfg.dialTimeout,
		http:        &http.Client{Transport: transport},
	}, nil
}

// FromEnv builds the client from the host-injected environment. It returns
// ErrConfigMissing when the host has not granted the seam (for example a run
// started outside the controlled wiring).
func wireTranscribeFromEnv() (*wireTranscribeClient, error) {
	return wireTranscribeNew(wireTranscribeenvOr(wireTranscribeEnvSocket), wireTranscribeenvOr(wireTranscribeEnvToken))
}

// Info asks the host for the selected provider's /info. The host performs the
// user-choice and installation-identity checks before answering.
func (c *wireTranscribeClient) Info(ctx context.Context) (wire.TranscriptionInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+wireTranscribebridgeHost+wireTranscribePathInfo, nil)
	if err != nil {
		return wire.TranscriptionInfo{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	res, err := c.http.Do(req)
	if err != nil {
		return wire.TranscriptionInfo{}, fmt.Errorf("transcription bridge: info: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return wire.TranscriptionInfo{}, &wireTranscribeHTTPStatusError{statusCode: res.StatusCode, status: res.Status}
	}
	var info wire.TranscriptionInfo
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&info); err != nil {
		return wire.TranscriptionInfo{}, fmt.Errorf("transcription bridge: info decode: %w", err)
	}
	return info, nil
}

// Dial opens one long transcription stream. The returned Session is bound to
// this call and must be closed to release the host's upstream job.
func (c *wireTranscribeClient) Dial(ctx context.Context) (*wireTranscribeSession, error) {
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+c.token)
	conn, res, err := websocket.Dial(ctx, "ws://"+wireTranscribebridgeHost+wireTranscribePathWS, &websocket.DialOptions{
		HTTPClient: c.http,
		HTTPHeader: headers,
	})
	if err != nil {
		if res != nil {
			return nil, &wireTranscribeHandshakeError{statusCode: res.StatusCode, status: res.Status, err: err}
		}
		return nil, fmt.Errorf("transcription bridge: dial: %w", err)
	}
	conn.SetReadLimit(1 << 20) // transcriptionReadMost
	return &wireTranscribeSession{conn: conn}, nil
}

// HTTPStatusError is a non-200 answer to the Info request. Its fields are
// unexported; read the status through the package StatusCode helper.
type wireTranscribeHTTPStatusError struct {
	statusCode int
	status     string
}

func (e *wireTranscribeHTTPStatusError) Error() string {
	return fmt.Sprintf("transcription bridge: info answered %s", e.status)
}

// StatusCode reports the HTTP status behind this error.
func (e *wireTranscribeHTTPStatusError) StatusCode() int { return e.statusCode }

// HandshakeError is a refused WebSocket handshake (the host's 401/403/503).
type wireTranscribeHandshakeError struct {
	statusCode int
	status     string
	err        error
}

func (e *wireTranscribeHandshakeError) Error() string {
	return fmt.Sprintf("transcription bridge: stream refused with %s", e.status)
}

func (e *wireTranscribeHandshakeError) Unwrap() error { return e.err }

// StatusCode reports the HTTP status behind this handshake refusal.
func (e *wireTranscribeHandshakeError) StatusCode() int { return e.statusCode }

// StatusCode reports the HTTP status behind an auth/provider refusal, or 0.
func wireTranscribeStatusCode(err error) int {
	var he *wireTranscribeHandshakeError
	if errors.As(err, &he) {
		return he.statusCode
	}
	var se *wireTranscribeHTTPStatusError
	if errors.As(err, &se) {
		return se.statusCode
	}
	return 0
}

// envOr reads an environment variable, treating an empty value as unset.
func wireTranscribeenvOr(key string) string {
	return os.Getenv(key)
}

// Session is one long transcription stream. It mirrors the hub's job client:
// the extension sends binary PCM16 audio and JSON control frames, and reads
// text frames (ready/interim/sentence/...). A Session is not safe for
// concurrent readers; writes may be serialized by the caller.
type wireTranscribeSession struct {
	conn *websocket.Conn
}

// Send writes a text control frame (start, seek, flush, reference, end).
func (s *wireTranscribeSession) Send(ctx context.Context, frame wire.TranscriptionFrame) error {
	raw, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, wireTranscribewriteWait)
	defer cancel()
	return s.conn.Write(ctx, websocket.MessageText, raw)
}

// SendAudio writes one binary PCM16 audio frame (16 kHz mono).
func (s *wireTranscribeSession) SendAudio(ctx context.Context, pcm []byte) error {
	ctx, cancel := context.WithTimeout(ctx, wireTranscribewriteWait)
	defer cancel()
	return s.conn.Write(ctx, websocket.MessageBinary, pcm)
}

// Read returns the next text frame. Binary frames are skipped: the provider
// protocol carries audio only toward the provider, never back. A text frame
// that is not JSON is an error.
func (s *wireTranscribeSession) Read(ctx context.Context) (wire.TranscriptionFrame, error) {
	for {
		typ, raw, err := s.conn.Read(ctx)
		if err != nil {
			return wire.TranscriptionFrame{}, err
		}
		if typ != websocket.MessageText {
			continue
		}
		var frame wire.TranscriptionFrame
		if err := json.Unmarshal(raw, &frame); err != nil {
			return frame, fmt.Errorf("transcription bridge: a frame that is not JSON: %w", err)
		}
		return frame, nil
	}
}

// ReadMessage reads the next frame raw, preserving its message type. It is
// useful for tests and for callers that need to observe binary frames.
func (s *wireTranscribeSession) ReadMessage(ctx context.Context) (websocket.MessageType, []byte, error) {
	return s.conn.Read(ctx)
}

// Close ends the stream gracefully and releases the host's upstream job. It is
// idempotent: a second close returns the websocket close error but does not
// panic.
func (s *wireTranscribeSession) Close() error {
	return s.conn.Close(websocket.StatusNormalClosure, "")
}

// CloseNow force-closes the stream without a close handshake.
func (s *wireTranscribeSession) CloseNow() error {
	return s.conn.CloseNow()
}
