package placement

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
)

// AssignRetryAfter is the hint returned to schedulers after an assignment RPC timeout.
const AssignRetryAfter = 250 * time.Millisecond

// HTTPError carries the HTTP status, machine-readable code and extra payload for a
// placement assignment rejection.
type HTTPError struct {
	status int
	code   string
	err    error
	extra  map[string]any
}

// NewHTTPError builds a placement HTTP error.
func NewHTTPError(status int, code string, err error, extra map[string]any) *HTTPError {
	return &HTTPError{status: status, code: code, err: err, extra: extra}
}

// Status returns the HTTP status.
func (e *HTTPError) Status() int { return e.status }

// Code returns the machine-readable error code.
func (e *HTTPError) Code() string { return e.code }

func (e *HTTPError) Error() string { return e.err.Error() }
func (e *HTTPError) Unwrap() error { return e.err }

// NodeRPCTimeout builds the rejection for a node RPC that exceeded the assignment budget.
func NodeRPCTimeout(machine string, budget time.Duration) *HTTPError {
	return NewHTTPError(http.StatusServiceUnavailable, "node_rpc_timeout",
		fmt.Errorf("node RPC to machine %q exceeded the %s assignment budget", machine, budget),
		map[string]any{
			"machine": machine, "retry_after_ms": AssignRetryAfter.Milliseconds(),
		})
}

// AssignRPCError returns the timeout rejection when ctx or cause indicates an RPC timeout, else nil.
func AssignRPCError(ctx context.Context, machine string, budget time.Duration, cause error) error {
	if IsContextTimeout(ctx, cause) {
		return NodeRPCTimeout(machine, budget)
	}
	return nil
}

// CASError maps a pending-placement CAS rejection to an HTTP error.
func CASError(casResult string, expectedVersion, currentVersion int, currentMachine string) error {
	status, code, err, extra := CASErrorDetail(casResult, expectedVersion, currentVersion, currentMachine)
	return NewHTTPError(status, code, err, extra)
}

// WriteErr encodes a placement HTTPError, falling back to the generic API error writer.
func WriteErr(w http.ResponseWriter, err error) {
	var pe *HTTPError
	if errors.As(err, &pe) {
		body := map[string]any{"error": pe.Error(), "code": pe.code}
		for k, v := range pe.extra {
			body[k] = v
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(pe.status)
		_ = json.NewEncoder(w).Encode(body)
		return
	}
	apierr.Write(w, http.StatusServiceUnavailable, err)
}
