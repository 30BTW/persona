// Wave 12-3 supervision-round transcript anchor: the pure parsing and
// ancestor-chain walk that finds where a supervision round resumes. It has no
// Node or process state; the node root keeps the test-visible roundLine DTO
// and the roundTranscript projection.
package assistant

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
)

// RoundAnchor is the parsed resume point of a round transcript: anchor is the
// last ended turn before the second message ("" when none), version is the
// last writer's Claude Code version and size is the file size.
type RoundAnchor struct {
	anchor  string
	version string
	size    int64
}

// Anchor returns the resume anchor uuid.
func (a RoundAnchor) Anchor() string { return a.anchor }

// Version returns the last writer version seen in the transcript.
func (a RoundAnchor) Version() string { return a.version }

// Size returns the transcript file size.
func (a RoundAnchor) Size() int64 { return a.size }

// roundLine is the subset of a transcript line the anchor walk reads.
type roundLine struct {
	Type      string  `json:"type"`
	UUID      string  `json:"uuid"`
	Parent    *string `json:"parentUuid"`
	Sidechain bool    `json:"isSidechain"`
	Meta      bool    `json:"isMeta"`
	Summary   bool    `json:"isCompactSummary"`
	Version   string  `json:"version"`
	Message   *struct {
		StopReason string          `json:"stop_reason"`
		Content    json.RawMessage `json:"content"`
	} `json:"message"`
}

func (l roundLine) prompt() bool {
	var content json.RawMessage
	if l.Message != nil {
		content = l.Message.Content
	}
	return RoundLinePrompt(l.Type, l.Sidechain, l.Meta, l.Summary, l.Message != nil, content)
}

// RoundLinePrompt reports whether a line is a message someone wrote to the
// conversation: a user line that is no tool result, meta line or compaction
// summary.
func RoundLinePrompt(typ string, sidechain, meta, summary, hasMessage bool, content json.RawMessage) bool {
	if typ != "user" || sidechain || meta || summary || !hasMessage {
		return false
	}
	c := bytes.TrimSpace(content)
	if len(c) > 0 && c[0] == '"' {
		return true
	}
	var blocks []struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(c, &blocks) != nil {
		return false
	}
	for _, b := range blocks {
		if b.Type == "tool_result" {
			return false
		}
	}
	return len(blocks) > 0
}

// ParseRoundAnchor finds where a round resumes in the transcript at path: the
// last assistant line that ended a turn (stop_reason end_turn) before the
// second message, so the round reads the start message and its answer, not the
// start message merged into its own prompt. It counts only when it lies on the
// chain Claude Code resumes, walked back from the last user or assistant line:
// a compaction starts a new chain (its first turn is no longer an ancestor, and
// Claude Code refuses the anchor), and so does a file whose chain is broken.
// Sidechain lines (subagents) are not the conversation's.
func ParseRoundAnchor(path string) (RoundAnchor, error) {
	f, err := os.Open(path)
	if err != nil {
		return RoundAnchor{}, err
	}
	defer f.Close()
	var out RoundAnchor
	if st, err := f.Stat(); err == nil {
		out.size = st.Size()
	}
	up := map[string]string{} // line -> its parent ("" for a chain's start)
	messages := 0
	candidate, leaf := "", ""
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var l roundLine
			if json.Unmarshal(line, &l) == nil {
				if l.Version != "" {
					out.version = l.Version
				}
				if l.UUID != "" && !l.Sidechain {
					if _, seen := up[l.UUID]; !seen {
						parent := ""
						if l.Parent != nil {
							parent = *l.Parent
						}
						up[l.UUID] = parent
					}
					if l.prompt() {
						messages++
					}
					if l.Type == "user" || l.Type == "assistant" {
						leaf = l.UUID
					}
					if messages == 1 && l.Type == "assistant" && l.Message != nil && l.Message.StopReason == "end_turn" {
						candidate = l.UUID
					}
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out, err
		}
	}
	if candidate == "" || leaf == "" {
		return out, nil
	}
	seen := map[string]bool{}
	for u := leaf; u != "" && !seen[u]; u = up[u] {
		if u == candidate {
			out.anchor = candidate
			break
		}
		seen[u] = true
	}
	return out, nil
}
