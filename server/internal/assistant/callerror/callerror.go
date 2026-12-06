// Package callerror is what an error from a call to one of the user's machines, or to an app the hub runs, says about
// what happened on the other side: whether the node marked the write as delivered, whether a node refused a profile
// only Claude Code takes, and whether an app answered that it has no such method. Each reads the error alone, so the
// root package and the components that ask the same question read them here instead of declaring a method for each
// (#24453).
//
// The root's sendUnknown is not here: it reads two of the root's own error types, which the root's node-write path
// constructs, so it stays the schedule's Host method until that path moves.
//
// It computes from the error it is handed, so it is a library: it does nothing of its own for an application layer to
// show (docs/server/architecture.md "Layers").
//
//persona:layer library
package callerror

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Delivered is what err says the node did with a write ("none", "unknown", "yes"), "" when it says nothing.
func Delivered(err error) string {
	var re *rpc.Error
	if !errors.As(err, &re) || len(re.Data) == 0 {
		return ""
	}
	var d struct {
		Delivered string `json:"delivered"`
	}
	_ = json.Unmarshal(re.Data, &d)
	return d.Delivered
}

// ProfileRefused: the node refused a config_dir because the launcher runs another agent than Claude Code, before
// starting anything (assistantwire.ConfigDirClaudeOnly; its own words, also from a node older than the constant).
func ProfileRefused(err error) bool {
	return err != nil && strings.Contains(err.Error(), assistantwire.ConfigDirClaudeOnly)
}

// Unsupported says whether a connector answered that it has no such method.
func Unsupported(err error) bool {
	var re *rpc.Error
	if errors.As(err, &re) {
		switch re.Code {
		case "unknown_method", "unsupported", "no_capability":
			return true
		}
	}
	return false
}
