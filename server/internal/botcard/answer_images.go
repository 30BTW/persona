package botcard

import (
	"context"
	"strings"
	"unicode/utf8"
)

const (
	// answerMaxImages caps how many standalone Markdown block images are uploaded and embedded
	// natively in one answer, matching channel.ImagesMost.
	answerMaxImages = 4
	// answerMaxImageAttempts caps total image-resolution attempts per answer so an answer with
	// many broken image links cannot spend unbounded fetch/upload work.
	answerMaxImageAttempts = 8
)

// AnswerImageResolver resolves a standalone Markdown block image (`![alt](dest)`) into a Feishu
// Card 2.0 image_key. Returning ok=false leaves the original image in prose so CardMarkdown's
// rewriteExternalMarkdownImages degrades it cleanly to a link or alt text without dropping text.
type AnswerImageResolver interface {
	ResolveAnswerImage(ctx context.Context, alt, address string) (imgKey string, ok bool)
}

type answerImageResolverFunc func(ctx context.Context, alt, address string) (string, bool)

func (f answerImageResolverFunc) ResolveAnswerImage(ctx context.Context, alt, address string) (string, bool) {
	return f(ctx, alt, address)
}

// AnswerImageResolverFunc adapts a function to AnswerImageResolver.
func AnswerImageResolverFunc(fn func(ctx context.Context, alt, address string) (string, bool)) AnswerImageResolver {
	if fn == nil {
		return nil
	}
	return answerImageResolverFunc(fn)
}

type answerImageRef struct {
	raw  string
	alt  string
	dest string
}

// answerBlockImages parses a trimmed line that contains nothing but one or more explicit inline
// Markdown images (`![alt](dest)`, including `<dest>` with spaces/parentheses and optional title)
// separated only by whitespace. Inline images mixed with prose, reference images, and linked
// image badges return ok=false so prose rendering stays untouched.
func answerBlockImages(trimmed string) ([]answerImageRef, bool) {
	if !strings.HasPrefix(trimmed, "![") {
		return nil, false
	}
	var refs []answerImageRef
	pos := 0
	for pos < len(trimmed) {
		for pos < len(trimmed) && (trimmed[pos] == ' ' || trimmed[pos] == '\t') {
			pos++
		}
		if pos >= len(trimmed) {
			break
		}
		if pos+1 >= len(trimmed) || trimmed[pos] != '!' || trimmed[pos+1] != '[' {
			return nil, false
		}
		end, kind := scanLinkOrImage(trimmed, pos+1, true)
		if kind != nonProseImage || end <= pos {
			return nil, false
		}
		raw := trimmed[pos:end]
		closeBracket := findClosingBracket(raw, 1)
		if closeBracket < 1 || closeBracket+1 >= len(raw) || raw[closeBracket+1] != '(' || raw[len(raw)-1] != ')' {
			return nil, false
		}
		alt := strings.TrimSpace(raw[2:closeBracket])
		dest := parseImageDest(raw[closeBracket+2 : len(raw)-1])
		if dest == "" {
			return nil, false
		}
		refs = append(refs, answerImageRef{raw: raw, alt: alt, dest: dest})
		pos = end
	}
	if len(refs) == 0 {
		return nil, false
	}
	return refs, true
}

func answerImageBlock(imgKey, alt, raw string) (answerBlock, bool) {
	el := ImageBlock(imgKey, alt)
	if el == nil {
		return answerBlock{}, false
	}
	return sized(answerBlock{
		el:    el,
		src:   raw,
		size:  max(1, utf8.RuneCountInString(alt)),
		comps: 1,
	}), true
}

// HasImages reports whether c carries any native Feishu Card 2.0 img element anywhere in its body.
func (c *Card) HasImages() bool {
	if c == nil {
		return false
	}
	return elementsHaveImages(c.Body.Elements)
}

func elementsHaveImages(els []any) bool {
	for _, raw := range els {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if m["tag"] == "img" {
			return true
		}
		switch m["tag"] {
		case "column_set":
			cols, _ := m["columns"].([]any)
			for _, rawCol := range cols {
				col, ok := rawCol.(map[string]any)
				if !ok {
					continue
				}
				inner, _ := col["elements"].([]any)
				if elementsHaveImages(inner) {
					return true
				}
			}
		case "collapsible_panel", "form", "interactive_container":
			inner, _ := m["elements"].([]any)
			if elementsHaveImages(inner) {
				return true
			}
		}
	}
	return false
}
