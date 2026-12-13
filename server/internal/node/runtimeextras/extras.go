// Package runtimewire decodes the fields a runtime adds to runtime.sessions rows for the node itself, rather than for
// the apps' session projections.
//
//persona:layer library
package runtimeextras

import (
	"encoding/json"
	"strings"
)

// ModeBaseline keeps the last observed mode per session for one runtime connection. It is confined to that
// connection's event loop and needs no lock.
type ModeBaseline struct {
	last map[string]string
}

// Changed reports whether id's observed mode differs from the last one and the previous value. The first report has
// an empty previous value; an unchanged report returns false.
func (b *ModeBaseline) Changed(id, mode string) (previous string, changed bool) {
	if b.last == nil {
		b.last = map[string]string{}
	}
	previous, seen := b.last[id]
	b.last[id] = mode
	return previous, !seen || previous != mode
}

// ObservedModes reads observed_mode from each row: the runtime's own effective mode, kept apart from the
// requested mode the node overlays on the session list. A push without the field returns nil.
func ObservedModes(params json.RawMessage) map[string]string {
	var p struct {
		Sessions []struct {
			SessionID string `json:"session_id"`
			Mode      string `json:"observed_mode"`
		} `json:"sessions"`
	}
	if json.Unmarshal(params, &p) != nil {
		return nil
	}
	var out map[string]string
	for _, s := range p.Sessions {
		if mode := strings.TrimSpace(s.Mode); mode != "" && s.SessionID != "" {
			if out == nil {
				out = map[string]string{}
			}
			out[s.SessionID] = mode
		}
	}
	return out
}

// ResumeArgvs reads resume_argv from each runtime.sessions row. validID applies the node's runtime-session ID rule.
func ResumeArgvs(params json.RawMessage, validID func(string) bool) map[string][]string {
	var p struct {
		Sessions []struct {
			SessionID  string   `json:"session_id"`
			ResumeArgv []string `json:"resume_argv"`
		} `json:"sessions"`
	}
	if json.Unmarshal(params, &p) != nil {
		return nil
	}
	out := map[string][]string{}
	for _, s := range p.Sessions {
		if Resumable(s.SessionID, s.ResumeArgv, validID) {
			out[s.SessionID] = s.ResumeArgv
		}
	}
	return out
}

// Resumable reports whether argv is a resume_argv the node takes for session id: a command, then its arguments;
// bounded, with no empty words.
func Resumable(id string, argv []string, validID func(string) bool) bool {
	if len(argv) == 0 || len(argv) > 16 || validID != nil && !validID(id) {
		return false
	}
	size := 0
	for _, w := range argv {
		size += len(w)
		if w == "" || strings.ContainsAny(w, "\x00\n\r") {
			return false
		}
	}
	return size <= 4096
}
