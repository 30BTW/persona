package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	changelogSummaryTimeout = 10 * time.Second
	changelogRetryAfter     = 2 * time.Minute
	changelogWorkers        = 3
	changelogRetryKeys      = 64
	changelogMaxHighlights  = 8
)

type ChangelogSummaryCache struct {
	mu      sync.Mutex
	running map[string]bool
	retry   map[string]time.Time
}

func ChangelogSummaryPath(dir, since, head string, lang i18n.Lang) string {
	key := sha256.Sum256([]byte(strings.Join([]string{"1", since, head, string(lang)}, "\x00")))
	return filepath.Join(dir, "cache", "changelog", hex.EncodeToString(key[:])+".json")
}

// Lookup never waits for a model. The running entry reserves the cache key until the atomic write completes.
// A failed generation reports one diagnostic to logf when provided.
func (c *ChangelogSummaryCache) Lookup(path string, changes int, start bool, ctx context.Context,
	summarize func(context.Context) (assistantwire.ChangelogSummaryDraft, error), logf func(string, ...any)) (assistantwire.ChangelogSummaryDraft, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var draft assistantwire.ChangelogSummaryDraft
	if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() && st.Size() <= 64<<10 {
		if _, err := Load(path, &draft); err == nil && changelogDraftProblem(draft, changes) == "" {
			return draft, false
		}
	}
	if c.running[path] {
		return assistantwire.ChangelogSummaryDraft{}, true
	}
	if !start || ctx == nil || ctx.Err() != nil || summarize == nil || len(c.running) >= changelogWorkers || time.Now().Before(c.retry[path]) {
		return assistantwire.ChangelogSummaryDraft{}, false
	}
	if c.running == nil {
		c.running = make(map[string]bool)
	}
	c.running[path] = true
	go c.generate(ctx, path, changes, summarize, logf)
	return assistantwire.ChangelogSummaryDraft{}, true
}

func (c *ChangelogSummaryCache) generate(ctx context.Context, path string, changes int,
	summarize func(context.Context) (assistantwire.ChangelogSummaryDraft, error), logf func(string, ...any)) {
	ctx, cancel := context.WithTimeout(ctx, changelogSummaryTimeout)
	defer cancel()
	draft, err := summarize(ctx)
	reason, detail := "", ""
	switch {
	case ctx.Err() == context.DeadlineExceeded || errors.Is(err, context.DeadlineExceeded):
		reason = "timeout"
	case ctx.Err() == context.Canceled || errors.Is(err, context.Canceled):
		reason, detail = "summarize_error", "canceled"
	case err != nil:
		reason = "summarize_error"
	default:
		draft = normalizeChangelogDraft(draft)
		if problem := changelogDraftProblem(draft, changes); problem != "" {
			reason, detail = "invalid_draft", problem
		} else if err := Save(path, draft); err != nil {
			reason = "save_error"
		}
	}
	c.finishGeneration(path, reason == "")
	// Error strings may contain model output, provider details, or local paths.
	if reason != "" && logf != nil {
		if detail != "" {
			logf("changelog summary failed reason=%s detail=%s", reason, detail)
		} else {
			logf("changelog summary failed reason=%s", reason)
		}
	}
}

func (c *ChangelogSummaryCache) finishGeneration(path string, saved bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.running, path)
	if saved {
		delete(c.retry, path)
		return
	}
	now := time.Now()
	if c.retry == nil {
		c.retry = make(map[string]time.Time)
	}
	if _, exists := c.retry[path]; !exists && len(c.retry) >= changelogRetryKeys {
		for candidate, until := range c.retry {
			if !now.Before(until) {
				delete(c.retry, candidate)
			}
		}
		if len(c.retry) >= changelogRetryKeys {
			var oldest string
			var oldestUntil time.Time
			hasOldest := false
			for candidate, until := range c.retry {
				if !hasOldest || until.Before(oldestUntil) {
					oldest = candidate
					oldestUntil = until
					hasOldest = true
				}
			}
			if hasOldest {
				delete(c.retry, oldest)
			}
		}
	}
	c.retry[path] = now.Add(changelogRetryAfter)
}

func normalizeChangelogDraft(draft assistantwire.ChangelogSummaryDraft) assistantwire.ChangelogSummaryDraft {
	if len(draft.Highlights) == changelogMaxHighlights+1 {
		draft.Highlights = draft.Highlights[:changelogMaxHighlights]
	}
	if len(draft.Highlights) > changelogMaxHighlights {
		return draft
	}
	draft.Highlights = slices.Clone(draft.Highlights)
	for i := range draft.Highlights {
		h := &draft.Highlights[i]
		if strings.Count(h.Description, "\n") == 1 {
			// A single LF or CRLF is a line wrap. Other control characters still fail validation.
			h.Description = strings.Replace(h.Description, "\r\n", "\n", 1)
			h.Description = strings.Replace(h.Description, "\n", " ", 1)
		}
	}
	return draft
}

// changelogDraftProblem returns a fixed diagnostic code, or an empty string for a valid draft.
func changelogDraftProblem(draft assistantwire.ChangelogSummaryDraft, changes int) string {
	minHighlights := 1
	if changes >= 5 {
		minHighlights = 5
	}
	if len(draft.Highlights) < minHighlights {
		return "too_few_highlights"
	}
	if len(draft.Highlights) > min(changelogMaxHighlights, changes) {
		return "too_many_highlights"
	}
	titles := make(map[string]bool, len(draft.Highlights))
	for _, h := range draft.Highlights {
		title, description := strings.TrimSpace(h.Title), strings.TrimSpace(h.Description)
		folded := strings.ToLower(title)
		switch {
		case title == "":
			return "empty_title"
		case description == "":
			return "empty_description"
		case titles[folded]:
			return "duplicate_title"
		case utf8.RuneCountInString(title) > 100:
			return "title_too_long"
		case utf8.RuneCountInString(description) > 320:
			return "description_too_long"
		case strings.IndexFunc(title, unicode.IsControl) >= 0:
			return "title_control_character"
		case strings.IndexFunc(description, unicode.IsControl) >= 0:
			return "description_control_character"
		}
		titles[folded] = true
	}
	return ""
}
