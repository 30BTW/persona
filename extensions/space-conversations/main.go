// Command space-conversations is the optional domain-space product surface.
// Core retains track execution and privacy policy; this program draws pages.
package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/pluginkit"
)

var manifest = pluginkit.PackagedManifest(authorManifest)

var about = func() (out struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}) {
	_ = json.Unmarshal(manifest, &out)
	return out
}()

//go:embed persona-extension.json
var authorManifest json.RawMessage

func main() { ext.Main(program()) }

type App struct {
	mu     sync.RWMutex
	drain  ext.DrainGate
	client *Client
	cache  pageCache
}

func program() ext.Program {
	a := &App{}
	a.cache.drain = &a.drain
	return ext.Program{
		ID: about.ID, Version: about.Version, Manifest: manifest,
		Drain: func(ctx context.Context, req wire.DrainParams) (wire.DrainResult, error) {
			res, err := a.drain.Handler()(ctx, req)
			if err == nil && req.Action == wire.DrainActionDrain {
				a.cache.cancelFlights()
			}
			return res, err
		},
		Init: func(ctx context.Context, in *ext.Init, _ *ext.Hub) (map[string]any, error) {
			if in == nil {
				return nil, errors.New("空间对话：缺少初始化参数")
			}
			a.mu.Lock()
			a.drain.Enable(slices.Contains(in.Hub.Capabilities, wire.HubCapabilityExtensionDrain))
			a.client = NewClient(in.Hub.URL, in.Hub.Token)
			a.cache.resetForSession(ctx)
			a.mu.Unlock()
			return nil, nil
		},
		UI: map[string]ext.Page{
			"home":  {Render: a.render, Action: a.action},
			"space": {Render: a.render, Action: a.action},
			"new":   {Render: a.render, Action: a.action},
			"edit":  {Render: a.render, Action: a.action},
			chatUI:  {Render: a.chatRender, Action: a.chatAction},
		},
	}
}

func (a *App) current() (*Client, uint64, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.client == nil {
		return nil, 0, errors.New("空间对话：扩展尚未初始化")
	}
	return a.client, a.cache.epoch(), nil
}

func (a *App) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	c, epoch, err := a.current()
	if err != nil {
		return nil, err
	}
	slug := strings.TrimSpace(r.State)
	switch r.Contribution {
	case "new":
		return newView(), nil
	case "edit":
		if !validSpaceSlugParam(slug) {
			// Opened as an entry of its own (an extension's settings list every page): no space is chosen yet.
			return pickerView(ctx, c, &a.cache, epoch, "编辑 SPACE.md", "选择要编辑 SPACE.md 的空间。", "edit")
		}
		snapSeq, snapOK := a.cache.beginTracksReadForEpoch(epoch)
		tracks, err := c.Tracks(ctx)
		if err != nil {
			return nil, err
		}
		if snapOK {
			a.cache.reconcileTracksSnapshotForEpoch(tracks, snapSeq, epoch, slug)
		}
		for _, track := range tracks {
			if isSpace(track) && strings.TrimSpace(track.Slug) == slug {
				if track.Archived {
					return &wire.View{Title: "编辑 SPACE.md", State: slug, NoCache: true, Sections: []wire.Section{{Items: []wire.Component{
						secondary("该空间已归档，请先恢复后再编辑 SPACE.md。"),
						button("open", "返回空间", map[string]string{"slug": clipRunes(slug, wire.StringMost)}),
					}}}}, nil
				}
				return editView(ctx, c, &a.cache, epoch, slug)
			}
		}
		return pickerViewWithTracks(tracks, "编辑 SPACE.md", "这个空间已不存在，选择要编辑 SPACE.md 的空间。", "edit"), nil
	default:
		// home and space draw the same page; the state is the space chosen in its switcher ("" or all: every space).
		return pageView(ctx, c, &a.cache, epoch, envOf(r), slug)
	}
}

// notice answers an action with a hint instead of an error: an action error reaches the app as a failed page.
func notice(text string) (*wire.ActionResult, error) {
	return &wire.ActionResult{Toast: text}, nil
}

const actionIDMost = 128

// actionIDs allocates action IDs that are unique within one rendered View and bounded to
// 1..128 bytes/runes (the View schema and native ExtensionStreamTree action-slot limits).
type actionIDs struct {
	used map[string]struct{}
}

func (a *actionIDs) claim(id string) bool {
	if a.used == nil {
		a.used = make(map[string]struct{})
	}
	if _, exists := a.used[id]; exists {
		return false
	}
	a.used[id] = struct{}{}
	return true
}

// forKey returns "<prefix>:<key>" when it fits within actionIDMost bytes/runes and has not yet
// been used in this view. Otherwise it emits a deterministic bounded disambiguator starting with
// "<prefix>:" or "<prefix>#" so no two controls in a view ever share an action ID.
func (a *actionIDs) forKey(prefix, key string) string {
	key = strings.TrimSpace(key)
	if key != "" {
		cand := prefix + ":" + key
		if len(cand) <= actionIDMost && utf8.RuneCountInString(cand) <= actionIDMost && a.claim(cand) {
			return cand
		}
		if len(cand) <= actionIDMost-12 && utf8.RuneCountInString(cand) <= actionIDMost-12 {
			for i := 2; ; i++ {
				alt := fmt.Sprintf("%s#%d", cand, i)
				if a.claim(alt) {
					return alt
				}
			}
		}
		sum := sha256.Sum256([]byte(key))
		base := fmt.Sprintf("%s#h:%x", prefix, sum[:8])
		if a.claim(base) {
			return base
		}
		for i := 2; ; i++ {
			alt := fmt.Sprintf("%s#%d", base, i)
			if a.claim(alt) {
				return alt
			}
		}
	}
	for i := 1; ; i++ {
		alt := fmt.Sprintf("%s#%d", prefix, i)
		if a.claim(alt) {
			return alt
		}
	}
}

func stripActionDisambiguator(s string) string {
	if base, _, ok := strings.Cut(s, "#"); ok {
		return base
	}
	return s
}

func action(id string, values map[string]string) *wire.Action {
	return &wire.Action{ID: id, Values: values}
}

func button(id, title string, values map[string]string) wire.Component {
	return wire.Component{Type: wire.ComponentButton, Title: title, Action: action(id, values)}
}

func secondary(text string) wire.Component {
	return wire.Component{Type: wire.ComponentText, Text: clipRunes(text, wire.StringMost), Style: "secondary"}
}

// isSpace says whether a track is a domain space this extension draws: not built in, and in the sidebar's spaces group.
func isSpace(t Track) bool { return !t.Builtin && t.Config.Sidebar.Group == "spaces" }

// isActiveSpace is a space that is not archived: the ones the switcher and the pickers offer.
func isActiveSpace(t Track) bool { return isSpace(t) && !t.Archived }

func spaceTitle(t Track) string {
	return clipRunes(cmp.Or(strings.TrimSpace(t.Title), strings.TrimSpace(t.Slug), "未命名空间"), wire.StringMost)
}

// spaceRows appends a row per active space, each with a unique action ID and its slug in values, or an empty state when there is none.
func spaceRows(items []wire.Component, tracks []Track, actionID string, ids *actionIDs) []wire.Component {
	if ids == nil {
		ids = &actionIDs{}
	}
	count := 0
	seen := make(map[string]struct{}, len(tracks))
	for _, t := range tracks {
		slug := strings.TrimSpace(t.Slug)
		if !isActiveSpace(t) || slug == "" {
			continue
		}
		if _, dup := seen[slug]; dup {
			continue
		}
		seen[slug] = struct{}{}
		if len(items) >= wire.ItemsMost {
			break
		}
		items = append(items, wire.Component{
			Type:     wire.ComponentRow,
			Title:    spaceTitle(t),
			Subtitle: clipRunes(strings.TrimSpace(t.Description), wire.StringMost),
			Icon:     "chat",
			Action:   action(ids.forKey(actionID, slug), map[string]string{"slug": clipRunes(slug, wire.StringMost)}),
		})
		count++
	}
	if count == 0 {
		items = append(items, noSpaces())
	}
	return items
}

func noSpaces() wire.Component {
	return wire.Component{Type: wire.ComponentEmpty, Title: "还没有空间", Detail: "为一件长期关心的事建立空间，相关对话和 SPACE.md 会留在这里。"}
}

// pickerView is a page that needs a space but was opened without one: the spaces to choose from.
func pickerView(ctx context.Context, c *Client, cache *pageCache, epoch uint64, title, hint, actionID string) (*wire.View, error) {
	var (
		snapSeq uint64
		snapOK  bool
	)
	if cache != nil {
		snapSeq, snapOK = cache.beginTracksReadForEpoch(epoch)
	}
	tracks, err := c.Tracks(ctx)
	if err != nil {
		return nil, err
	}
	if cache != nil && snapOK {
		cache.reconcileTracksSnapshotForEpoch(tracks, snapSeq, epoch)
	}
	return pickerViewWithTracks(tracks, title, hint, actionID), nil
}

func pickerViewWithTracks(tracks []Track, title, hint, actionID string) *wire.View {
	var ids actionIDs
	ids.claim("new")
	items := spaceRows([]wire.Component{secondary(hint)}, tracks, actionID, &ids)
	if len(items) < wire.ItemsMost {
		items = append(items, button("new", "新建空间", nil))
	}
	return &wire.View{Title: title, NoCache: true, Sections: []wire.Section{{Items: items}}, RefreshAfter: 60}
}

func newView() *wire.View {
	return &wire.View{Title: "新建空间", Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentField, Name: "title", Label: "名称", Kind: wire.FieldKindText, Placeholder: "例如：阅读、旅行、家庭"},
		{Type: wire.ComponentField, Name: "slug", Label: "标识", Kind: wire.FieldKindText, Placeholder: "小写字母、数字和连字符"},
		{Type: wire.ComponentField, Name: "description", Label: "简介", Kind: wire.FieldKindMultiline, Placeholder: "这个空间用来做什么"},
		{Type: wire.ComponentField, Name: "categories", Label: "信息分类（可选）", Kind: wire.FieldKindText, Placeholder: "finance, relationships, emotion, legal_id"},
		{Type: wire.ComponentButton, Title: "创建空间", Action: &wire.Action{ID: "create", Submit: true}},
	}}}}
}

func editView(ctx context.Context, c *Client, cache *pageCache, epoch uint64, slug string) (*wire.View, error) {
	md, err := c.SpaceMD(ctx, slug)
	if err != nil {
		if cache != nil && spaceMDGone(err) {
			cache.invalidateSpaceForEpoch(slug, epoch)
		}
		return nil, err
	}
	clippedSlug := clipRunes(slug, wire.StringMost)
	if md.Provisional {
		items := []wire.Component{
			{Type: wire.ComponentText, Text: "SPACE.md 当前为待确认的临时版本，暂不支持在扩展内直接保存。请在主应用或助手所在电脑确认后再编辑。", Style: "secondary"},
		}
		if preview := clipRunes(strings.TrimSpace(md.Content), 1800); preview != "" {
			items = append(items, wire.Component{Type: wire.ComponentText, Text: preview})
		}
		items = append(items, button("open", "返回空间", map[string]string{"slug": clippedSlug}))
		return &wire.View{Title: "编辑 SPACE.md", State: slug, NoCache: true, Sections: []wire.Section{{Items: items}}}, nil
	}
	if utf8.RuneCountInString(md.Content) > wire.StringMost {
		items := []wire.Component{
			{Type: wire.ComponentText, Text: fmt.Sprintf("SPACE.md 超过 %d 字，暂不支持在页面内直接编辑，避免保存时截断内容。请在助手所在电脑上编辑该文件。", wire.StringMost), Style: "secondary"},
		}
		if preview := clipRunes(strings.TrimSpace(md.Content), 1800); preview != "" {
			items = append(items, wire.Component{Type: wire.ComponentText, Text: preview})
		}
		items = append(items, button("open", "返回空间", map[string]string{"slug": clippedSlug}))
		return &wire.View{Title: "编辑 SPACE.md", State: slug, NoCache: true, Sections: []wire.Section{{Items: items}}}, nil
	}
	saveValues := map[string]string{"slug": clippedSlug, "digest": clipRunes(md.Digest, wire.StringMost)}
	if md.Revision > 0 {
		saveValues["revision"] = strconv.FormatInt(md.Revision, 10)
	}
	return &wire.View{Title: "编辑 SPACE.md", State: slug, NoCache: true, Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentText, Text: "SPACE.md 是这个空间长期保留的说明。Persona 管理的状态块不可在这里修改。", Style: "secondary"},
		{Type: wire.ComponentField, Name: "content", Label: "SPACE.md", Kind: wire.FieldKindMultiline, Value: md.Content},
		{Type: wire.ComponentButton, Title: "保存", Action: &wire.Action{ID: "save", Submit: true, Values: saveValues}},
	}}}}, nil
}

func pushPage(ui, state string) (*wire.ActionResult, error) {
	if len(state) > wire.StateMost {
		return notice("空间标识无效，请刷新后再试")
	}
	return &wire.ActionResult{Push: &wire.Push{UI: ui, State: state}}, nil
}

func resolveActionSpaceSlug(r *ext.UIRequest, explicitSlug string) (target, stateSlug string, drifted bool) {
	explicitSlug = strings.TrimSpace(explicitSlug)
	stateSlug = strings.TrimSpace(r.State)
	if stateSlug == allValue {
		stateSlug = ""
	}
	if explicitSlug != "" && stateSlug != "" && explicitSlug != stateSlug {
		return "", stateSlug, true
	}
	return cmp.Or(explicitSlug, stateSlug), stateSlug, false
}

func (a *App) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	c, epoch, err := a.current()
	if err != nil {
		return nil, err
	}
	switch r.Action {
	case workspaceAction:
		return a.openWorkspace(ctx, c, epoch, r)
	case "home":
		return &wire.ActionResult{Push: &wire.Push{UI: "home"}}, nil
	case "new":
		return &wire.ActionResult{Push: &wire.Push{UI: "new"}}, nil
	case "open":
		explicitSlug := strings.TrimSpace(r.Values["slug"])
		targetSlug, stateSlug, drifted := resolveActionSpaceSlug(r, explicitSlug)
		if drifted {
			return notice(clipRunes(fmt.Sprintf("当前空间状态已变化（按钮指向「%s」，页面在「%s」），未切换页面，请刷新确认后再试", explicitSlug, stateSlug), wire.StringMost))
		}
		if targetSlug != "" && !validSpaceTargetSlug(targetSlug) {
			return notice("空间标识无效，请刷新后再试")
		}
		return pushPage("space", targetSlug)
	case "edit":
		return a.handleEditPush(r, strings.TrimSpace(r.Values["slug"]))
	case "pick", "switch":
		return a.handlePick(ctx, c, epoch, r, strings.TrimSpace(r.Values["space"]))
	case "chat":
		return a.handleChat(r, "")
	case "create":
		title := strings.TrimSpace(r.Values["title"])
		if title == "" || utf8.RuneCountInString(title) > 80 {
			return notice("请输入不超过 80 个字符的空间名称")
		}
		slug := strings.TrimSpace(r.Values["slug"])
		if !validSlug(slug) {
			return notice("标识须以字母开头，只含小写字母、数字和连字符，且不能使用保留名称")
		}
		description := strings.TrimSpace(r.Values["description"])
		if utf8.RuneCountInString(description) > 500 {
			return notice("空间简介不能超过 500 个字符")
		}
		var cats []string
		for _, cat := range strings.Split(r.Values["categories"], ",") {
			if cat = strings.TrimSpace(cat); cat != "" {
				cats = append(cats, cat)
			}
		}
		track, err := c.Create(ctx, title, slug, description, cats)
		if err != nil {
			return nil, err
		}
		createdSlug := cmp.Or(strings.TrimSpace(track.Slug), slug)
		a.cache.invalidateSpaceForEpoch(slug, epoch)
		if createdSlug != slug {
			a.cache.invalidateSpaceForEpoch(createdSlug, epoch)
		}
		if !validSpaceTargetSlug(createdSlug) || len(createdSlug) > wire.StateMost {
			return notice("空间已创建，请返回列表刷新")
		}
		return &wire.ActionResult{Push: &wire.Push{UI: "space", State: createdSlug}, Toast: "空间已创建"}, nil
	case "save":
		explicitSlug := strings.TrimSpace(r.Values["slug"])
		targetSlug, stateSlug, drifted := resolveActionSpaceSlug(r, explicitSlug)
		if drifted {
			return notice(clipRunes(fmt.Sprintf("当前空间状态已变化（按钮指向「%s」，页面在「%s」），未保存修改，请刷新确认后再试", explicitSlug, stateSlug), wire.StringMost))
		}
		if targetSlug == "" {
			return notice("先选择一个空间")
		}
		if !validSpaceSlugParam(targetSlug) {
			return notice("目标空间不存在，请刷新后再试")
		}
		var baseRev int64
		if revRaw := strings.TrimSpace(r.Values["revision"]); revRaw != "" {
			parsed, err := strconv.ParseInt(revRaw, 10, 64)
			if err != nil || parsed <= 0 {
				return notice("SPACE.md 版本信息无效，请刷新后再试")
			}
			baseRev = parsed
		}
		snapSeq, snapOK := a.cache.beginTracksReadForEpoch(epoch)
		tracks, err := c.Tracks(ctx)
		if err != nil {
			return nil, err
		}
		var fences map[string]spaceReadFence
		if snapOK {
			fences = a.cache.reconcileTracksSnapshotForEpoch(tracks, snapSeq, epoch, targetSlug)
		}
		var target *Track
		for i := range tracks {
			if isSpace(tracks[i]) && strings.TrimSpace(tracks[i].Slug) == targetSlug {
				t := tracks[i]
				t.Slug = targetSlug
				target = &t
				break
			}
		}
		if target == nil {
			return notice("目标空间不存在，请刷新后再试")
		}
		if target.Archived {
			return notice("该空间已归档，请先恢复后再编辑 SPACE.md")
		}
		fence := fences[targetSlug]
		saved, err := c.PutSpaceMDWithRevision(ctx, targetSlug, r.Values["content"], r.Values["digest"], baseRev)
		if err != nil {
			if spaceMDGone(err) {
				a.cache.invalidateSpaceForEpoch(targetSlug, epoch)
			} else if spaceMDConflict(err) {
				a.cache.invalidateSpaceMDForEpoch(targetSlug, epoch)
			}
			return nil, err
		}
		if fence.cacheable {
			savedContent := r.Values["content"]
			if saved.Content != "" || saved.Digest != "" {
				savedContent = saved.Content
			}
			a.cache.commitSavedSpaceMDForEpoch(*target, savedContent, clock(), fence.mdGen, epoch)
		} else {
			a.cache.invalidateSpaceMDForEpoch(targetSlug, epoch)
		}
		return &wire.ActionResult{Push: &wire.Push{UI: "space", State: targetSlug}, Toast: "SPACE.md 已保存"}, nil
	case "archive", "unarchive":
		explicitSlug := strings.TrimSpace(r.Values["slug"])
		targetSlug, stateSlug, drifted := resolveActionSpaceSlug(r, explicitSlug)
		if drifted {
			return notice(clipRunes(fmt.Sprintf("当前空间状态已变化（按钮指向「%s」，页面在「%s」），未更改空间状态，请刷新确认后再试", explicitSlug, stateSlug), wire.StringMost))
		}
		if targetSlug == "" {
			return notice("先选择一个空间")
		}
		if !validSpaceTargetSlug(targetSlug) {
			return notice("空间不存在")
		}
		snapSeq, snapOK := a.cache.beginTracksReadForEpoch(epoch)
		tracks, err := c.Tracks(ctx)
		if err != nil {
			return nil, err
		}
		if snapOK {
			a.cache.reconcileTracksSnapshotForEpoch(tracks, snapSeq, epoch, targetSlug)
		}
		archived := r.Action == "archive"
		for _, track := range tracks {
			if isSpace(track) && strings.TrimSpace(track.Slug) == targetSlug {
				track.Slug = targetSlug
				if err := c.Archive(ctx, track, archived); err != nil {
					if spaceAccessDenied(err) {
						a.cache.invalidateSpaceForEpoch(targetSlug, epoch)
					}
					return nil, err
				}
				a.cache.invalidateSpaceForEpoch(targetSlug, epoch)
				// Archiving leaves the space's page for every space; restoring stays on the space, now active again.
				sel, toast := "", "空间已归档"
				if !archived {
					sel, toast = targetSlug, "空间已恢复"
				}
				if archived && r.Contribution == "space" && supportsPanel(r) {
					return &wire.ActionResult{Push: &wire.Push{UI: "home", State: allValue}, Toast: toast}, nil
				}
				v, err := pageView(ctx, c, &a.cache, epoch, envOf(r), sel)
				if err != nil {
					return nil, err
				}
				return &wire.ActionResult{View: v, Toast: toast}, nil
			}
		}
		return notice("空间不存在")
	case "start":
		return a.handleStart(ctx, c, epoch, r, strings.TrimSpace(r.Values["slug"]))
	default:
		// Unique per-control action IDs (required by native UI stream slot lookup and pre-UI-4 clients).
		if sel, ok := strings.CutPrefix(r.Action, pickPrefix); ok {
			actionSel := strings.TrimSpace(stripActionDisambiguator(sel))
			valueSel := strings.TrimSpace(r.Values["space"])
			if actionSel != "" && valueSel != "" && actionSel != valueSel {
				return notice(clipRunes(fmt.Sprintf("当前空间状态已变化（按钮指向「%s」，参数为「%s」），未切换空间，请刷新确认后再试", actionSel, valueSel), wire.StringMost))
			}
			return a.handlePick(ctx, c, epoch, r, cmp.Or(valueSel, actionSel))
		}
		if strings.HasPrefix(r.Action, "pick#") {
			return a.handlePick(ctx, c, epoch, r, strings.TrimSpace(r.Values["space"]))
		}
		if sid, ok := strings.CutPrefix(r.Action, chatPrefix); ok {
			actionSID := strings.TrimSpace(stripActionDisambiguator(sid))
			valueSID := strings.TrimSpace(r.Values["sid"])
			if actionSID != "" && valueSID != "" && actionSID != valueSID {
				return notice("当前对话状态已变化，未打开对话，请刷新确认后再试")
			}
			return a.handleChat(r, actionSID)
		}
		if strings.HasPrefix(r.Action, "chat#") {
			return a.handleChat(r, "")
		}
		if target, ok := strings.CutPrefix(r.Action, editPrefix); ok {
			actionTarget := strings.TrimSpace(stripActionDisambiguator(target))
			valueTarget := strings.TrimSpace(r.Values["slug"])
			if actionTarget != "" && valueTarget != "" && actionTarget != valueTarget {
				return notice(clipRunes(fmt.Sprintf("当前空间状态已变化（按钮指向「%s」，参数为「%s」），未打开编辑页，请刷新确认后再试", actionTarget, valueTarget), wire.StringMost))
			}
			return pushEditTarget(cmp.Or(valueTarget, actionTarget))
		}
		if strings.HasPrefix(r.Action, "edit#") {
			return pushEditTarget(strings.TrimSpace(r.Values["slug"]))
		}
		if explicit, ok := strings.CutPrefix(r.Action, startPrefix); ok {
			actionTarget := strings.TrimSpace(stripActionDisambiguator(explicit))
			valueTarget := strings.TrimSpace(r.Values["slug"])
			if actionTarget != "" && valueTarget != "" && actionTarget != valueTarget {
				return notice(clipRunes(fmt.Sprintf("当前空间状态已变化（按钮指向「%s」，页面在「%s」），未发送消息，请刷新确认后再试", actionTarget, valueTarget), wire.StringMost))
			}
			return a.handleStart(ctx, c, epoch, r, cmp.Or(valueTarget, actionTarget))
		}
		return nil, fmt.Errorf("未知操作 %q", r.Action)
	}
}

func pushEditTarget(targetSlug string) (*wire.ActionResult, error) {
	targetSlug = strings.TrimSpace(targetSlug)
	if targetSlug != "" && !validSpaceTargetSlug(targetSlug) {
		return notice("目标空间不存在，请刷新后再试")
	}
	return pushPage("edit", targetSlug)
}

func (a *App) handleEditPush(r *ext.UIRequest, explicitSlug string) (*wire.ActionResult, error) {
	targetSlug, stateSlug, drifted := resolveActionSpaceSlug(r, explicitSlug)
	if drifted {
		return notice(clipRunes(fmt.Sprintf("当前空间状态已变化（按钮指向「%s」，页面在「%s」），未打开编辑页，请刷新确认后再试", strings.TrimSpace(explicitSlug), stateSlug), wire.StringMost))
	}
	return pushEditTarget(targetSlug)
}

func (a *App) handlePick(ctx context.Context, c *Client, epoch uint64, r *ext.UIRequest, sel string) (*wire.ActionResult, error) {
	if sel == newValue {
		return &wire.ActionResult{Push: &wire.Push{UI: "new"}}, nil
	}
	// The host pins the originating UI in the binding policy. Enter the same
	// detail page after a selection as after creating or editing a space.
	if supportsPanel(r) {
		if validSlug(sel) && (r.Contribution == "home" || r.Contribution == "space" && sel != r.State) {
			return pushPage("space", sel)
		}
		// Leaving the detail page also releases its hosted conversation.
		if r.Contribution == "space" && sel == allValue {
			return pushPage("home", allValue)
		}
	}
	v, err := pageView(ctx, c, &a.cache, epoch, envOf(r), sel)
	if err != nil {
		return nil, err
	}
	return &wire.ActionResult{View: v}, nil
}

func (a *App) handleChat(r *ext.UIRequest, fallbackSID string) (*wire.ActionResult, error) {
	explicitSlug := strings.TrimSpace(r.Values["slug"])
	slug, stateSlug, drifted := resolveActionSpaceSlug(r, explicitSlug)
	if drifted {
		return notice(clipRunes(fmt.Sprintf("当前空间状态已变化（按钮指向「%s」，页面在「%s」），未打开对话，请刷新确认后再试", explicitSlug, stateSlug), wire.StringMost))
	}
	mid := strings.TrimSpace(r.Values["mid"])
	sid := strings.TrimSpace(cmp.Or(r.Values["sid"], fallbackSID))
	if !validTrackLinkPart(mid) || !validSpaceTargetSlug(slug) || !validTrackLinkPart(sid) {
		return notice("该对话暂时无法直接打开，请刷新后重试")
	}
	if r.Platform == wire.PlatformIos {
		// chat.go: the conversation page, which every iOS build draws, rather than a link older builds cannot open.
		return chatPush(chatState{Slug: slug, Session: sid, Machine: mid}), nil
	}
	return &wire.ActionResult{OpenURL: conversationURL(mid, slug, sid)}, nil
}

func (a *App) handleStart(ctx context.Context, c *Client, epoch uint64, r *ext.UIRequest, explicitSlug string) (*wire.ActionResult, error) {
	prompt := strings.TrimSpace(r.Values["prompt"])
	if prompt == "" {
		return notice("先写一条消息")
	}
	// Guard against cross-space drift: if the button explicitly names one space while the page's current
	// state names a different space, refuse rather than silently creating a conversation in the wrong space.
	targetSlug, stateSlug, drifted := resolveActionSpaceSlug(r, explicitSlug)
	if drifted {
		return notice(clipRunes(fmt.Sprintf("当前空间状态已变化（按钮指向「%s」，页面在「%s」），未发送消息，请刷新确认后再试", strings.TrimSpace(explicitSlug), stateSlug), wire.StringMost))
	}
	if targetSlug == "" {
		return notice("先选择一个空间")
	}
	if !validSpaceTargetSlug(targetSlug) {
		return notice("目标空间不存在，请刷新后再试")
	}
	snapSeq, snapOK := a.cache.beginTracksReadForEpoch(epoch)
	tracks, err := c.Tracks(ctx)
	if err != nil {
		return nil, err
	}
	if snapOK {
		a.cache.reconcileTracksSnapshotForEpoch(tracks, snapSeq, epoch, targetSlug)
	}
	var target *Track
	for i := range tracks {
		if strings.TrimSpace(tracks[i].Slug) == targetSlug && isSpace(tracks[i]) {
			t := tracks[i]
			t.Slug = targetSlug
			target = &t
			break
		}
	}
	if target == nil {
		return notice("目标空间不存在，请刷新后再试")
	}
	if target.Archived {
		return notice("该空间已归档，请先恢复后再开始新对话")
	}
	opts := StartOptions{
		Launcher: strings.TrimSpace(r.Values["launcher"]),
		Model:    strings.TrimSpace(r.Values["model"]),
		Effort:   strings.TrimSpace(r.Values["effort"]),
	}
	if _, _, err := c.Start(ctx, targetSlug, prompt, opts); err != nil {
		if spaceAccessDenied(err) {
			a.cache.invalidateSpaceForEpoch(targetSlug, epoch)
		}
		return nil, err
	}
	a.cache.invalidateCountForEpoch(targetSlug, epoch)
	// The refreshed page lists the new conversation; its row opens it. No persona://tracks link here: hubs before
	// the handoff was accepted refuse the whole answer, which would fail a conversation that did start.
	v, err := pageView(ctx, c, &a.cache, epoch, envOf(r), targetSlug)
	if err != nil {
		return nil, err
	}
	toast := clipRunes(fmt.Sprintf("已在「%s」开始对话", clipRunes(spaceTitle(*target), startLabelMost)), wire.StringMost)
	return &wire.ActionResult{View: v, Toast: toast}, nil
}

func clipRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	n := 0
	for i := range s {
		if n == max {
			return s[:i]
		}
		n++
	}
	return s
}

func conversationURL(machine, slug, sid string) string {
	return "persona://tracks/" + url.PathEscape(machine) + "/" + url.PathEscape(slug) + "/" + url.PathEscape(sid)
}

// validTrackLinkPart mirrors the Hub's spaceConversationLink and clients' ExtensionConversationLink segment check
// so the extension never returns an open_url that the Hub rejects with 502 or emits dot-segment path traversal.
func validTrackLinkPart(part string) bool {
	if part == "" || part == "." || part == ".." || len(part) > 256 {
		return false
	}
	for _, r := range part {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_.:-", r)) {
			return false
		}
	}
	return true
}

func isReservedSpaceSlug(slug string) bool {
	switch slug {
	case "main", "health", "assistant", "guest", "spaces", "tracks", allValue, newValue:
		return true
	}
	return false
}

func validSpaceTargetSlug(slug string) bool {
	return validTrackLinkPart(slug) && !isReservedSpaceSlug(slug)
}

func validSpaceSlugParam(slug string) bool {
	return validSpaceTargetSlug(slug) && len(slug) <= 120
}

func validSlug(slug string) bool {
	if len(slug) < 2 || len(slug) > 32 || slug[0] < 'a' || slug[0] > 'z' {
		return false
	}
	for _, c := range slug {
		if c != '-' && (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	switch slug {
	case "main", "health", "assistant", "guest", "spaces", "tracks", "new", allValue:
		return false
	}
	return true
}
