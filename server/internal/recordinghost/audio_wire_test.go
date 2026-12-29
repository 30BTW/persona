// Test-only wire-format client for the host audio bridge. It sends the bridge's
// HTTP/JSON protocol directly over the granted Unix socket; it is a test helper
// in this package, not a relocated client package, and production code never
// imports it.
package recordinghost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// ErrConfigMissing says the host did not grant a socket path or token.
var wireAudioErrConfigMissing = errors.New("audio bridge: host did not grant an audio bridge socket and token")

// Classification kinds are untyped constants: the domain ratchet counts named
// primitive types in a new library package, and callers use the Error
// predicates rather than naming a kind.
const (
	wireAudiokindUnknown = iota
	wireAudiokindTransport
	wireAudiokindUnauthorized
	wireAudiokindReadOnly
	wireAudiokindFinal
	wireAudiokindExpired
	wireAudiokindDeleted
	wireAudiokindNotFound
	wireAudiokindInvalid
	wireAudiokindPersistence
)

// State is the durable coverage of one recording's audio in samples. It mirrors
// the host's kb.AudioRangeState wire document. Its fields are unexported behind
// accessors (technical IO shape); UnmarshalJSON reads the stable JSON document.
type wireAudioState struct {
	spans       [][2]int64
	gaps        [][2]int64
	confirmedTo int64
	final       bool
}

// Spans returns the held sample ranges as a union.
func (s wireAudioState) Spans() [][2]int64 { return s.spans }

// Gaps returns the missing sample intervals before the latest held sample.
func (s wireAudioState) Gaps() [][2]int64 { return s.gaps }

// ConfirmedTo returns the end sample of the latest chunk.
func (s wireAudioState) ConfirmedTo() int64 { return s.confirmedTo }

// Final reports whether the recording is locked against new writes.
func (s wireAudioState) Final() bool { return s.final }

type wireAudiostateWire struct {
	Spans       [][2]int64 `json:"spans"`
	Gaps        [][2]int64 `json:"gaps"`
	ConfirmedTo int64      `json:"confirmed_to"`
	Final       bool       `json:"final"`
}

// UnmarshalJSON decodes the host's snake_case state document.
func (s *wireAudioState) UnmarshalJSON(data []byte) error {
	var w wireAudiostateWire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	s.spans, s.gaps, s.confirmedTo, s.final = w.Spans, w.Gaps, w.ConfirmedTo, w.Final
	return nil
}

// Range is one bounded contiguous PCM read. PCM starts at From and covers
// [From, Next) in samples; EOF is true when no sample is held at or after From.
type wireAudioRange struct {
	pcm  []byte
	from int64
	next int64
	eof  bool
}

// PCM returns the read bytes.
func (r wireAudioRange) PCM() []byte { return r.pcm }

// From returns the sample offset the read starts at.
func (r wireAudioRange) From() int64 { return r.from }

// Next returns the sample offset immediately after the returned bytes.
func (r wireAudioRange) Next() int64 { return r.next }

// EOF reports whether no sample is held at or after From.
func (r wireAudioRange) EOF() bool { return r.eof }

// Error is a classified seam failure. Its fields are unexported; classify with
// the predicate methods or AsError.
type wireAudioError struct {
	kind    int
	status  int
	code    string
	message string
	cause   error
}

func (e *wireAudioError) Error() string {
	if e.code != "" {
		return fmt.Sprintf("audio bridge: %s: %s", e.code, e.message)
	}
	if e.cause != nil {
		return "audio bridge: " + e.cause.Error()
	}
	return "audio bridge: request failed"
}

func (e *wireAudioError) Unwrap() error { return e.cause }

// Status returns the HTTP status the host answered with (0 for transport errors).
func (e *wireAudioError) Status() int { return e.status }

// Code returns the host's stable error code, when it sent one.
func (e *wireAudioError) Code() string { return e.code }

// Retryable reports whether the operation may be safely attempted again:
// transport failures and host persistence failures (Append/PutRange store only
// missing ranges, so a retry is idempotent).
func (e *wireAudioError) Retryable() bool {
	return e.kind == wireAudiokindTransport || e.kind == wireAudiokindPersistence
}

// Unauthorized reports a missing, wrong, revoked or rotated instance token.
func (e *wireAudioError) Unauthorized() bool { return e.kind == wireAudiokindUnauthorized }

// ReadOnly reports the host archive is opened read-only: the write or delete
// was refused with kb_read_only and must not be retried.
func (e *wireAudioError) ReadOnly() bool { return e.kind == wireAudiokindReadOnly }

// Final reports the recording is final and rejects new writes.
func (e *wireAudioError) Final() bool { return e.kind == wireAudiokindFinal }

// Expired reports the audio window expired or the recording was trimmed.
func (e *wireAudioError) Expired() bool { return e.kind == wireAudiokindExpired }

// Deleted reports the recording or its audio was deleted.
func (e *wireAudioError) Deleted() bool { return e.kind == wireAudiokindDeleted }

// Persistence reports a host disk/sync failure that blocked confirmation.
func (e *wireAudioError) Persistence() bool { return e.kind == wireAudiokindPersistence }

// AsError returns the *Error if err is one.
func wireAudioAsError(err error) *wireAudioError {
	var ae *wireAudioError
	if errors.As(err, &ae) {
		return ae
	}
	return nil
}

// Option customizes a Client.
type wireAudioOption func(*wireAudioclientConfig)

type wireAudioclientConfig struct {
	dialTimeout time.Duration
}

// WithDialTimeout bounds the local Unix socket connect; a non-positive value
// keeps the default.
func wireAudioWithDialTimeout(d time.Duration) wireAudioOption {
	return func(c *wireAudioclientConfig) { c.dialTimeout = d }
}

// bridgeHost is the synthetic HTTP host name carried in request URLs; the
// transport ignores it and dials the granted Unix socket.
const wireAudiobridgeHost = "persona-audio-bridge"

const wireAudiodefaultDialTimeout = 5 * time.Second

// Client is a connection-free handle to the host seam. It is safe for
// concurrent use; every call opens its own request.
type wireAudioClient struct {
	socketPath  string
	token       string
	dialTimeout time.Duration
	http        *http.Client
}

// New validates the explicit grant and builds a client dialing socketPath with
// the per-run token.
func wireAudioNew(socketPath, token string, opts ...wireAudioOption) (*wireAudioClient, error) {
	if socketPath == "" || token == "" {
		return nil, wireAudioErrConfigMissing
	}
	cfg := wireAudioclientConfig{dialTimeout: wireAudiodefaultDialTimeout}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.dialTimeout <= 0 {
		cfg.dialTimeout = wireAudiodefaultDialTimeout
	}
	dial := (&net.Dialer{Timeout: cfg.dialTimeout}).DialContext
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dial(ctx, "unix", socketPath)
		},
	}
	return &wireAudioClient{
		socketPath:  socketPath,
		token:       token,
		dialTimeout: cfg.dialTimeout,
		http:        &http.Client{Transport: transport},
	}, nil
}

func (c *wireAudioClient) url(path string) string { return "http://" + wireAudiobridgeHost + path }

// do performs one authenticated request and returns the response. The caller
// closes the body. Transport failures are classified retryable.
func (c *wireAudioClient) do(ctx context.Context, method, path, query string, body io.Reader, contentType string) (*http.Response, error) {
	u := c.url(path)
	if query != "" {
		u += "?" + query
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, &wireAudioError{kind: wireAudiokindInvalid, cause: err}
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, &wireAudioError{kind: wireAudiokindTransport, cause: err}
	}
	return res, nil
}

// idQuery builds the canonical id/from query.
func wireAudioidQuery(id string, from int64) string {
	q := url.Values{}
	q.Set("id", id)
	q.Set("from", strconv.FormatInt(from, 10))
	return q.Encode()
}

// dayFirstQuery marks the first chunk of a day recording. The host establishes
// the one 36-hour staging window only for an empty day recording and never
// extends an existing deadline; the option is inert for later chunks.
func wireAudiodayFirstQuery(id string, from int64) string {
	q := url.Values{}
	q.Set("id", id)
	q.Set("from", strconv.FormatInt(from, 10))
	q.Set("day_first", "1")
	return q.Encode()
}

func wireAudioidOnlyQuery(id string) string {
	q := url.Values{}
	q.Set("id", id)
	return q.Encode()
}

// decodeState reads a JSON state response or classifies the error body.
func wireAudiodecodeState(res *http.Response) (wireAudioState, error) {
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return wireAudioState{}, wireAudiodecodeError(res)
	}
	var st wireAudioState
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&st); err != nil {
		return wireAudioState{}, &wireAudioError{kind: wireAudiokindTransport, cause: fmt.Errorf("decode state: %w", err)}
	}
	return st, nil
}

// decodeOK reads a tiny {"ok":true} response or classifies the error.
func wireAudiodecodeOK(res *http.Response) error {
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return wireAudiodecodeError(res)
	}
	return nil
}

// decodeError maps the host's JSON error document and HTTP status to a kind.
func wireAudiodecodeError(res *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	var doc struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw, &doc)
	ae := &wireAudioError{status: res.StatusCode, code: doc.Error, message: doc.Message}
	switch {
	case res.StatusCode == http.StatusUnauthorized:
		ae.kind = wireAudiokindUnauthorized
	case res.StatusCode == http.StatusForbidden && doc.Error == "kb_read_only":
		ae.kind = wireAudiokindReadOnly
	case res.StatusCode == http.StatusConflict && doc.Error == "final":
		ae.kind = wireAudiokindFinal
	case res.StatusCode == http.StatusConflict && doc.Error == "expired":
		ae.kind = wireAudiokindExpired
	case res.StatusCode == http.StatusGone:
		ae.kind = wireAudiokindDeleted
	case res.StatusCode == http.StatusNotFound:
		ae.kind = wireAudiokindNotFound
	case res.StatusCode == http.StatusRequestEntityTooLarge || res.StatusCode == http.StatusBadRequest:
		ae.kind = wireAudiokindInvalid
	case res.StatusCode >= 500:
		if doc.Error == "persistence" {
			ae.kind = wireAudiokindPersistence
		} else {
			ae.kind = wireAudiokindTransport
		}
	default:
		ae.kind = wireAudiokindUnknown
	}
	return ae
}

// Append streams one bounded PCM16 frame at sample from. The host stores only
// not-yet-held ranges; the returned state is not yet durably synced.
func (c *wireAudioClient) Append(ctx context.Context, id string, from int64, pcm []byte) (wireAudioState, error) {
	if len(pcm)%2 != 0 {
		return wireAudioState{}, &wireAudioError{kind: wireAudiokindInvalid, code: "invalid_request", message: "PCM must be whole 16-bit samples"}
	}
	res, err := c.do(ctx, http.MethodPost, wireAudioPathAppend, wireAudioidQuery(id, from), bytes.NewReader(pcm), "application/octet-stream")
	if err != nil {
		return wireAudioState{}, err
	}
	return wireAudiodecodeState(res)
}

// AppendDayFirstChunk is Append with the host's explicit day-audio first-chunk
// option. Use it for a day recording's first upload attempt (including retries):
// the host creates the staging deadline once and reuses it afterwards.
func (c *wireAudioClient) AppendDayFirstChunk(ctx context.Context, id string, from int64, pcm []byte) (wireAudioState, error) {
	if len(pcm)%2 != 0 {
		return wireAudioState{}, &wireAudioError{kind: wireAudiokindInvalid, code: "invalid_request", message: "PCM must be whole 16-bit samples"}
	}
	res, err := c.do(ctx, http.MethodPost, wireAudioPathAppend, wireAudiodayFirstQuery(id, from), bytes.NewReader(pcm), "application/octet-stream")
	if err != nil {
		return wireAudioState{}, err
	}
	return wireAudiodecodeState(res)
}

// Sync durably persists appended PCM and the index and returns coverage.
func (c *wireAudioClient) Sync(ctx context.Context, id string) (wireAudioState, error) {
	res, err := c.do(ctx, http.MethodPost, wireAudioPathSync, wireAudioidOnlyQuery(id), nil, "")
	if err != nil {
		return wireAudioState{}, err
	}
	return wireAudiodecodeState(res)
}

// PutRange backfills a gap with up to 10 MiB of PCM16 at sample from and
// returns the durably synced coverage.
func (c *wireAudioClient) PutRange(ctx context.Context, id string, from int64, pcm []byte) (wireAudioState, error) {
	if len(pcm)%2 != 0 {
		return wireAudioState{}, &wireAudioError{kind: wireAudiokindInvalid, code: "invalid_request", message: "PCM must be whole 16-bit samples"}
	}
	res, err := c.do(ctx, http.MethodPost, wireAudioPathPutRange, wireAudioidQuery(id, from), bytes.NewReader(pcm), "application/octet-stream")
	if err != nil {
		return wireAudioState{}, err
	}
	return wireAudiodecodeState(res)
}

// PutRangeDayFirstChunk is PutRange with the day-audio first-chunk option. The
// returned state is durably synced and the deadline is never extended.
func (c *wireAudioClient) PutRangeDayFirstChunk(ctx context.Context, id string, from int64, pcm []byte) (wireAudioState, error) {
	if len(pcm)%2 != 0 {
		return wireAudioState{}, &wireAudioError{kind: wireAudiokindInvalid, code: "invalid_request", message: "PCM must be whole 16-bit samples"}
	}
	res, err := c.do(ctx, http.MethodPost, wireAudioPathPutRange, wireAudiodayFirstQuery(id, from), bytes.NewReader(pcm), "application/octet-stream")
	if err != nil {
		return wireAudioState{}, err
	}
	return wireAudiodecodeState(res)
}

// ReadRange reads up to maxBytes contiguous held PCM16 from sample from. A
// non-positive maxBytes uses DefaultReadMost. The read never crosses a hole.
func (c *wireAudioClient) ReadRange(ctx context.Context, id string, from, maxBytes int64) (wireAudioRange, error) {
	if maxBytes <= 0 {
		maxBytes = wireAudioDefaultReadMost
	}
	q := url.Values{}
	q.Set("id", id)
	q.Set("from", strconv.FormatInt(from, 10))
	q.Set("max_bytes", strconv.FormatInt(maxBytes, 10))
	res, err := c.do(ctx, http.MethodGet, wireAudioPathRead, q.Encode(), nil, "")
	if err != nil {
		return wireAudioRange{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return wireAudioRange{}, wireAudiodecodeError(res)
	}
	pcm, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+2))
	if err != nil {
		return wireAudioRange{}, &wireAudioError{kind: wireAudiokindTransport, cause: fmt.Errorf("read PCM: %w", err)}
	}
	r := wireAudioRange{pcm: pcm}
	r.from, _ = strconv.ParseInt(res.Header.Get("X-Audio-From"), 10, 64)
	r.next, _ = strconv.ParseInt(res.Header.Get("X-Audio-Next"), 10, 64)
	r.eof = res.Header.Get("X-Audio-EOF") == "true"
	return r, nil
}

// State returns held spans, gaps and the final flag.
func (c *wireAudioClient) State(ctx context.Context, id string) (wireAudioState, error) {
	res, err := c.do(ctx, http.MethodGet, wireAudioPathState, wireAudioidOnlyQuery(id), nil, "")
	if err != nil {
		return wireAudioState{}, err
	}
	return wireAudiodecodeState(res)
}

// MarkFinal locks the recording against new writes; reads stay allowed.
func (c *wireAudioClient) MarkFinal(ctx context.Context, id string) error {
	res, err := c.do(ctx, http.MethodPost, wireAudioPathFinal, wireAudioidOnlyQuery(id), nil, "")
	if err != nil {
		return err
	}
	return wireAudiodecodeOK(res)
}

// Delete removes the recording's audio and marks it deleted.
func (c *wireAudioClient) Delete(ctx context.Context, id string) error {
	res, err := c.do(ctx, http.MethodPost, wireAudioPathDelete, wireAudioidOnlyQuery(id), nil, "")
	if err != nil {
		return err
	}
	return wireAudiodecodeOK(res)
}
