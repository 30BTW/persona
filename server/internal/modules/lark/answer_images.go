package lark

import (
	"context"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
)

const (
	// answerImageUploadTimeout bounds one image fetch + Feishu upload RPC so a slow remote host or
	// Feishu upload never consumes the answer's shared send context.
	answerImageUploadTimeout = 10 * time.Second
	// answerImageTotalTimeout bounds all Markdown block-image work for one answer, matching
	// diagramImageTotalTimeout so the prose answer always keeps most of its send budget.
	answerImageTotalTimeout = 20 * time.Second
	// feishuScopeMissingCode is Feishu's tenant permission denied code (e.g. missing im:resource).
	feishuScopeMissingCode = 99991672
)

type answerImageMemoEntry struct {
	key string
	ok  bool
}

type feishuAnswerImageResolver struct {
	s          core
	machine    string
	allowLocal bool

	mu           sync.Mutex
	deadline     time.Time
	scopeMissing bool
	cache        map[string]answerImageMemoEntry
}

// answerImageResolver builds a request-scoped, memoized, timeout-bounded AnswerImageResolver for
// one Feishu answer, push, or mirror. One answer is laid out up to three times in turn.go (unified
// probe, final cards, worker fallback); memoization ensures each image is fetched and uploaded at
// most once. When allowLocal is false, local filesystem paths are never read.
func (s core) answerImageResolver(machine string, allowLocal bool) botcard.AnswerImageResolver {
	r := &feishuAnswerImageResolver{
		s:          s,
		machine:    machine,
		allowLocal: allowLocal,
		deadline:   time.Now().Add(answerImageTotalTimeout),
		cache:      map[string]answerImageMemoEntry{},
	}
	return botcard.AnswerImageResolverFunc(r.resolve)
}

func (r *feishuAnswerImageResolver) resolve(ctx context.Context, _ string, address string) (string, bool) {
	if strings.TrimSpace(address) == "" {
		return "", false
	}
	r.mu.Lock()
	if entry, seen := r.cache[address]; seen {
		r.mu.Unlock()
		return entry.key, entry.ok
	}
	if r.scopeMissing {
		r.mu.Unlock()
		return "", false
	}
	deadline := r.deadline
	r.mu.Unlock()

	if ctx.Err() != nil || !time.Now().Before(deadline) {
		return r.remember(address, "", false)
	}
	resolveCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	stepCtx, stepCancel := context.WithTimeout(resolveCtx, answerImageUploadTimeout)
	defer stepCancel()

	blob, ok := r.s.h.resolveAnswerImage(stepCtx, r.machine, r.allowLocal, address)
	if !ok || len(blob.Data) == 0 {
		return r.remember(address, "", false)
	}

	var res struct {
		ImageKey string `json:"image_key"`
	}
	params := map[string]any{"name": answerImageFilename(blob.MIME), "data": blob.Data}
	if err := r.s.appCall(stepCtx, assistantwire.FeishuUploadImage, params, &res); err != nil {
		if botcard.ErrorCode(err) == feishuScopeMissingCode || kitErrCode(err) == feishuScopeMissingCode {
			r.mu.Lock()
			r.scopeMissing = true
			r.mu.Unlock()
			r.s.logf("bots: answer image upload failed (%s): missing im:resource permission (%v)", safeImageLogTarget(address), err)
		} else {
			r.s.logf("bots: answer image upload failed (%s): %v", safeImageLogTarget(address), err)
		}
		return r.remember(address, "", false)
	}
	if !botcard.ValidImageKey(res.ImageKey) {
		r.s.logf("bots: answer image upload returned invalid image_key (%s)", safeImageLogTarget(address))
		return r.remember(address, "", false)
	}
	return r.remember(address, res.ImageKey, true)
}

func (r *feishuAnswerImageResolver) remember(address, key string, ok bool) (string, bool) {
	r.mu.Lock()
	r.cache[address] = answerImageMemoEntry{key: key, ok: ok}
	r.mu.Unlock()
	return key, ok
}

func answerImageFilename(mime string) string {
	switch mime {
	case "image/jpeg":
		return "image.jpg"
	case "image/webp":
		return "image.webp"
	case "image/gif":
		return "image.gif"
	default:
		return "image.png"
	}
}

// safeImageLogTarget avoids logging local paths, credentials, or URL query strings.
func safeImageLogTarget(address string) string {
	u, err := url.Parse(address)
	if err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
		return u.Scheme + "://" + u.Host
	}
	return "local"
}
