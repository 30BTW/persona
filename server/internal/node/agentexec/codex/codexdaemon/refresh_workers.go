package codexdaemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/proto"
)

// TurnSummary is the minimal per-turn snapshot returned by thread/read or thread/resume.
type TurnSummary struct {
	id     string
	status string
}

// UnmarshalJSON decodes a turn summary from a Codex app-server response.
func (s *TurnSummary) UnmarshalJSON(raw []byte) error {
	var wire struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return err
	}
	s.id, s.status = wire.ID, wire.Status
	return nil
}

// ID returns the turn identifier.
func (s TurnSummary) ID() string { return s.id }

// Status returns the turn status string.
func (s TurnSummary) Status() string { return s.status }

// ResolveTurns derives the active in-progress turn ID and interrupted flag from
// a thread's turn list.
func ResolveTurns(turns []TurnSummary, ended, statusType, curTurn string, onlyWhenEmpty, prevInterrupted bool) (turn string, interrupted bool) {
	turn, interrupted = curTurn, prevInterrupted
	for _, item := range turns {
		if item.status == "inProgress" && item.id != ended && (!onlyWhenEmpty || turn == "") {
			turn = item.id
		}
	}
	if len(turns) > 0 && turn == "" && statusType != "active" {
		interrupted = turns[len(turns)-1].status == "interrupted"
	}
	return turn, interrupted
}

// ResolveExternalTurn updates externalTurn and personaTurn from a thread's status.
func ResolveExternalTurn(status, turn, personaTurn string, startingPersona, prevExternal bool) (nextPersona string, external bool) {
	if status == proto.StatusWorking || status == proto.StatusBlocked {
		if !startingPersona && (personaTurn == "" || (turn != "" && turn != personaTurn)) {
			return personaTurn, true
		}
		return personaTurn, prevExternal
	}
	return "", false
}

// RejoinIDs returns remembered session IDs for serverID that are not exited.
func RejoinIDs(joined map[string]string, serverID string, isExited func(string) bool) []string {
	var out []string
	for id, instance := range joined {
		if instance == serverID && (isExited == nil || !isExited(id)) {
			out = append(out, id)
		}
	}
	return out
}

// ControlSocketGone reports whether endpoint is home's control socket and is missing.
func ControlSocketGone(endpoint, home string) bool {
	return endpoint == codexhome.ControlEndpoint(home) && SocketGone(home, nil) != nil
}

type handshakeClientInfo struct {
	Name    string `json:"name"`
	Title   string `json:"title"`
	Version string `json:"version"`
}

type handshakeCapabilities struct {
	ExperimentalAPI bool `json:"experimentalApi"`
}

type handshakeParams struct {
	ClientInfo   handshakeClientInfo   `json:"clientInfo"`
	Capabilities handshakeCapabilities `json:"capabilities"`
}

type initializedNotification struct {
	JSONRPC string   `json:"jsonrpc"`
	Method  string   `json:"method"`
	Params  struct{} `json:"params"`
}

// Handshake runs initialize + initialized on a Codex app-server wire and checks
// that any reported codexHome matches expectedHome.
func Handshake(
	ctx context.Context,
	call func(context.Context, string, any, any) error,
	send func(any) error,
	version, expectedHome, userHome string,
	canonical func(string, string) string,
) (userAgent, platformOs json.RawMessage, homeMismatch bool, err error) {
	hctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	var init struct {
		CodexHome  string          `json:"codexHome"`
		UserAgent  json.RawMessage `json:"userAgent"`
		PlatformOs json.RawMessage `json:"platformOs"`
	}
	err = call(hctx, "initialize", handshakeParams{
		ClientInfo:   handshakeClientInfo{Name: "persona", Title: "Persona", Version: version},
		Capabilities: handshakeCapabilities{ExperimentalAPI: true},
	}, &init)
	cancel()
	if err != nil {
		return nil, nil, false, err
	}
	if init.CodexHome != "" && canonical(init.CodexHome, userHome) != expectedHome {
		return nil, nil, true, nil
	}
	if err = send(initializedNotification{JSONRPC: "2.0", Method: "initialized"}); err != nil {
		return nil, nil, false, err
	}
	return init.UserAgent, init.PlatformOs, false, nil
}

// ReadBatchResult holds the outcome of one concurrent thread/read call.
type ReadBatchResult[T any] struct {
	data  T
	err   error
	cut   bool
	asked bool
}

// Data returns the decoded value returned by fn.
func (r ReadBatchResult[T]) Data() T { return r.data }

// Err returns the error returned by fn, if any.
func (r ReadBatchResult[T]) Err() error { return r.err }

// Cut reports whether the read was not completed before the parent context ended.
func (r ReadBatchResult[T]) Cut() bool { return r.cut }

// Asked reports whether fn was actually invoked for this item.
func (r ReadBatchResult[T]) Asked() bool { return r.asked }

// ReadBatchConcurrently runs fn across ids using up to workers goroutines,
// applying perReadWait to each call while respecting the parent ctx budget.
func ReadBatchConcurrently[T any](
	ctx context.Context,
	ids []string,
	workers int,
	perReadWait time.Duration,
	fn func(context.Context, string) (T, error),
) []ReadBatchResult[T] {
	results := make([]ReadBatchResult[T], len(ids))
	for i := range results {
		results[i].cut = true
	}
	if len(ids) == 0 {
		return results
	}
	work := make(chan int)
	var wg sync.WaitGroup
	for range min(workers, len(ids)) {
		wg.Go(func() {
			for i := range work {
				if ctx.Err() != nil {
					continue
				}
				rctx, rcancel := context.WithTimeout(ctx, perReadWait)
				data, err := fn(rctx, ids[i])
				rcancel()
				results[i] = ReadBatchResult[T]{
					data:  data,
					err:   err,
					cut:   err != nil && ctx.Err() != nil,
					asked: true,
				}
			}
		})
	}
dispatch:
	for i := range ids {
		select {
		case work <- i:
		case <-ctx.Done():
			break dispatch
		}
	}
	close(work)
	wg.Wait()
	return results
}

// FormatReadFailures summarizes failed or cut thread/read calls in a refresh pass.
func FormatReadFailures(serverID string, totalReads, failed, cut, waiting, ephemeral int, timedOut map[string]bool, firstErr, ctxErr error) string {
	timeouts := 0
	for _, ok := range timedOut {
		if ok {
			timeouts++
		}
	}
	return fmt.Sprintf("codex %s: thread/read failed for %d of %d threads (%d timed out, %d not read in time, %d waiting after a timeout, %d ephemeral skipped): %v",
		serverID, failed, totalReads, timeouts, cut, waiting, ephemeral, cmp.Or(firstErr, ctxErr))
}
