package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// maxNoticeAttempts is how often one notice is tried before it is dropped; the capture itself stays sorted.
	maxNoticeAttempts = 5
	noticeWait        = 30 * time.Second

	capabilityNotifyOccurrences = "notify_occurrences"
)

// errNoticeUnavailable means the hub cannot promise to accept one notice once, so nothing was sent. The notice waits.
var errNoticeUnavailable = errors.New("the hub does not deduplicate notifications")

// SortedNotifier tells the owner that a capture was sorted. It may be asked again for the same capture after a lost
// reply, so an implementation must make the repeat harmless.
type SortedNotifier interface {
	NotifySorted(ctx context.Context, capture Capture) error
}

type runtimeInfoReader interface {
	RuntimeInfo(context.Context) (wire.HubInfo, error)
}

type notifyClient interface {
	SendNotify(context.Context, ext.NotifyRequest) (ext.NotifyResult, error)
}

// hubNotifier sends through the owner's notification settings. The occurrence key belongs to the capture, so the hub
// accepts it once however often it is sent.
type hubNotifier struct {
	hub    runtimeInfoReader
	client notifyClient
}

func (n *hubNotifier) NotifySorted(ctx context.Context, capture Capture) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if n == nil || n.hub == nil || n.client == nil {
		return errNoticeUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, noticeWait)
	defer cancel()
	info, err := n.hub.RuntimeInfo(ctx)
	if err != nil {
		if noticeUnavailable(err) {
			return fmt.Errorf("%w: %w", errNoticeUnavailable, err)
		}
		return err
	}
	if !slices.Contains(info.Capabilities, capabilityNotifyOccurrences) {
		return errNoticeUnavailable
	}
	title, body := noticeText(capture, info.Locale)
	// Muted, held and duplicate answers are final too: the owner's settings decided.
	_, err = n.client.SendNotify(ctx, ext.NotifyRequest{
		OccurrenceKey: noticeOccurrenceKey(capture.ID),
		Title:         title,
		Body:          body,
		PushLevel:     ext.PushLevelP2,
	})
	if err != nil && noticeUnavailable(err) {
		return fmt.Errorf("%w: %w", errNoticeUnavailable, err)
	}
	return err
}

func noticeOccurrenceKey(id CaptureID) wire.NotifyOccurrenceKey {
	if id != "" {
		candidate := "sorted:" + string(id)
		if validNotifyOccurrenceKey(candidate) {
			return wire.NotifyOccurrenceKey(candidate)
		}
	}
	sum := sha256.Sum256([]byte(id))
	return wire.NotifyOccurrenceKey("sorted:h-" + hex.EncodeToString(sum[:16]))
}

func validNotifyOccurrenceKey(key string) bool {
	if len(key) == 0 || len(key) > 192 {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '.' || c == '_' || c == ':' || c == '+' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func noticeUnavailable(err error) bool {
	if errors.Is(err, ext.ErrClosed) {
		return true
	}
	var rpcErr *ext.Error
	if errors.As(err, &rpcErr) && rpcErr.Code == wire.ErrorCodePermissionDenied {
		return true
	}
	var httpErr *ext.HubHTTPError
	if errors.As(err, &httpErr) {
		return httpErr.StatusCode == http.StatusForbidden || httpErr.StatusCode == http.StatusServiceUnavailable
	}
	return false
}

// noticeText names a capture only when it may be named outside the owner's list; otherwise it is only counted. A filed one
// is said to be in the knowledge base.
func noticeText(capture Capture, locale string) (title, body string) {
	words := wordsFor(locale)
	name, ok := capture.SafeTitle()
	switch {
	case capture.Status == StatusFiled && ok:
		return words.text("title"), words.format("notice_filed", "{title}", name)
	case capture.Status == StatusFiled:
		return words.text("title"), words.count("notice_filed_private", 1)
	case !ok:
		return words.text("title"), words.count("brief_count", 1)
	}
	track, _ := capture.SafeTrack()
	return words.text("title"), filedLine(words, BriefEntry{Title: name, Track: track})
}
