package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nwverse/persona-extensions/extensions/github/internal/readtools"
)

var errLowCheckQuota = errors.New("GitHub rate limit low")

// The Assistant and the catalog must agree about which reads span
// multiple requests under a single credential generation.
func accountBoundTool(name string) bool {
	switch name {
	case readtools.ReviewChangesTool, readtools.WorkReportTool, readtools.PullScopeTool, readtools.CheckCompareTool:
		return true
	}
	return false
}

// The token can be refreshed by other connector activity, even while no
// account name is cached. Bind every step after the first identity lookup
// to that credential and generation. Never persist them in the result.
func (c *Connector) accountRead(ctx context.Context, name string, args json.RawMessage, catalog bool) (string, error) {
	generation := c.authGeneration()
	if expected, ok := ctx.Value(authEpochContextKey{}).(uint64); ok && expected != generation {
		return "", ErrAccountChanged
	}
	ctx = WithAuthEpoch(ctx, generation)
	var session readSession
	var limited bool
	changed := func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return generation != c.authGen || session.token != "" && c.token != session.token
	}
	request := readtools.Request(func(ctx context.Context, method, path string, h http.Header, out any) (int, http.Header, error) {
		if method != http.MethodGet || changed() {
			return 0, nil, ErrAccountChanged
		}
		if name == readtools.CheckCompareTool && c.ratesLow() {
			limited = true
			return 0, nil, errLowCheckQuota
		}
		code, headers, err := c.requestInSession(ctx, method, path, h, nil, out, &session)
		if changed() {
			return 0, nil, ErrAccountChanged
		}
		return code, headers, err
	})
	var result string
	var err error
	if catalog {
		var raw json.RawMessage
		raw, _, err = request.CallJSON(ctx, name, args, ValidRepo)
		result = string(raw)
	} else {
		result, err = request.Call(ctx, name, args, ValidRepo)
	}
	if changed() {
		return "", ErrAccountChanged
	}
	if limited {
		return "", errLowCheckQuota
	}
	return result, err
}
