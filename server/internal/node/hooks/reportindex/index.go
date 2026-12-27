// Package reportindex builds bounded navigation data from successful Markdown writes.
//
//persona:layer library
package reportindex

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

const budget = 1024

type section struct {
	Depth      int    `json:"h"`
	Title      string `json:"title"`
	Start      int    `json:"from"`
	End        int    `json:"to"`
	Empty      bool   `json:"empty,omitempty"`
	Unverified bool   `json:"unverified,omitempty"`
}
type number struct {
	Value string `json:"value"`
	Line  int    `json:"line"`
}
type manifest struct {
	Sections   []section `json:"sections"`
	Numbers    []number  `json:"numbers,omitempty"`
	Empty      bool      `json:"empty,omitempty"`
	Unverified bool      `json:"unverified,omitempty"`
	Truncated  bool      `json:"truncated,omitempty"`
}

var numeric = lazyre.New(`[-+]?[0-9]+([.,][0-9]+)*%?`)
var gap = lazyre.New(`(?i)\b(unverified|not verified|todo|tbd)\b|未验证|待验证|未検証`) // i18n-ignore

func openFence(line string) string {
	if strings.HasPrefix(line, "```") {
		n := len(line) - len(strings.TrimLeft(line, "`"))
		if !strings.ContainsRune(line[n:], '`') {
			return line[:n]
		}
	} else if strings.HasPrefix(line, "~~~") {
		n := len(line) - len(strings.TrimLeft(line, "~"))
		return line[:n]
	}
	return ""
}

func parseHeading(line string) (int, string, bool) {
	i := strings.IndexAny(line, " \t")
	if i <= 0 {
		return 0, "", false
	}
	prefix := line[:i]
	if prefix != "#" && prefix != "##" && prefix != "###" {
		return 0, "", false
	}
	return len(prefix), strings.TrimSpace(line[i+1:]), true
}

// Build uses inclusive, one-based line ranges. Keep flags for the whole
// document even when individual sections no longer fit.
func Build(body string) json.RawMessage {
	body = strings.TrimPrefix(body, "\xef\xbb\xbf")
	m := manifest{Sections: []section{}, Empty: true}
	fence := ""
	lineNo := 0
	var current *section
	for raw := range strings.SplitSeq(body, "\n") {
		lineNo++
		line := strings.TrimSpace(raw)
		if fence != "" {
			if current != nil {
				current.End = lineNo
			}
			if strings.HasPrefix(line, fence) && strings.Trim(line, fence[:1]) == "" {
				fence = ""
			} else if line != "" {
				m.Empty = false
				if current != nil {
					current.Empty = false
				}
			}
			continue
		}
		if f := openFence(line); f != "" {
			if current != nil {
				current.End = lineNo
			}
			fence = f
			continue
		}
		if depth, title, ok := parseHeading(line); ok {
			current = nil
			if depth != 1 {
				if len(m.Sections) < 24 {
					if len(title) > 80 {
						title = strings.ToValidUTF8(title[:80], "") + "…"
						m.Truncated = true
					}
					m.Sections = append(m.Sections, section{Depth: depth, Title: title, Start: lineNo, End: lineNo, Empty: true})
					current = &m.Sections[len(m.Sections)-1]
				} else {
					m.Truncated = true
				}
			}
		} else if line != "" {
			m.Empty = false
			if current != nil {
				current.Empty = false
			}
		}
		if current != nil {
			current.End = lineNo
		}
		if gap.MatchString(line) {
			m.Unverified = true
			if current != nil {
				current.Unverified = true
			}
		}
		if len(m.Numbers) < 6 {
			for _, v := range numeric.FindAllString(line, -1) {
				if len(v) <= 24 {
					m.Numbers = append(m.Numbers, number{v, lineNo})
					if len(m.Numbers) == 6 {
						break
					}
				}
			}
		}
	}
	for {
		b, _ := json.Marshal(m)
		if len(b) <= budget {
			return b
		}
		m.Truncated = true
		switch {
		case len(m.Sections) > 1:
			m.Sections = m.Sections[:len(m.Sections)-1]
		case len(m.Numbers) > 0:
			m.Numbers = m.Numbers[:len(m.Numbers)-1]
		case len(m.Sections) > 0:
			m.Sections = nil
		default:
			return b
		}
	}
}
