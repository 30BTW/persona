// Test-only wire-format client for the host session bridge. It sends the
// bridge's HTTP/JSON protocol directly over the granted Unix socket; it is a
// test helper in this package, not a relocated client package, and production
// code never imports it.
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
	"sync"
	"time"
)

// Paths on the host seam. They mirror extmgr/session_bridge.go's mux.
const (
	wireSessionpathTurnSent         = "/session/turn/sent"
	wireSessionpathTurnUnsent       = "/session/turn/unsent"
	wireSessionpathTurnStopped      = "/session/turn/stopped"
	wireSessionpathTurnRunning      = "/session/turn/running"
	wireSessionpathTurnAgentRunning = "/session/turn/agent-running"
	wireSessionpathJustMeMark       = "/session/justme/mark"
	wireSessionpathJustMeRollback   = "/session/justme/rollback"
	wireSessionpathJustMeRelease    = "/session/justme/release"
	wireSessionpathGuestOf          = "/session/guest/of"
	wireSessionpathRoomOf           = "/session/room/of"
	wireSessionpathGuestSetRoom     = "/session/guest/set-room"
	wireSessionpathGuestDrop        = "/session/guest/drop"
	wireSessionpathIsRoom           = "/session/room/is"
	wireSessionpathPolicySnapshot   = "/session/policy-snapshot"
)

const (
	wireSessiondefaultDialTimeout    = 5 * time.Second
	wireSessiondefaultCallTimeout    = 15 * time.Second
	wireSessionjustMeRollbackTimeout = 3 * time.Second
	wireSessionmaxResponseBytes      = 1 << 20
)

// Error is a classified session-seam failure. Its fields are unexported; use
// Status/Code or the predicate methods.
type wireSessionError struct {
	status  int
	code    string
	message string
	cause   error
}

func (e *wireSessionError) Error() string {
	if e.code != "" {
		return fmt.Sprintf("session bridge: %s: %s", e.code, e.message)
	}
	if e.cause != nil {
		return "session bridge: " + e.cause.Error()
	}
	return "session bridge: request failed"
}

// Unwrap exposes a transport or encoding cause.
func (e *wireSessionError) Unwrap() error { return e.cause }

// Status returns the HTTP status the host answered with (0 for transport
// errors).
func (e *wireSessionError) Status() int { return e.status }

// Code returns the host's stable error code, when one was sent.
func (e *wireSessionError) Code() string { return e.code }

// Unauthorized reports a missing, wrong, revoked or rotated instance token.
func (e *wireSessionError) Unauthorized() bool { return e.status == http.StatusUnauthorized }

// NotFound reports an unknown rollback mark.
func (e *wireSessionError) NotFound() bool { return e.status == http.StatusNotFound }

// AsError returns the *Error if err is one.
func wireSessionAsError(err error) *wireSessionError {
	var se *wireSessionError
	if errors.As(err, &se) {
		return se
	}
	return nil
}

// Option customizes a Client.
type wireSessionOption func(*wireSessionclientConfig)

type wireSessionclientConfig struct {
	dialTimeout time.Duration
	callTimeout time.Duration
}

// WithDialTimeout bounds the local Unix socket connect; non-positive keeps the
// default.
func wireSessionWithDialTimeout(d time.Duration) wireSessionOption {
	return func(c *wireSessionclientConfig) {
		if d > 0 {
			c.dialTimeout = d
		}
	}
}

// WithCallTimeout bounds one request, including calls whose Port method has no
// context; non-positive keeps the default.
func wireSessionWithCallTimeout(d time.Duration) wireSessionOption {
	return func(c *wireSessionclientConfig) {
		if d > 0 {
			c.callTimeout = d
		}
	}
}

const wireSessionbridgeHost = "persona-session-bridge"

// Client is a connection-free handle to the host session seam. It is safe for
// concurrent use; every call opens its own HTTP request over the Unix socket.
type wireSessionClient struct {
	socketPath string
	token      string
	callWait   time.Duration
	http       *http.Client
	unlimited  *http.Client // http without its limit, for a call that brings its own (ownLimit)
}

// NewClient validates the explicit per-run grant and builds a client dialing
// socketPath with token.
func wireSessionNewClient(socketPath, token string, opts ...wireSessionOption) (*wireSessionClient, error) {
	if socketPath == "" || token == "" {
		return nil, wireSessionErrConfigMissing
	}
	cfg := wireSessionclientConfig{dialTimeout: wireSessiondefaultDialTimeout, callTimeout: wireSessiondefaultCallTimeout}
	for _, opt := range opts {
		opt(&cfg)
	}
	dial := (&net.Dialer{Timeout: cfg.dialTimeout}).DialContext
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dial(ctx, "unix", socketPath)
		},
	}
	return &wireSessionClient{
		socketPath: socketPath,
		token:      token,
		callWait:   cfg.callTimeout,
		http:       &http.Client{Transport: transport, Timeout: cfg.callTimeout},
		unlimited:  &http.Client{Transport: transport},
	}, nil
}

// Close releases idle connections.
func (c *wireSessionClient) Close() error {
	c.http.CloseIdleConnections()
	return nil
}

func (c *wireSessionClient) call(ctx context.Context, path string, request, response any) error {
	return c.callOn(ctx, c.http, path, request, response)
}

// ownLimit is the client of a call that may take longer than an ordinary request: ctx's deadline ends it, where the
// caller set one.
func (c *wireSessionClient) ownLimit(ctx context.Context) *http.Client {
	if _, ok := ctx.Deadline(); ok {
		return c.unlimited
	}
	return c.http
}

func (c *wireSessionClient) callOn(ctx context.Context, client *http.Client, path string, request, response any) error {
	var body io.Reader
	if request != nil {
		raw, err := json.Marshal(request)
		if err != nil {
			return &wireSessionError{cause: err}
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+wireSessionbridgeHost+path, body)
	if err != nil {
		return &wireSessionError{cause: err}
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if request != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := client.Do(req)
	if err != nil {
		return &wireSessionError{cause: err}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return wireSessiondecodeError(res)
	}
	if response == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, wireSessionmaxResponseBytes+1))
	if err != nil {
		return &wireSessionError{cause: err}
	}
	if len(raw) > wireSessionmaxResponseBytes {
		return &wireSessionError{message: "session response exceeds 1 MiB"}
	}
	if err := json.Unmarshal(raw, response); err != nil {
		return &wireSessionError{cause: fmt.Errorf("decode response: %w", err)}
	}
	return nil
}

func wireSessiondecodeError(res *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	var doc struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw, &doc)
	return &wireSessionError{status: res.StatusCode, code: doc.Error, message: doc.Message}
}

type wireSessionmachineRequest struct {
	Machine string `json:"machine"`
	Session string `json:"session"`
}

type wireSessionturnSentRequest struct {
	Machine string `json:"machine"`
	Session string `json:"session"`
	Domain  string `json:"domain"`
	Persona bool   `json:"persona"`
}

type wireSessionturnUnsentRequest struct {
	Machine string    `json:"machine"`
	Session string    `json:"session"`
	At      time.Time `json:"at"`
}

type wireSessionturnStoppedRequest struct {
	Machine       string    `json:"machine"`
	Session       string    `json:"session"`
	StoppedAt     time.Time `json:"stopped_at"`
	StoppedStatus string    `json:"stopped_status"`
	Restarted     bool      `json:"restarted"`
}

type wireSessionagentRunningRequest struct {
	Machine string `json:"machine"`
}

type wireSessionjustMeRollbackRequest struct {
	MarkID string `json:"mark_id"`
}

type wireSessionguestSetRoomRequest struct {
	Machine string   `json:"machine"`
	ID      string   `json:"id"`
	Domain  string   `json:"domain"`
	Tools   []string `json:"tools,omitempty"`
}

type wireSessionguestDropRequest struct {
	ID string `json:"id"`
}

type wireSessionisRoomRequest struct {
	Session string `json:"session"`
}

type wireSessionturnSentResponse struct {
	At time.Time `json:"at"`
}

type wireSessionstoppedResponse struct {
	Stopped bool `json:"stopped"`
}

type wireSessionrunningResponse struct {
	Running bool `json:"running"`
}

type wireSessionguestOfResponse struct {
	Tools []string `json:"tools"`
	Guest bool     `json:"guest"`
}

type wireSessionroomOfResponse struct {
	Room  string `json:"room"`
	Found bool   `json:"found"`
}

type wireSessionisRoomResponse struct {
	IsRoom bool `json:"is_room"`
}

type wireSessionjustMeMarkResponse struct {
	MarkID string `json:"mark_id"`
}

// SessionTurnSent marks a meeting batch about to start and returns the Core
// mark time.
func (c *wireSessionClient) SessionTurnSent(ctx context.Context, machine, session, domain string, persona bool) (time.Time, error) {
	var out wireSessionturnSentResponse
	err := c.call(ctx, wireSessionpathTurnSent, wireSessionturnSentRequest{
		Machine: machine, Session: session, Domain: domain, Persona: persona,
	}, &out)
	return out.At, err
}

// SessionTurnUnsent takes back an unstarted mark. The Port signature has no
// error return, so a failed best-effort revocation is simply not confirmed.
func (c *wireSessionClient) SessionTurnUnsent(machine, session string, at time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), c.callWait)
	defer cancel()
	_ = c.call(ctx, wireSessionpathTurnUnsent, wireSessionturnUnsentRequest{Machine: machine, Session: session, At: at}, nil)
}

// SessionTurnStopped applies a stopped session row and reports whether a turn
// ended. A failed read/write answers false.
func (c *wireSessionClient) SessionTurnStopped(machine, session string, stoppedAt time.Time, stoppedStatus string, restarted bool) bool {
	ctx, cancel := context.WithTimeout(context.Background(), c.callWait)
	defer cancel()
	var out wireSessionstoppedResponse
	if err := c.call(ctx, wireSessionpathTurnStopped, wireSessionturnStoppedRequest{
		Machine: machine, Session: session, StoppedAt: stoppedAt,
		StoppedStatus: stoppedStatus, Restarted: restarted,
	}, &out); err != nil {
		return false
	}
	return out.Stopped
}

// SessionTurnRunning reports whether a meeting turn may be open.
func (c *wireSessionClient) SessionTurnRunning(ctx context.Context, machine, session string) (bool, error) {
	var out wireSessionrunningResponse
	if err := c.call(ctx, wireSessionpathTurnRunning, wireSessionmachineRequest{Machine: machine, Session: session}, &out); err != nil {
		return false, err
	}
	return out.Running, nil
}

// SessionTurnAgentRunning reports whether an open non-Persona Agent turn runs
// on machine.
func (c *wireSessionClient) SessionTurnAgentRunning(ctx context.Context, machine string) (bool, error) {
	var out wireSessionrunningResponse
	if err := c.call(ctx, wireSessionpathTurnAgentRunning, wireSessionagentRunningRequest{Machine: machine}, &out); err != nil {
		return false, err
	}
	return out.Running, nil
}

// SessionJustMeMark asks the Core for a provisional Just-me mark. The returned
// closure rolls it back at most once; a failed mark is a no-op closure because
// the Port surface cannot return an error here.
func (c *wireSessionClient) SessionJustMeMark(machine, session string) func() {
	rollback, _ := c.SessionJustMeMarkLease(machine, session)
	return rollback
}

// SessionJustMeMarkChecked asks the Core for a provisional Just-me mark and
// returns its handle. Unlike the Port compatibility method, it preserves the
// host's authorization, not-found and availability classification.
func (c *wireSessionClient) SessionJustMeMarkChecked(ctx context.Context, machine, session string) (string, error) {
	var out wireSessionjustMeMarkResponse
	if err := c.call(ctx, wireSessionpathJustMeMark, wireSessionmachineRequest{Machine: machine, Session: session}, &out); err != nil {
		return "", err
	}
	if out.MarkID == "" {
		return "", &wireSessionError{code: "invalid_response", message: "host returned an empty mark id"}
	}
	return out.MarkID, nil
}

// SessionJustMeRollbackChecked revokes an undelivered mark. The explicit error
// lets the caller fail closed instead of leaving a provisional turn behind
// silently.
func (c *wireSessionClient) SessionJustMeRollbackChecked(ctx context.Context, markID string) error {
	if markID == "" {
		return &wireSessionError{code: "invalid_params", message: "mark id is required"}
	}
	return c.call(ctx, wireSessionpathJustMeRollback, wireSessionjustMeRollbackRequest{MarkID: markID}, nil)
}

// SessionJustMeReleaseChecked forgets a mark after its message was accepted.
func (c *wireSessionClient) SessionJustMeReleaseChecked(ctx context.Context, markID string) error {
	if markID == "" {
		return &wireSessionError{code: "invalid_params", message: "mark id is required"}
	}
	return c.call(ctx, wireSessionpathJustMeRelease, wireSessionjustMeRollbackRequest{MarkID: markID}, nil)
}

// SessionJustMeMarkLease asks the Core for a provisional Just-me mark and
// returns its rollback and release closures. Rollback undoes an undelivered
// mark; release only forgets the Core's handle after a known successful send.
// The two closures share one at-most-once gate, so whichever settles first
// wins and the other becomes a no-op. A failed mark returns two no-ops.
func (c *wireSessionClient) SessionJustMeMarkLease(machine, session string) (rollback, release func()) {
	noop := func() {}
	ctx, cancel := context.WithTimeout(context.Background(), c.callWait)
	markID, err := c.SessionJustMeMarkChecked(ctx, machine, session)
	cancel()
	if err != nil {
		return noop, noop
	}
	var once sync.Once
	settle := func(path string) func() {
		return func() {
			once.Do(func() {
				ctx, cancel := context.WithTimeout(context.Background(), wireSessionjustMeRollbackTimeout)
				defer cancel()
				switch path {
				case wireSessionpathJustMeRollback:
					_ = c.SessionJustMeRollbackChecked(ctx, markID)
				case wireSessionpathJustMeRelease:
					_ = c.SessionJustMeReleaseChecked(ctx, markID)
				}
			})
		}
	}
	return settle(wireSessionpathJustMeRollback), settle(wireSessionpathJustMeRelease)
}

// GuestOf reports machine's session is a guest and returns its tools.
func (c *wireSessionClient) GuestOf(ctx context.Context, machine, session string) ([]string, bool, error) {
	var out wireSessionguestOfResponse
	if err := c.call(ctx, wireSessionpathGuestOf, wireSessionmachineRequest{Machine: machine, Session: session}, &out); err != nil {
		return nil, false, err
	}
	return out.Tools, out.Guest, nil
}

// RoomOf returns the recording whose room machine's session is.
func (c *wireSessionClient) RoomOf(ctx context.Context, machine, session string) (string, bool, error) {
	var out wireSessionroomOfResponse
	if err := c.call(ctx, wireSessionpathRoomOf, wireSessionmachineRequest{Machine: machine, Session: session}, &out); err != nil {
		return "", false, err
	}
	return out.Room, out.Found, nil
}

// GuestSetRoom registers machine's session as a room for domain.
func (c *wireSessionClient) GuestSetRoom(ctx context.Context, machine, id, domain string, tools ...string) error {
	return c.call(ctx, wireSessionpathGuestSetRoom, wireSessionguestSetRoomRequest{
		Machine: machine, ID: id, Domain: domain, Tools: tools,
	}, nil)
}

// GuestDrop forgets a guest or room conversation.
func (c *wireSessionClient) GuestDrop(ctx context.Context, id string) error {
	return c.call(ctx, wireSessionpathGuestDrop, wireSessionguestDropRequest{ID: id}, nil)
}

// IsRoom reports whether session is a meeting room on any machine. A failed
// read conservatively answers false, matching the in-process adapter's
// "what cannot be told is no room" contract.
func (c *wireSessionClient) IsRoom(session string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), c.callWait)
	defer cancel()
	var out wireSessionisRoomResponse
	if err := c.call(ctx, wireSessionpathIsRoom, wireSessionisRoomRequest{Session: session}, &out); err != nil {
		return false
	}
	return out.IsRoom
}

type wireSessionpolicyGuardSnapshot struct {
	QuietSeconds int  `json:"quiet_seconds"`
	LimitSeconds int  `json:"limit_seconds"`
	AutoEnd      bool `json:"auto_end"`
}

type wireSessionpolicyDayStagingSnapshot struct {
	UploadEnabled bool `json:"upload_enabled"`
	WindowSeconds int  `json:"window_seconds"`
}

type wireSessionpolicySessionRef struct {
	MachineID string `json:"machine_id"`
	SessionID string `json:"session_id"`
}

// OptionalBool is a closed tri-state boolean (unset, false, true) distinguishing
// an omitted wire field from an explicit JSON false without using *bool.
type wireSessionOptionalBool struct {
	set bool
	val bool
}

// OptionalBoolOf encodes a concrete bool as an explicitly set OptionalBool.
func wireSessionOptionalBoolOf(v bool) wireSessionOptionalBool {
	return wireSessionOptionalBool{set: true, val: v}
}

// IsZero reports whether the field was absent on the wire.
func (b wireSessionOptionalBool) IsZero() bool { return !b.set }

// Set reports whether an explicit true/false value was provided.
func (b wireSessionOptionalBool) Set() bool { return b.set }

// Bool reports whether the value is explicitly true.
func (b wireSessionOptionalBool) Bool() bool { return b.set && b.val }

// MarshalJSON encodes set values as JSON true/false and unset as null.
func (b wireSessionOptionalBool) MarshalJSON() ([]byte, error) {
	if !b.set {
		return []byte("null"), nil
	}
	if b.val {
		return []byte("true"), nil
	}
	return []byte("false"), nil
}

// UnmarshalJSON decodes JSON true/false/null into the closed tri-state value.
func (b *wireSessionOptionalBool) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	switch {
	case bytes.Equal(trimmed, []byte("true")):
		*b = wireSessionOptionalBool{set: true, val: true}
		return nil
	case bytes.Equal(trimmed, []byte("false")):
		*b = wireSessionOptionalBool{set: true, val: false}
		return nil
	case bytes.Equal(trimmed, []byte("null")):
		*b = wireSessionOptionalBool{}
		return nil
	default:
		return fmt.Errorf("invalid optional bool %q", string(trimmed))
	}
}

type wireSessionpolicySnapshot struct {
	Main                   *wireSessionpolicySessionRef        `json:"main,omitempty"`
	Guard                  wireSessionpolicyGuardSnapshot      `json:"guard"`
	DebugSpeakerImport     bool                                `json:"debug_speaker_import"`
	RoomReadPolicy         bool                                `json:"room_read_policy"`
	Glossary               []string                            `json:"glossary"`
	DayStaging             wireSessionpolicyDayStagingSnapshot `json:"day_staging"`
	LiveExplainerSupported bool                                `json:"live_explainer_supported,omitempty"`
	LiveExplainerEnabled   bool                                `json:"live_explainer_enabled"`
	LiveExplainerContext   string                              `json:"live_explainer_context,omitempty"`
	PrivateAskSupported    bool                                `json:"private_ask_supported,omitempty"`
	PrivateAskEnabled      wireSessionOptionalBool             `json:"private_ask_enabled,omitzero"`
	PrivateAskMode         string                              `json:"private_ask_mode,omitempty"`
	Owner                  wireSessionpolicyOwnerSnapshot      `json:"owner"`
}

// policyOwnerSnapshot is whose times, words and evening the rules go by; empty from an older host.
type wireSessionpolicyOwnerSnapshot struct {
	Zone     string `json:"zone,omitempty"`      // IANA name, or Local: this computer's
	Name     string `json:"name,omitempty"`      // as the prompts call the owner
	Language string `json:"language,omitempty"`  // of a recording that says none
	Evening  string `json:"evening,omitempty"`   // HH:MM, the evening routine's time
	TextDays int    `json:"text_days,omitempty"` // how long a recording's text is kept: 0 for ever, or an older host
}

// PolicySnapshot is the typed read of the owner policy the recording rules
// need (fixed model slots, speaker import switch, day staging window, main
// session and glossary).
type wireSessionPolicySnapshot = wireSessionpolicySnapshot

// PolicySessionRef is the main chat coordinate reported by the policy snapshot.
type wireSessionPolicySessionRef = wireSessionpolicySessionRef

// policySnapshotRequest is the bare host DomainRef (recording_id at the top
// level); the host decoder rejects unknown fields such as a domain_ref wrapper.
type wireSessionpolicySnapshotRequest struct {
	RecordingID string `json:"recording_id"`
}

// PolicySnapshot reads one consistent policy snapshot for recording id over
// the private session UDS.
func (c *wireSessionClient) PolicySnapshot(ctx context.Context, id string) (wireSessionPolicySnapshot, error) {
	req := wireSessionpolicySnapshotRequest{RecordingID: id}
	var out wireSessionPolicySnapshot
	err := c.call(ctx, wireSessionpathPolicySnapshot, req, &out)
	return out, err
}
