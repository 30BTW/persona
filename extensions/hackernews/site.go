package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

// The site: the public Firebase API, which has no published rate limit but answers one item per request, so a list
// is its ids and then its items, read a few at a time. Answers are kept for a while, and an older copy stands in when
// a read fails. The API's paths and answers are all known here and in item.go.

// siteBase is the API (a variable so a test can point it at a fake).
var siteBase = "https://hacker-news.firebaseio.com/v0"

// webBase is where a story is for people (the links in the page and the tools).
const webBase = "https://news.ycombinator.com"

var userAgent = "persona-hackernews/" + about.Version

var (
	listFor      = 5 * time.Minute  // a list's ids are read again after this
	itemFor      = 5 * time.Minute  // an item (its score and comment count change) is read again after this
	refreshFloor = 30 * time.Second // a refresh this soon after a read answers from the cache
	parallel     = 8                // requests at a time
	cacheEntries = 2000
	answerMost   = int64(2 << 20)
)

var (
	errSlow      = errors.New("Hacker News answered too slowly; try again in a while")
	errBadAnswer = errors.New("Hacker News sent an answer that could not be read")
	errNotFound  = errors.New("Hacker News has no such item")
)

// site is the client with its cache.
type site struct {
	base string
	http *http.Client
	gate chan struct{} // at most parallel requests at once

	mu            sync.Mutex
	cache         map[string]cached
	seq           uint64
	inFlight      map[string]int
	fence         map[string]uint64
	notFoundFence map[string]uint64
}

type cached struct {
	body []byte
	at   time.Time
	seq  uint64
}

// reading is what get answers.
type reading struct {
	body  []byte
	at    time.Time // when it was read from the site
	live  bool      // this call read it, not the cache
	stale error     // why an older copy stands in for a failed read
	seq   uint64    // monotonic fetch sequence for cache/health ordering
}

func newSite(base string) *site {
	// The default transport, so the proxy a sandboxed extension is given still applies.
	return &site{
		base:          base,
		http:          ext.NewSafeHTTPClient(15 * time.Second),
		gate:          make(chan struct{}, parallel),
		cache:         map[string]cached{},
		inFlight:      map[string]int{},
		fence:         map[string]uint64{},
		notFoundFence: map[string]uint64{},
	}
}

func listPath(endpoint string) string { return "/" + endpoint + ".json" }
func itemPath(id int64) string        { return fmt.Sprintf("/item/%d.json", id) }
func itemURL(id int64) string         { return fmt.Sprintf("%s/item?id=%d", webBase, id) }

// get reads path, from the cache when it is younger than fresh (0 always reads). When the site fails, an older copy
// stands in and says why in stale, unless the thing is gone or the caller gave up.
func (s *site) get(ctx context.Context, path string, fresh time.Duration, validate func([]byte) error) (reading, error) {
	if err := ctx.Err(); err != nil {
		reqErr := requestError(err)
		if errors.Is(reqErr, context.Canceled) {
			return reading{}, context.Canceled
		}
		return reading{seq: s.nextSeq()}, reqErr
	}
	old, had, seq, freshHit := s.startFetch(path, fresh)
	if freshHit {
		return reading{body: old.body, at: old.at, seq: old.seq}, nil
	}
	defer s.endFetch(path)
	body, err := s.fetch(ctx, path)
	if err == nil && validate != nil {
		err = validate(body)
	}
	if err == nil {
		now := time.Now()
		stored, outcome := s.storeSeq(path, body, now, seq)
		if outcome == storeSuperseded {
			return reading{body: stored.body, at: stored.at, live: true, seq: stored.seq}, nil
		}
		return reading{body: body, at: now, live: true, seq: seq}, nil
	}
	if errors.Is(err, context.Canceled) {
		return reading{seq: seq}, context.Canceled
	}
	if errors.Is(err, errNotFound) {
		if newer, ok := s.evictSeq(path, seq); ok {
			return reading{body: newer.body, at: newer.at, live: true, seq: newer.seq}, nil
		}
		return reading{seq: seq}, err
	}
	switch fb, outcome := s.fallbackOnError(path, seq, old, had); outcome {
	case fallbackNewer:
		return reading{body: fb.body, at: fb.at, live: true, seq: fb.seq}, nil
	case fallbackStale:
		return reading{body: fb.body, at: fb.at, stale: err, seq: seq}, nil
	default:
		return reading{seq: seq}, err
	}
}

func (s *site) fetch(ctx context.Context, path string) ([]byte, error) {
	select {
	case s.gate <- struct{}{}:
		defer func() { <-s.gate }()
	case <-ctx.Done():
		return nil, requestError(ctx.Err())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	res, err := s.http.Do(req)
	if err != nil {
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		return nil, requestErrorCtx(ctx, err)
	}
	defer res.Body.Close()
	body, err := ext.ReadBounded(res.Body, answerMost)
	if err != nil {
		if errors.Is(err, ext.ErrResponseTooLarge) {
			return nil, errBadAnswer
		}
		return nil, requestErrorCtx(ctx, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, requestError(err)
	}
	switch {
	case res.StatusCode == http.StatusNotFound:
		return nil, errNotFound
	case res.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("Hacker News answered HTTP %d", res.StatusCode)
	case !json.Valid(body):
		return nil, errBadAnswer
	case bytes.Equal(bytes.TrimSpace(body), []byte("null")): // the API's answer for an id it does not have
		return nil, errNotFound
	}
	return body, nil
}

var authHeaderSecretRe = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[^\s"'` + "`" + `,;)\]]+`)

type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.err }

func scrubTransportText(text string) string {
	if strings.Contains(text, "://") && strings.Contains(text, "@") {
		var out strings.Builder
		out.Grow(len(text))
		for i := 0; i < len(text); {
			idx := strings.Index(text[i:], "://")
			if idx < 0 {
				out.WriteString(text[i:])
				break
			}
			authStart := i + idx + 3
			out.WriteString(text[i:authStart])
			rest := text[authStart:]
			// Stop only at RFC 3986 authority delimiters (/, ?, #), whitespace,
			// backslashes, double quotes, and angle brackets so valid userinfo
			// punctuation such as ', (, ), [, ] before '@' is still redacted.
			end := strings.IndexAny(rest, "/?#\\ \t\r\n\v\f\"<>")
			if end < 0 {
				end = len(rest)
			}
			// Preserve an immediately following "scheme://" when two URLs are
			// separated only by punctuation (e.g. a comma) without whitespace.
			if end > 0 && end < len(rest) && rest[end-1] == ':' && strings.HasPrefix(rest[end:], "//") {
				end--
			}
			authority := rest[:end]
			if at := strings.LastIndexByte(authority, '@'); at >= 0 {
				out.WriteString("[redacted]@")
				out.WriteString(authority[at+1:])
				i = authStart + end
			} else {
				i = authStart
			}
		}
		text = out.String()
	}
	return authHeaderSecretRe.ReplaceAllString(text, "${1} [redacted]")
}

// requestErrorCtx prefers the caller's context cancellation or deadline over wrapped
// transport errors (such as net.ErrClosed or io.ErrUnexpectedEOF) before falling back to requestError.
func requestErrorCtx(ctx context.Context, err error) error {
	if ctx != nil {
		switch {
		case errors.Is(ctx.Err(), context.Canceled):
			return context.Canceled
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			return errSlow
		}
	}
	return requestError(err)
}

// requestError says a failed request in words: too slow, the caller gone, or no way there.
func requestError(err error) error {
	var neterr net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &neterr) && neterr.Timeout():
		return errSlow
	}
	return &redactedError{msg: "cannot reach Hacker News: " + scrubTransportText(err.Error()), err: err}
}

func (s *site) nextSeq() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	return s.seq
}

func (s *site) startFetch(path string, fresh time.Duration) (old cached, had bool, seq uint64, freshHit bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, had = s.cache[path]
	if had && fresh > 0 && time.Since(old.at) < fresh {
		return old, true, old.seq, true
	}
	s.seq++
	if s.inFlight == nil {
		s.inFlight = map[string]int{}
	}
	s.inFlight[path]++
	return old, had, s.seq, false
}

func (s *site) endFetch(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inFlight == nil {
		return
	}
	if n := s.inFlight[path] - 1; n > 0 {
		s.inFlight[path] = n
		return
	}
	delete(s.inFlight, path)
	delete(s.fence, path)
	delete(s.notFoundFence, path)
}

func (s *site) lookup(path string) (cached, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.cache[path]
	return c, ok
}

type storeOutcome int

const (
	storeWritten storeOutcome = iota
	storeSuperseded
	storeFenced
)

// store keeps an answer; past cacheEntries the oldest go first.
func (s *site) store(path string, body []byte, at time.Time) {
	s.storeSeq(path, body, at, 0)
}

func (s *site) storeSeq(path string, body []byte, at time.Time, seq uint64) (cached, storeOutcome) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cache == nil {
		s.cache = map[string]cached{}
	}
	if seq > 0 {
		if prev, ok := s.cache[path]; ok && prev.seq > seq {
			return prev, storeSuperseded
		}
		if seq < s.fence[path] {
			return cached{}, storeFenced
		}
		if s.inFlight[path] > 0 && seq > s.fence[path] {
			if s.fence == nil {
				s.fence = map[string]uint64{}
			}
			s.fence[path] = seq
		}
	} else if prev, ok := s.cache[path]; ok && prev.at.After(at) {
		return prev, storeSuperseded
	}
	entry := cached{body: body, at: at, seq: seq}
	s.cache[path] = entry
	for len(s.cache) > cacheEntries && len(s.cache) > 0 {
		var oldest string
		var when time.Time
		for p, c := range s.cache {
			if oldest == "" || c.at.Before(when) {
				oldest, when = p, c.at
			}
		}
		delete(s.cache, oldest)
	}
	return entry, storeWritten
}

func (s *site) evictSeq(path string, seq uint64) (cached, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if prev, ok := s.cache[path]; ok && prev.seq > seq {
		return prev, true
	}
	if seq < s.fence[path] {
		return cached{}, false
	}
	if s.inFlight[path] > 0 {
		if seq > s.fence[path] {
			if s.fence == nil {
				s.fence = map[string]uint64{}
			}
			s.fence[path] = seq
		}
		if seq > s.notFoundFence[path] {
			if s.notFoundFence == nil {
				s.notFoundFence = map[string]uint64{}
			}
			s.notFoundFence[path] = seq
		}
	}
	delete(s.cache, path)
	return cached{}, false
}

type fallbackOutcome int

const (
	fallbackNone fallbackOutcome = iota
	fallbackNewer
	fallbackStale
)

func (s *site) fallbackOnError(path string, seq uint64, old cached, had bool) (cached, fallbackOutcome) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur, ok := s.cache[path]; ok {
		if cur.seq > seq {
			return cur, fallbackNewer
		}
		return cur, fallbackStale
	}
	if had && s.notFoundFence[path] <= old.seq {
		return old, fallbackStale
	}
	return cached{}, fallbackNone
}
