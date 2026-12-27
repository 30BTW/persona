package main

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
)

const (
	maxADFDepth        = 64
	maxADFJSONDepth    = maxADFDepth*2 + 16
	maxADFNodes        = 4096
	maxADFSkipTokens   = 65536
	maxADFRichTextRune = 32768
)

type adfDoc struct {
	Type    string         `json:"type"`
	Version int            `json:"version"`
	Content []adfParagraph `json:"content"`
}

type adfParagraph struct {
	Type    string        `json:"type"`
	Content []adfTextNode `json:"content,omitempty"`
}

type adfTextNode struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// adfDocument turns plain text into an Atlassian Document Format document, the form Jira Cloud's REST v3 takes for a
// description and a comment body. Each line is a paragraph with one text node; a blank line is a paragraph without
// content, because a text node must not be empty. Nothing is parsed, so the text stays what the user wrote.
func adfDocument(text string) adfDoc {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	content := make([]adfParagraph, 0, len(lines))
	for _, line := range lines {
		paragraph := adfParagraph{Type: "paragraph"}
		if line != "" {
			paragraph.Content = []adfTextNode{{Type: "text", Text: line}}
		}
		content = append(content, paragraph)
	}
	return adfDoc{Type: "doc", Version: 1, Content: content}
}

type adfFrameKind uint8

const (
	adfFrameNode adfFrameKind = iota
	adfFrameContent
	adfFrameSkipObj
	adfFrameSkipArr
)

type adfFrame struct {
	kind     adfFrameKind
	adfDepth int
}

// richText extracts plain text from either a plain JSON string or an Atlassian
// Document Format (ADF) JSON object in a single iterative pass, bounding stack
// depth, visited nodes, skipped tokens, and output runes so deeply nested or
// high-fanout payloads cannot stack-overflow or exhaust CPU/memory.
func richText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return ""
		}
		return clipText(text, maxADFRichTextRune)
	}
	if trimmed[0] != '{' {
		return ""
	}

	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return ""
	}

	var out strings.Builder
	runes := 0
	appendText := func(s string) {
		if s == "" || runes >= maxADFRichTextRune {
			return
		}
		if out.Len() > 0 {
			if runes+1 >= maxADFRichTextRune {
				runes = maxADFRichTextRune
				return
			}
			out.WriteByte(' ')
			runes++
		}
		for _, r := range s {
			if runes >= maxADFRichTextRune {
				return
			}
			out.WriteRune(r)
			runes++
		}
	}

	stack := make([]adfFrame, 1, 16)
	stack[0] = adfFrame{kind: adfFrameNode, adfDepth: 1}
	nodesVisited := 1
	skipTokens := 0
	truncated := false

	pushSkip := func(delim json.Delim) bool {
		if len(stack) >= maxADFJSONDepth {
			truncated = true
			return false
		}
		if delim == json.Delim('{') {
			stack = append(stack, adfFrame{kind: adfFrameSkipObj})
		} else {
			stack = append(stack, adfFrame{kind: adfFrameSkipArr})
		}
		return true
	}

	for len(stack) > 0 {
		top := stack[len(stack)-1]
		switch top.kind {
		case adfFrameNode:
			tok, err := dec.Token()
			if err != nil {
				return ""
			}
			if tok == json.Delim('}') {
				stack = stack[:len(stack)-1]
				continue
			}
			key, ok := tok.(string)
			if !ok {
				return ""
			}
			val, err := dec.Token()
			if err != nil {
				return ""
			}
			switch key {
			case "text":
				switch v := val.(type) {
				case string:
					appendText(v)
				case json.Delim:
					if !pushSkip(v) {
						return out.String()
					}
				}
			case "content":
				if delim, ok := val.(json.Delim); ok {
					if delim == json.Delim('[') {
						if len(stack) >= maxADFJSONDepth {
							return out.String()
						}
						if top.adfDepth >= maxADFDepth {
							stack = append(stack, adfFrame{kind: adfFrameSkipArr})
						} else {
							stack = append(stack, adfFrame{kind: adfFrameContent, adfDepth: top.adfDepth})
						}
					} else if !pushSkip(delim) {
						return out.String()
					}
				}
			default:
				if delim, ok := val.(json.Delim); ok {
					if !pushSkip(delim) {
						return out.String()
					}
				}
			}

		case adfFrameContent:
			tok, err := dec.Token()
			if err != nil {
				return ""
			}
			if tok == json.Delim(']') {
				stack = stack[:len(stack)-1]
				continue
			}
			switch v := tok.(type) {
			case json.Delim:
				if v == json.Delim('{') {
					if nodesVisited >= maxADFNodes || runes >= maxADFRichTextRune {
						return out.String()
					}
					nodesVisited++
					if len(stack) >= maxADFJSONDepth {
						return out.String()
					}
					nextDepth := top.adfDepth + 1
					if nextDepth > maxADFDepth {
						stack = append(stack, adfFrame{kind: adfFrameSkipObj})
					} else {
						stack = append(stack, adfFrame{kind: adfFrameNode, adfDepth: nextDepth})
					}
				} else if !pushSkip(v) {
					return out.String()
				}
			case string:
				if nodesVisited >= maxADFNodes || runes >= maxADFRichTextRune {
					return out.String()
				}
				nodesVisited++
				appendText(v)
			}

		case adfFrameSkipObj:
			skipTokens++
			if skipTokens > maxADFSkipTokens {
				return out.String()
			}
			tok, err := dec.Token()
			if err != nil {
				return ""
			}
			if tok == json.Delim('}') {
				stack = stack[:len(stack)-1]
				continue
			}
			if _, ok := tok.(string); !ok {
				return ""
			}
			val, err := dec.Token()
			if err != nil {
				return ""
			}
			if delim, ok := val.(json.Delim); ok {
				if !pushSkip(delim) {
					return out.String()
				}
			}

		case adfFrameSkipArr:
			skipTokens++
			if skipTokens > maxADFSkipTokens {
				return out.String()
			}
			tok, err := dec.Token()
			if err != nil {
				return ""
			}
			if tok == json.Delim(']') {
				stack = stack[:len(stack)-1]
				continue
			}
			if delim, ok := tok.(json.Delim); ok {
				if !pushSkip(delim) {
					return out.String()
				}
			}
		}
	}

	if !truncated {
		if _, err := dec.Token(); err != io.EOF {
			return ""
		}
	}
	return out.String()
}
