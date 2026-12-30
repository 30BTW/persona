package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const workspaceAction = "workspace"

type workspaceMessages struct {
	open        string
	unavailable string
}

func workspaceMessagesFor(locale string) workspaceMessages {
	language, _, _ := strings.Cut(strings.ToLower(locale), "-")
	switch language {
	case "en":
		return workspaceMessages{
			open:        "Open side conversation",
			unavailable: "Couldn't open the side conversation. Refresh and try again.",
		}
	case "ja":
		return workspaceMessages{
			open:        "サイド会話を開く",
			unavailable: "サイド会話を開けませんでした。ページを更新して、もう一度お試しください。",
		}
	default:
		return workspaceMessages{
			open:        "打开侧边对话",
			unavailable: "暂时无法打开侧边对话，请刷新后再试",
		}
	}
}

func supportsPanel(r *ext.UIRequest) bool {
	// The button carries the rendered slug and revision in UI 4 action values.
	return (r.UIVersion == 0 || r.UIVersion >= 4) && slices.Contains(r.ConversationPresentations, wire.WorkspacePresentationPanel)
}

// The track list omits installation pins. Only offer the panel for one candidate
// of our declared kind, counting archived siblings too. The host verifies the pin.
func uniqueWorkspace(tracks []Track, slug string, revision int64) bool {
	if !validSlug(slug) || revision <= 0 {
		return false
	}
	found := false
	for _, t := range tracks {
		if t.Kind != "space" && t.Slug != slug {
			continue
		}
		if found || t.Kind != "space" || !isActiveSpace(t) || t.Template != "space" || t.Slug != slug || t.Revision != revision {
			return false
		}
		found = true
	}
	return found
}

func (c *pageCache) workspaceCurrent(f spaceReadFence) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.countFenceCurrentLocked(f)
}

func (a *App) openWorkspace(ctx context.Context, c *Client, epoch uint64, r *ext.UIRequest) (*wire.ActionResult, error) {
	unavailable := workspaceMessagesFor(r.Locale).unavailable
	slug := r.State
	revision, err := strconv.ParseInt(r.Values["revision"], 10, 64)
	if r.Contribution != "space" || !supportsPanel(r) || !validSlug(slug) || r.Values["slug"] != slug || err != nil || revision <= 0 {
		return notice(unavailable)
	}
	seq, ok := a.cache.beginTracksReadForEpoch(epoch)
	if !ok {
		return notice(unavailable)
	}
	tracks, err := c.Tracks(ctx)
	if err != nil {
		if spaceMDGone(err) {
			a.cache.invalidateSpaceForEpoch(slug, epoch)
		}
		return notice(unavailable)
	}
	fence := a.cache.reconcileTracksSnapshotForEpoch(tracks, seq, epoch, slug)[slug]
	if !fence.cacheable || !uniqueWorkspace(tracks, slug, revision) {
		return notice(unavailable)
	}
	// Recheck visibility after the click. A legacy listing cannot prove scoped access.
	if err := c.call(ctx, http.MethodGet, scopedConversationsPath(slug, 1), nil, nil); err != nil {
		if spaceMDGone(err) {
			a.cache.invalidateSpaceForEpoch(slug, epoch)
		}
		return notice(unavailable)
	}
	if !a.cache.workspaceCurrent(fence) {
		return notice(unavailable)
	}
	// The object key survives edits and renames. It never selects or authorizes a space.
	sum := sha256.Sum256([]byte("space-conversations/space/" + slug))
	return &wire.ActionResult{Conversation: &wire.ConversationIntent{
		Scope:        "space",
		ObjectRef:    wire.WorkspaceObjectRef(fmt.Sprintf("obj_%x", sum)),
		Presentation: wire.WorkspacePresentationPanel,
	}}, nil
}
