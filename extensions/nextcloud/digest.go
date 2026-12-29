package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxDigestQueryRunes  = 200
	maxDigestDays        = 365
	maxDigestLimit       = 50
	defaultDigestLimit   = 20
	maxDigestOutputRunes = 90000
	maxDigestOutputBytes = 90000
)

type digestString struct {
	set bool
	val string
}

func (s *digestString) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return errors.New("must be a string")
	}
	if !utf8.Valid(trimmed) || hasLoneSurrogateEscape(trimmed) {
		return errors.New("must be valid UTF-8")
	}
	var v string
	if err := json.Unmarshal(trimmed, &v); err != nil {
		return errors.New("must be a string")
	}
	s.set, s.val = true, v
	return nil
}

type digestInt struct {
	set bool
	val int
}

func (o *digestInt) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || (trimmed[0] != '-' && (trimmed[0] < '0' || trimmed[0] > '9')) {
		return errors.New("must be an integer")
	}
	for i, b := range trimmed {
		if i == 0 && b == '-' {
			if len(trimmed) == 1 {
				return errors.New("must be an integer")
			}
			continue
		}
		if b < '0' || b > '9' {
			return errors.New("must be an integer")
		}
	}
	n, err := strconv.ParseInt(string(trimmed), 10, 64)
	if err != nil || int64(int(n)) != n {
		return errors.New("must be an integer")
	}
	o.set, o.val = true, int(n)
	return nil
}

// hasLoneSurrogateEscape reports whether raw contains a JSON \u escape that
// encodes an unpaired UTF-16 surrogate. Go's decoder silently replaces such
// escapes with U+FFFD, so nextcloud_digest rejects them before decoding.
func hasLoneSurrogateEscape(raw []byte) bool {
	parseHex := func(i int) (uint64, bool) {
		if i+6 > len(raw) || raw[i] != '\\' || raw[i+1] != 'u' {
			return 0, false
		}
		var v uint64
		for j := i + 2; j < i+6; j++ {
			c := raw[j]
			var d uint64
			switch {
			case c >= '0' && c <= '9':
				d = uint64(c - '0')
			case c >= 'a' && c <= 'f':
				d = uint64(c-'a') + 10
			case c >= 'A' && c <= 'F':
				d = uint64(c-'A') + 10
			default:
				return 0, false
			}
			v = v<<4 | d
		}
		return v, true
	}
	inString := false
	for i := 0; i < len(raw); {
		b := raw[i]
		if !inString {
			if b == '"' {
				inString = true
			}
			i++
			continue
		}
		if b == '"' {
			inString = false
			i++
			continue
		}
		if b != '\\' {
			i++
			continue
		}
		if i+1 >= len(raw) {
			return false
		}
		if raw[i+1] != 'u' {
			i += 2
			continue
		}
		v, ok := parseHex(i)
		if !ok {
			return false
		}
		if v >= 0xD800 && v <= 0xDBFF {
			if low, ok := parseHex(i + 6); ok && low >= 0xDC00 && low <= 0xDFFF {
				i += 12
				continue
			}
			return true
		}
		if v >= 0xDC00 && v <= 0xDFFF {
			return true
		}
		i += 6
	}
	return false
}

type digestArgs struct {
	Query   string
	Kind    string
	Days    int
	DaysSet bool
	Limit   int
}

func parseDigestArgs(raw json.RawMessage) (digestArgs, error) {
	none := digestArgs{}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return none, errors.New("invalid arguments: expected a single bounded JSON object")
	}
	if len(trimmed) > maxArgsBytes {
		return none, errors.New("invalid arguments: expected a single bounded JSON object")
	}
	if !utf8.Valid(trimmed) {
		return none, errors.New("invalid arguments: expected valid UTF-8 JSON")
	}
	if hasLoneSurrogateEscape(trimmed) {
		return none, errors.New("invalid arguments: invalid Unicode surrogate escape")
	}
	var in struct {
		Query digestString `json:"query"`
		Kind  digestString `json:"kind"`
		Days  digestInt    `json:"days"`
		Limit digestInt    `json:"limit"`
	}
	if err := decodeStrictObject(trimmed, maxArgsBytes, &in, "query", "kind", "days", "limit"); err != nil {
		return none, err
	}
	if !in.Query.set {
		return none, errors.New("invalid arguments: query is required")
	}
	if !utf8.ValidString(in.Query.val) {
		return none, errors.New("invalid arguments: query must be valid UTF-8")
	}
	query := sanitizeSingleLine(in.Query.val)
	if query == "" {
		return none, errors.New("invalid arguments: query must not be empty after cleaning control and BiDi characters")
	}
	if n := utf8.RuneCountInString(query); n < 1 || n > maxDigestQueryRunes {
		return none, fmt.Errorf("invalid arguments: query must be 1 to %d characters", maxDigestQueryRunes)
	}
	if strings.Contains(query, "%") {
		return none, errors.New("invalid arguments: query must not contain percent wildcards")
	}
	kind := "all"
	if in.Kind.set {
		switch in.Kind.val {
		case "all", "markdown", "text", "other":
			kind = in.Kind.val
		default:
			return none, errors.New("invalid arguments: kind must be all, markdown, text or other")
		}
	}
	days := 0
	daysSet := false
	if in.Days.set {
		if in.Days.val < 1 || in.Days.val > maxDigestDays {
			return none, fmt.Errorf("invalid arguments: days must be between 1 and %d", maxDigestDays)
		}
		days, daysSet = in.Days.val, true
	}
	limit := defaultDigestLimit
	if in.Limit.set {
		if in.Limit.val < 1 || in.Limit.val > maxDigestLimit {
			return none, fmt.Errorf("invalid arguments: limit must be between 1 and %d", maxDigestLimit)
		}
		limit = in.Limit.val
	}
	return digestArgs{Query: query, Kind: kind, Days: days, DaysSet: daysSet, Limit: limit}, nil
}

func normalizeContentType(raw string) string {
	base := raw
	if i := strings.IndexByte(base, ';'); i >= 0 {
		base = base[:i]
	}
	return strings.ToLower(sanitizeSingleLine(base))
}

// safeFileSuffix returns the lowercase ASCII suffix of a validated relative
// path, or "" when the name has no safe suffix.
func safeFileSuffix(relPath string) string {
	base := relPath
	if i := strings.LastIndexByte(base, '/'); i >= 0 {
		base = base[i+1:]
	}
	dot := strings.LastIndexByte(base, '.')
	if dot <= 0 || dot == len(base)-1 {
		return ""
	}
	suffix := base[dot+1:]
	if len(suffix) == 0 || len(suffix) > 16 {
		return ""
	}
	for i := 0; i < len(suffix); i++ {
		c := suffix[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
			return ""
		}
	}
	return strings.ToLower(suffix)
}

func validMediaType(ct string) bool {
	if ct == "" {
		return true
	}
	slash := strings.IndexByte(ct, '/')
	if slash <= 0 || slash == len(ct)-1 || strings.IndexByte(ct[slash+1:], '/') >= 0 {
		return false
	}
	for i := 0; i < len(ct); i++ {
		c := ct[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '/' || c == '+' || c == '-' || c == '.' || c == '_' {
			continue
		}
		return false
	}
	return true
}

// classifyFileKind classifies a file as markdown, text or other from its
// ContentType and, when the type is missing or generic, its safe file suffix.
func classifyFileKind(contentType, relPath string) string {
	ct := normalizeContentType(contentType)
	if !validMediaType(ct) {
		return "other"
	}
	switch ct {
	case "text/markdown", "text/x-markdown":
		return "markdown"
	}
	if strings.HasPrefix(ct, "text/") || ct == "application/json" || ct == "application/xml" {
		return "text"
	}
	if ct == "" || ct == "application/octet-stream" || ct == "binary/octet-stream" {
		switch safeFileSuffix(relPath) {
		case "md", "markdown", "mdown", "mkd":
			return "markdown"
		case "txt", "text", "log", "csv", "tsv", "json", "jsonl", "xml", "yaml", "yml", "toml", "ini", "conf", "cfg":
			return "text"
		}
	}
	return "other"
}

func parseLastModified(raw string) (time.Time, bool) {
	s := sanitizeSingleLine(raw)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{http.TimeFormat, time.RFC1123, time.RFC1123Z, time.RFC850, time.ANSIC, time.RFC3339, time.RFC3339Nano} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func (a *app) digestTime() time.Time {
	if a != nil {
		if a.digestClock != nil {
			return a.digestClock().UTC()
		}
		if a.reviewClock != nil {
			return a.reviewClock().UTC()
		}
	}
	return time.Now().UTC()
}

type digestEntry struct {
	Path        string
	Item        fileEntry
	Kind        string
	Modified    time.Time
	HasModified bool
}

type digestCounts struct {
	Markdown int
	Text     int
	Other    int
}

func sortDigestEntries(entries []digestEntry) {
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		switch {
		case a.HasModified && b.HasModified:
			if !a.Modified.Equal(b.Modified) {
				return a.Modified.After(b.Modified)
			}
		case a.HasModified:
			return true
		case b.HasModified:
			return false
		}
		return a.Path < b.Path
	})
}

func countDigestKinds(entries []digestEntry) digestCounts {
	var counts digestCounts
	for _, entry := range entries {
		switch entry.Kind {
		case "markdown":
			counts.Markdown++
		case "text":
			counts.Text++
		default:
			counts.Other++
		}
	}
	return counts
}

func digestLimitHint(limit int) string {
	if limit < maxDigestLimit {
		return "raise limit to see more."
	}
	return "narrow query, kind or days to see more."
}

// buildDigestReport sorts, filters, deduplicates by relative path (the caller
// keeps the first entry per path), counts real kinds and renders the bounded
// report. All untrusted metadata is normalized and redacted before display.
func buildDigestReport(entries []digestEntry, args digestArgs, now time.Time, username, password string) string {
	sorted := append([]digestEntry(nil), entries...)
	sortDigestEntries(sorted)
	counts := countDigestKinds(sorted)
	now = now.UTC()
	var cutoff time.Time
	if args.DaysSet {
		cutoff = now.Add(-time.Duration(args.Days) * 24 * time.Hour)
	}
	matched := make([]digestEntry, 0, len(sorted))
	for _, entry := range sorted {
		if args.Kind != "all" && entry.Kind != args.Kind {
			continue
		}
		if args.DaysSet {
			if !entry.HasModified || entry.Modified.Before(cutoff) {
				continue
			}
		}
		matched = append(matched, entry)
	}
	shown := matched
	if len(shown) > args.Limit {
		shown = shown[:args.Limit]
	}
	daysLabel := "any"
	if args.DaysSet {
		daysLabel = strconv.Itoa(args.Days)
	}
	displayQuery := clipText(sanitizeSingleLine(redactInline(args.Query, username, password)), maxDigestQueryRunes)
	var b strings.Builder
	fmt.Fprintf(&b, "Nextcloud digest | query: %q | kind: %s | days: %s | scanned: %d | markdown: %d | text: %d | other: %d | matched: %d | limit: %d\n",
		displayQuery, args.Kind, daysLabel, len(sorted), counts.Markdown, counts.Text, counts.Other, len(matched), args.Limit)
	if len(matched) == 0 {
		b.WriteString("No files matched.\n")
		return clipOutput(redactMultiline(b.String(), username, password), maxDigestOutputRunes, maxDigestOutputBytes)
	}
	for _, entry := range shown {
		path := clipText(redactInline(entry.Path, username, password), 500)
		name := clipText(redactInline(entry.Item.DisplayName, username, password), 500)
		contentType := clipText(redactInline(entry.Item.ContentType, username, password), 120)
		modified := clipText(redactInline(entry.Item.LastModified, username, password), 120)
		fmt.Fprintf(&b, "- File %s: %s | kind: %s | type: %s | bytes: %d | modified: %s | id: %d\n",
			path, name, entry.Kind, contentType, entry.Item.ContentLength, modified, entry.Item.FileID)
	}
	body := redactMultiline(b.String(), username, password)
	if len(matched) <= len(shown) {
		return clipOutput(body, maxDigestOutputRunes, maxDigestOutputBytes)
	}
	hint := redactMultiline(fmt.Sprintf("Showing first %d of %d matched files; %s\n", len(shown), len(matched), digestLimitHint(args.Limit)), username, password)
	if utf8.RuneCountInString(body)+utf8.RuneCountInString(hint) <= maxDigestOutputRunes && len(body)+len(hint) <= maxDigestOutputBytes {
		return body + hint
	}
	// Reserve room for the hint so large rows never hide that more files matched.
	const sep = "\n"
	availRunes := maxDigestOutputRunes - utf8.RuneCountInString(hint) - utf8.RuneCountInString(sep)
	availBytes := maxDigestOutputBytes - len(hint) - len(sep)
	if availRunes <= 0 || availBytes <= 0 {
		return clipOutput(hint, maxDigestOutputRunes, maxDigestOutputBytes)
	}
	clipped := clipOutput(strings.TrimRight(body, "\n"), availRunes, availBytes)
	return clipped + sep + hint
}

// clipRunesBytes clips s to at most maxRunes runes and maxBytes UTF-8 bytes.
func clipRunesBytes(s string, maxRunes, maxBytes int) string {
	if maxRunes <= 0 || maxBytes <= 0 {
		return ""
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= maxRunes {
			break
		}
		size := utf8.RuneLen(r)
		if size < 0 {
			size = utf8.RuneLen(utf8.RuneError)
		}
		if b.Len()+size > maxBytes {
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// clipOutput bounds text to both maxRunes characters and maxBytes UTF-8 bytes,
// appending an ellipsis when anything is cut.
func clipOutput(text string, maxRunes, maxBytes int) string {
	if maxRunes <= 0 || maxBytes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(text) <= maxRunes && len(text) <= maxBytes {
		return text
	}
	const ellipsis = "…"
	limitRunes := maxRunes - utf8.RuneCountInString(ellipsis)
	limitBytes := maxBytes - len(ellipsis)
	if limitRunes < 0 || limitBytes < 0 {
		return clipRunesBytes(text, maxRunes, maxBytes)
	}
	return clipRunesBytes(text, limitRunes, limitBytes) + ellipsis
}
