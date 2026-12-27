// Package bookmarks reads an explicitly supplied Netscape bookmark export.
// The tokenizer never visits a link or loads an image or browser profile.
package bookmarks

import (
	"errors"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"golang.org/x/net/html"
)

const (
	MaxBytes    = 1 << 20
	MaxRows     = 2000
	MaxDepth    = 24
	MaxSelected = 25
	PageSize    = 12
	maxToken    = 256 << 10
)

var (
	ErrHTML  = errors.New("Choose a UTF-8 Netscape bookmark export with complete folders and links.")
	ErrLimit = errors.New("Choose a smaller export with at most 1 MiB, 2000 links and 24 folder levels.")
	ErrInput = errors.New("Check the bookmark import arguments.")
)

type bookmark struct {
	title, folder, address string
	issue                  string
}

type exportReader struct {
	declared, opened, closed bool
	folders                  []string
	pending                  string
	element                  string
	body                     strings.Builder
	address                  string
	badHref                  bool
	rows                     []bookmark
}

func cleanLabel(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func safeLabel(s string, limit int) bool {
	return utf8.RuneCountInString(s) <= limit && strings.IndexFunc(s, func(c rune) bool {
		return c == utf8.RuneError || unicode.IsControl(c) || unicode.Is(unicode.Cf, c)
	}) < 0
}

func (r *exportReader) start(token html.Token) error {
	switch token.Data {
	case "dl":
		if !r.declared || r.closed || r.element != "" {
			return ErrHTML
		}
		if len(r.folders) >= MaxDepth+1 {
			return ErrLimit
		}
		r.opened = true
		r.folders = append(r.folders, r.pending)
		r.pending = ""
	case "h3", "a":
		if !r.opened || r.closed || r.pending != "" || r.element != "" {
			return ErrHTML
		}
		r.element = token.Data
		r.body.Reset()
		if token.Data == "a" {
			if len(r.rows) >= MaxRows {
				return ErrLimit
			}
			r.address = ""
			count := 0
			for _, a := range token.Attr {
				if a.Key == "href" && a.Namespace == "" {
					r.address = a.Val
					count++
				}
			}
			r.badHref = count != 1
		}
	case "br":
		if r.element != "" {
			r.body.WriteByte(' ')
		}
	}
	return nil
}

func (r *exportReader) end(name string) error {
	switch name {
	case "dl":
		if len(r.folders) == 0 || r.element != "" || r.pending != "" {
			return ErrHTML
		}
		r.folders = r.folders[:len(r.folders)-1]
		if len(r.folders) == 0 {
			r.closed = true
		}
	case "h3", "a":
		if r.element != name {
			return ErrHTML
		}
		r.element = ""
		label := cleanLabel(r.body.String())
		if name == "h3" {
			if label == "" || !safeLabel(label, kernel.MaxTitle) {
				return ErrHTML
			}
			r.pending = label
			return nil
		}
		folder := strings.TrimPrefix(strings.Join(r.folders, " / "), " / ")
		row := bookmark{title: label, folder: folder, address: r.address}
		switch {
		case r.badHref:
			row.issue = "invalid_link"
		case !safeLabel(label, kernel.MaxTitle):
			row.issue = "invalid_title"
		case !safeLabel(folder, kernel.MaxText):
			row.issue = "folder_too_long"
		}
		r.rows = append(r.rows, row)
	}
	return nil
}

func parseExport(source string) ([]bookmark, error) {
	if len(source) > MaxBytes {
		return nil, ErrLimit
	}
	if !utf8.ValidString(source) || strings.ContainsRune(source, 0) {
		return nil, ErrHTML
	}
	decoder := html.NewTokenizer(strings.NewReader(strings.TrimPrefix(source, "\ufeff")))
	decoder.SetMaxBuf(maxToken)
	var r exportReader
	var ignore []string
	for {
		kind := decoder.Next()
		if kind == html.ErrorToken {
			if errors.Is(decoder.Err(), html.ErrBufferExceeded) {
				return nil, ErrLimit
			}
			if !errors.Is(decoder.Err(), io.EOF) || !r.closed || len(ignore) != 0 || r.element != "" {
				return nil, ErrHTML
			}
			return r.rows, nil
		}
		if kind == html.CommentToken {
			continue
		}
		if kind == html.TextToken {
			if len(ignore) == 0 && r.element != "" {
				r.body.Write(decoder.Text())
			}
			continue
		}
		oneLink := false
		if kind == html.StartTagToken {
			oneLink = singleHref(decoder.Raw())
		}
		tok := decoder.Token()
		if len(ignore) > 0 {
			if kind == html.EndTagToken && tok.Data == ignore[len(ignore)-1] {
				ignore = ignore[:len(ignore)-1]
			} else if kind == html.StartTagToken && tok.Data == "template" {
				if len(ignore) >= MaxDepth {
					return nil, ErrLimit
				}
				ignore = append(ignore, tok.Data)
			}
			continue
		}
		switch kind {
		case html.DoctypeToken:
			if r.declared || r.opened || !strings.EqualFold(strings.TrimSpace(tok.Data), "NETSCAPE-Bookmark-file-1") {
				return nil, ErrHTML
			}
			r.declared = true
		case html.StartTagToken, html.SelfClosingTagToken:
			switch tok.Data {
			case "script", "style", "template", "noscript":
				if kind == html.StartTagToken {
					ignore = append(ignore, tok.Data)
				}
				continue
			case "a", "dl", "h3":
				if kind == html.SelfClosingTagToken {
					return nil, ErrHTML
				}
			}
			if err := r.start(tok); err != nil {
				return nil, err
			}
			if tok.Data == "a" && !oneLink {
				r.badHref = true
			}
		case html.EndTagToken:
			if err := r.end(tok.Data); err != nil {
				return nil, err
			}
		}
	}
}
