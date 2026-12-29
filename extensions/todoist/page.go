package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	maxViewItems = 250
	// maxQuickLabels bounds the popular label controls on the list page so the
	// view stays well inside the 300-component limit.
	maxQuickLabels = 4
	// labelAllValue is the non-empty sentinel for the "all labels" segmented
	// choice, because the wire omits an empty segmented value. Its trailing
	// space cannot occur in a normalized label, so no real label collides.
	labelAllValue = "__todoist_all_labels__ "
	// labelActionPrefix and detailActionPrefix carry values in action ids for
	// apps before UI version 4, which drop Action.Values.
	labelActionPrefix  = "label:"
	detailActionPrefix = "detail:"
	detailIndexPrefix  = "detail-idx:"
	// minActionValuesUIVersion is the first UI version that sends Action.Values.
	minActionValuesUIVersion = 4
	// minSegmentedUIVersion and minCodeUIVersion are the first UI versions that
	// know the segmented and code components. Older apps get buttons or
	// code-styled text instead.
	minSegmentedUIVersion = 2
	minCodeUIVersion      = 4
	maxActionIDRunes      = 128
	// maxMarkdownBytes and maxMarkdownRunes bound the Markdown checklist export
	// to the view's per-string limit in both bytes and characters.
	maxMarkdownBytes = 2000
	maxMarkdownRunes = 2000
)

type pageState struct {
	View         string     `json:"v,omitempty"`
	Query        string     `json:"q,omitempty"`
	Pages        int        `json:"n,omitempty"`
	TaskID       string     `json:"t,omitempty"`
	Mode         string     `json:"m,omitempty"`
	CreateID     string     `json:"c,omitempty"`
	Create       createArgs `json:"d,omitempty"`
	Label        string     `json:"l,omitempty"`
	ShowMarkdown bool       `json:"x,omitempty"`
}

func (a *app) state(r *ext.UIRequest) (pageState, error) {
	if r == nil {
		return pageState{}, errors.New("missing UI request")
	}
	var st pageState
	if r.State != "" {
		if len(r.State) > wire.StateMost || checkStrictJSONObject([]byte(r.State), wire.StateMost, true, false) != nil {
			return pageState{}, errors.New("invalid page state")
		}
		if err := json.Unmarshal([]byte(r.State), &st); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if st.Pages < 0 || st.Pages > 5 || validText(st.Query, 200, false) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	switch st.Mode {
	case "", "list", "detail", "create", "review":
	default:
		return pageState{}, errors.New("invalid page state")
	}
	switch st.View {
	case "", "today", "overdue", "upcoming", "all", "search":
	default:
		return pageState{}, errors.New("invalid page state")
	}
	if st.TaskID != "" && validID(st.TaskID) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Mode == "detail" && validID(st.TaskID) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.CreateID != "" && !validDraftID(st.CreateID) {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Label != "" {
		clean, ok := normalizeLabelFilter(st.Label)
		if !ok || clean != st.Label {
			return pageState{}, errors.New("invalid page state")
		}
		if !labelSafeForControl(clean, a.currentToken()) {
			st.Label = ""
		}
	}
	return st, nil
}

func encodePageState(st pageState) (string, error) {
	raw := ext.EncodeState(st)
	if raw == "" || len(raw) > wire.StateMost {
		return "", errors.New("page state exceeds limit")
	}
	return raw, nil
}

func (a *app) currentToken() string {
	if c := a.api(); c != nil {
		return c.token
	}
	return ""
}

func isListState(st pageState) bool {
	return st.Mode == "" || st.Mode == "list"
}

func labelActionValue(raw string) (string, bool) {
	if raw == "" || raw == labelAllValue {
		return "", true
	}
	return normalizeLabelFilter(raw)
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	st, err := a.state(r)
	if err != nil {
		return nil, err
	}
	v, err := a.page(ctx, r, st)
	return v, a.scrubFor(nil, err)
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (result *wire.ActionResult, err error) {
	st, err := a.state(r)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(r.Action, detailIndexPrefix) && r.Action != "detail-idx:" {
		if !isListState(st) {
			return nil, errors.New("detail is only available in the list view")
		}
		id, err := a.resolveIndexedTask(ctx, r, st, strings.TrimPrefix(r.Action, detailIndexPrefix))
		if err != nil {
			return nil, a.scrubFor(nil, err)
		}
		st.Mode, st.TaskID = "detail", id
		st.CreateID, st.Create = randomID(), createArgs{}
		st.ShowMarkdown = false
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, a.scrubFor(nil, err)
	}
	if strings.HasPrefix(r.Action, labelActionPrefix) && r.Action != "label" {
		// Apps before UI version 4 drop Action.Values, so label buttons carry
		// their label in the action id.
		if !isListState(st) {
			return nil, errors.New("label filter is only available in the list view")
		}
		clean, ok := normalizeLabelFilter(strings.TrimPrefix(r.Action, labelActionPrefix))
		if !ok || !labelSafeForControl(clean, a.currentToken()) {
			return nil, errors.New("invalid label filter")
		}
		st.Label = clean
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, a.scrubFor(nil, err)
	}
	if strings.HasPrefix(r.Action, detailActionPrefix) && r.Action != "detail" {
		// Apps before UI version 4 drop Action.Values, so rows carry their id
		// in the action id.
		if !isListState(st) {
			return nil, errors.New("detail is only available in the list view")
		}
		id := strings.TrimPrefix(r.Action, detailActionPrefix)
		if err := validID(id); err != nil {
			return nil, err
		}
		st.Mode, st.TaskID = "detail", id
		st.CreateID, st.Create = randomID(), createArgs{}
		st.ShowMarkdown = false
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, a.scrubFor(nil, err)
	}
	switch r.Action {
	case "search":
		if err := validText(r.Values["q"], 200, false); err != nil {
			return nil, errors.New("search query is invalid or too long")
		}
		st.View, st.Query, st.Pages, st.Mode = "search", r.Values["q"], 0, "list"
		st.TaskID, st.Create = "", createArgs{}
		st.Label, st.ShowMarkdown = "", false
	case "view":
		st.View, st.Pages, st.Mode = r.Values["view"], 0, "list"
		st.TaskID, st.Create = "", createArgs{}
		st.Label, st.ShowMarkdown = "", false
	case "more":
		st.Pages = min(st.Pages+1, 5)
		st.Create = createArgs{}
	case "detail":
		if err := validID(r.Values["id"]); err != nil {
			return nil, err
		}
		st.TaskID, st.Mode = r.Values["id"], "detail"
		st.CreateID, st.Create = randomID(), createArgs{}
		st.ShowMarkdown = false
	case "back":
		st.Mode, st.TaskID, st.Create = "list", "", createArgs{}
		st.ShowMarkdown = false
	case "create":
		st.Mode, st.CreateID, st.Create = "create", randomID(), createArgs{}
		st.ShowMarkdown = false
	case "label":
		if !isListState(st) {
			return nil, errors.New("label filter is only available in the list view")
		}
		clean, ok := labelActionValue(r.Values["label"])
		if !ok || (clean != "" && !labelSafeForControl(clean, a.currentToken())) {
			return nil, errors.New("invalid label filter")
		}
		st.Label = clean
	case "clear-label":
		if !isListState(st) {
			return nil, errors.New("label filter is only available in the list view")
		}
		st.Label = ""
	case "markdown":
		if !isListState(st) {
			return nil, errors.New("Markdown export is only available in the list view")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "submit-create":
		priority, err := strconv.Atoi(r.Values["priority"])
		if err != nil {
			return nil, errors.New("invalid priority")
		}
		in := createArgs{Content: r.Values["content"], Description: r.Values["description"], DueDate: r.Values["due_date"], ProjectID: r.Values["project_id"], Priority: priority}
		if raw := strings.TrimSpace(r.Values["labels"]); raw != "" {
			for _, part := range strings.Split(raw, ",") {
				if label := strings.TrimSpace(part); label != "" {
					in.Labels = append(in.Labels, label)
				}
			}
		}
		if err := in.validate(); err != nil {
			return nil, err
		}
		st.Create, st.Mode = in, "review"
		if !validDraftID(st.CreateID) {
			st.CreateID = randomID()
		}
		if len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("task draft exceeds page state limit")
		}
	case "confirm-create":
		if !validDraftID(st.CreateID) {
			return nil, errors.New("the create form expired; reopen it")
		}
		raw, _ := json.Marshal(st.Create)
		result, err := a.doAction(ctx, "ui-create:"+st.CreateID, "todoist_create", raw)
		if err != nil {
			return nil, a.scrubFor(nil, err)
		}
		return &wire.ActionResult{Toast: result["text"].(string), Pop: true}, nil
	case "complete":
		if err := validID(st.TaskID); err != nil {
			return nil, err
		}
		if !validDraftID(st.CreateID) {
			return nil, errors.New("the task view expired; reopen it")
		}
		result, err := a.doAction(ctx, "ui-complete:"+st.CreateID, "todoist_complete", []byte(`{"id":`+strconv.Quote(st.TaskID)+`}`))
		if err != nil {
			return nil, a.scrubFor(nil, err)
		}
		return &wire.ActionResult{Toast: result["text"].(string), Pop: true}, nil
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	return &wire.ActionResult{View: v}, a.scrubFor(nil, err)
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	if r == nil {
		return nil, errors.New("missing UI request")
	}
	t := textsFor(r.Locale)
	c := a.api()
	if c == nil || c.token == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingToken}}}}}, nil
	}
	if c.err != nil {
		return nil, c.err
	}
	if st.Label != "" {
		clean, ok := normalizeLabelFilter(st.Label)
		if !ok || clean != st.Label || !labelSafeForControl(clean, c.token) {
			st.Label = ""
		}
	}
	if st.Mode == "create" {
		st.Create = createArgs{}
		st.ShowMarkdown = false
		return a.createView(ctx, r, st)
	}
	if st.Mode == "review" {
		st.ShowMarkdown = false
		return a.reviewCreateView(ctx, r, st)
	}
	st.Create = createArgs{}
	now, err := timeInZone(r.TZ)
	if err != nil {
		return nil, err
	}
	if st.Mode == "detail" {
		if err := validID(st.TaskID); err != nil {
			return nil, err
		}
		st.ShowMarkdown = false
		if _, err := encodePageState(st); err != nil {
			return nil, err
		}
		item, err := c.task(ctx, st.TaskID)
		a.recordFor(c, err)
		if err != nil {
			return nil, err
		}
		data, err := a.contextRead(ctx)
		if err != nil {
			return nil, err
		}
		return detailViewWithToken(r, st, item, data, now.Location(), c.token), nil
	}
	switch st.View {
	case "today", "overdue", "upcoming", "all", "search":
	default:
		st.View = "today"
	}
	pages := maxTaskPages
	if st.View == "all" {
		pages = st.Pages + 1
	}
	items, incomplete, err := c.tasks(ctx, "", pages)
	a.recordFor(c, err)
	if err != nil {
		return nil, err
	}
	filtered := filterTasks(items, st.View, st.Query, now)
	dedup := make([]task, 0, len(filtered))
	seen := map[string]bool{}
	seenKey := map[string]bool{}
	for _, item := range filtered {
		key := boundedKey("task-", item.ID)
		if seen[item.ID] || seenKey[key] {
			continue
		}
		seen[item.ID] = true
		seenKey[key] = true
		dedup = append(dedup, item)
	}
	// Pagination and truncation are decided from the loaded valid tasks before
	// any label filter, so narrowing the list with a label never looks like
	// truncation and never changes how many tasks were loaded. Every view
	// advances by one 50-task page window through Pages.
	loadedValid := len(dedup)
	remainingLoaded := max(0, loadedValid-(st.Pages+1)*50)
	dedup = dedup[min(st.Pages*50, len(dedup)):]
	showMore := len(dedup) > 50
	if st.View == "all" {
		showMore = (len(dedup) > 50 || incomplete) && st.Pages < 5
	}
	dedup = dedup[:min(len(dedup), 50)]
	pageTasks := dedup
	visible := pageTasks
	if st.Label != "" {
		visible = filterTasksByLabelWithToken(pageTasks, st.Label, c.token)
	}
	if len(visible) == 0 {
		st.ShowMarkdown = false
	}
	moreMounted := false
	if showMore {
		nextSt := st
		nextSt.Pages = min(st.Pages+1, 5)
		nextSt.Create = createArgs{}
		nextEncoded := ext.EncodeState(nextSt)
		moreMounted = nextEncoded != "" && len(nextEncoded) <= wire.StateMost
	}
	stateRaw, err := encodePageState(st)
	if err != nil {
		return nil, err
	}
	data, err := a.contextRead(ctx)
	if err != nil {
		return nil, err
	}
	v := &wire.View{Title: t.today, State: stateRaw, Search: &wire.Search{Placeholder: t.search, Value: st.Query, Action: wire.Action{ID: "search"}}}
	choices := []wire.Choice{{Value: "today", Title: t.today}, {Value: "overdue", Title: t.overdue}, {Value: "upcoming", Title: t.upcoming}, {Value: "all", Title: t.all}}
	if st.View == "search" {
		choices = append(choices, wire.Choice{Value: "search", Title: t.search})
	}
	v.Filter = &wire.Filter{Name: "view", Title: t.tasks, Value: st.View, Choices: choices, Action: wire.Action{ID: "view"}}
	section := wire.Section{Title: fmt.Sprintf(t.tasks, len(visible)), Items: []wire.Component{{
		Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "create", Push: &wire.Push{State: ext.EncodeState(pageState{Mode: "create", CreateID: randomID()}), Title: t.create}},
	}}}
	if incomplete && (st.View != "all" || !moreMounted) {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.incomplete})
	}
	for idx, item := range visible {
		section.Items = append(section.Items, taskRowWithToken(item, data, now.Location(), c.token, r, idx))
	}
	if len(visible) == 0 {
		if st.Label != "" {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noLabelTasks})
		} else if st.View == "all" || !incomplete {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noTasks})
		}
	}
	if moreMounted {
		section.More = &wire.More{Title: textsFor(r.Locale).more, Action: wire.Action{ID: "more"}}
	}
	if remainingLoaded > 0 && section.More == nil {
		section.Footer = clipText(fmt.Sprintf(t.listTruncated, len(pageTasks)), 1800)
	}
	v.Sections = []wire.Section{section}
	if labelSection := listLabelSectionWithToken(r, t, pageTasks, st.Label, len(visible), c.token); labelSection != nil {
		v.Sections = append(v.Sections, *labelSection)
	}
	if exportSection := listMarkdownSection(r, t, st, visible, data, now.Location(), c.token); exportSection != nil {
		v.Sections = append(v.Sections, *exportSection)
	}
	return v, nil
}

// timeNow is the clock used for day boundaries; tests may replace it to keep
// fixtures deterministic across midnight.
var timeNow = time.Now

func timeInZone(zone string) (time.Time, error) {
	if zone == "" {
		zone = "UTC"
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return time.Time{}, errors.New("invalid time zone")
	}
	return timeNow().In(loc), nil
}

func taskTitle(item task) string {
	return taskTitleWithToken(item, "")
}

func taskTitleWithToken(item task, token string) string {
	if title := safeInline(item.Content, token, 2000); title != "" {
		return title
	}
	if id := safeInline(item.ID, token, 2000); id != "" {
		return id
	}
	return "Task"
}

func safeInline(text, token string, limit int) string {
	return clipText(strings.TrimSpace(redactSecrets(cleanInlineText(text), token)), limit)
}

func taskRow(item task, data contextData, loc *time.Location) wire.Component {
	return taskRowWithToken(item, data, loc, "", nil, 0)
}

func shortIDHash(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:4])
}

func taskRowWithToken(item task, data contextData, loc *time.Location, token string, r *ext.UIRequest, rowIndex int) wire.Component {
	parts := []string{}
	if p, ok := data.Projects[item.ProjectID]; ok {
		if name := safeInline(p.Name, token, 2000); name != "" {
			parts = append(parts, name)
		}
	}
	if item.Due != nil {
		if lbl := safeInline(item.Due.label(loc), token, 2000); lbl != "" {
			parts = append(parts, lbl)
		}
		if item.Due.IsRecurring {
			parts = append(parts, "↻")
		}
	}
	if len(item.Labels) > 0 {
		cleanLabels := make([]string, 0, len(item.Labels))
		for _, l := range item.Labels {
			if cl := safeInline(l, token, 2000); cl != "" {
				cleanLabels = append(cleanLabels, cl)
			}
		}
		if len(cleanLabels) > 0 {
			parts = append(parts, strings.Join(cleanLabels, ", "))
		}
	}
	row := wire.Component{
		Type:     wire.ComponentRow,
		Key:      boundedKey("task-", item.ID),
		Title:    taskTitleWithToken(item, token),
		Subtitle: clipText(strings.Join(parts, " · "), 2000),
	}
	if validID(item.ID) == nil {
		row.Action = &wire.Action{ID: "detail", Values: map[string]string{"id": item.ID}}
		if r != nil && r.UIVersion < minActionValuesUIVersion {
			if utf8.RuneCountInString(detailActionPrefix+item.ID) <= maxActionIDRunes {
				row.Action = &wire.Action{ID: detailActionPrefix + item.ID, Values: map[string]string{"id": item.ID}}
			} else {
				row.Action = &wire.Action{ID: fmt.Sprintf("%s%d:%s", detailIndexPrefix, rowIndex, shortIDHash(item.ID)), Values: map[string]string{"id": item.ID}}
			}
		}
	}
	return row
}

// resolveIndexedTask resolves an old-app row action whose task id was too long
// for the 128-rune action id. It re-reads the same bounded list and checks a
// short id hash so a changed list fails closed instead of opening the wrong task.
func (a *app) resolveIndexedTask(ctx context.Context, r *ext.UIRequest, st pageState, spec string) (string, error) {
	idxPart, hash, ok := strings.Cut(spec, ":")
	if !ok || len(hash) != 8 {
		return "", errors.New("invalid row reference")
	}
	idx, err := strconv.Atoi(idxPart)
	if err != nil || idx < 0 || idx >= 50 {
		return "", errors.New("invalid row reference")
	}
	c := a.api()
	if c == nil || c.token == "" {
		return "", errNoToken
	}
	if c.err != nil {
		return "", c.err
	}
	now, err := timeInZone(r.TZ)
	if err != nil {
		return "", err
	}
	view := st.View
	switch view {
	case "today", "overdue", "upcoming", "all", "search":
	default:
		view = "today"
	}
	label := st.Label
	if label != "" {
		clean, ok := normalizeLabelFilter(label)
		if !ok || clean != label || !labelSafeForControl(clean, c.token) {
			label = ""
		}
	}
	pages := maxTaskPages
	if view == "all" {
		pages = st.Pages + 1
	}
	items, _, err := c.tasks(ctx, "", pages)
	a.recordFor(c, err)
	if err != nil {
		return "", err
	}
	filtered := filterTasks(items, view, st.Query, now)
	dedup := make([]task, 0, len(filtered))
	seen := map[string]bool{}
	seenKey := map[string]bool{}
	for _, item := range filtered {
		key := boundedKey("task-", item.ID)
		if seen[item.ID] || seenKey[key] {
			continue
		}
		seen[item.ID] = true
		seenKey[key] = true
		dedup = append(dedup, item)
	}
	dedup = dedup[min(st.Pages*50, len(dedup)):]
	dedup = dedup[:min(len(dedup), 50)]
	visible := dedup
	if label != "" {
		visible = filterTasksByLabelWithToken(dedup, label, c.token)
	}
	if idx >= len(visible) || shortIDHash(visible[idx].ID) != hash {
		return "", errors.New("task list changed; reload the page")
	}
	return visible[idx].ID, nil
}

// listLabelSectionWithToken builds the bounded popular-label filter controls
// from the loaded active tasks. On UI version 2 and newer it uses one
// segmented control when every choice title fits the 12-character limit; older
// apps and long labels get buttons. Secret-bearing labels and redaction
// markers never enter the controls or state.
func listLabelSectionWithToken(r *ext.UIRequest, t *texts, loaded []task, active string, matched int, token string) *wire.Section {
	if active != "" && !labelSafeForControl(active, token) {
		active = ""
	}
	var popular []labelStat
	for _, ls := range popularTaskLabels(loaded, token) {
		popular = append(popular, ls)
		if len(popular) >= maxQuickLabels {
			break
		}
	}
	if len(popular) == 0 && active == "" {
		return nil
	}
	sec := &wire.Section{Title: t.labelFilter}
	if active != "" {
		sec.Items = append(sec.Items, wire.Component{
			Type: wire.ComponentText, Style: wire.TextStyleSecondary,
			Text: clipText(fmt.Sprintf(t.activeLabel, clipText(active, maxLabelRunes), matched), 1800),
		})
	}
	if len(popular) > 0 {
		activeValue := labelAllValue
		if active != "" {
			activeValue = active
		}
		segmented := false
		if r != nil && r.UIVersion >= minSegmentedUIVersion {
			fit := utf8.RuneCountInString(t.allLabels) <= 12
			activeInPopular := false
			for _, ls := range popular {
				if utf8.RuneCountInString(ls.Name) > 12 {
					fit = false
					break
				}
				if active != "" && foldJSONKey(ls.Name) == foldJSONKey(active) {
					activeInPopular = true
				}
			}
			if active != "" && !activeInPopular && utf8.RuneCountInString(active) > 12 {
				fit = false
			}
			if fit {
				choices := []wire.Choice{{Value: labelAllValue, Title: t.allLabels}}
				activeIn := active == ""
				for _, ls := range popular {
					value := ls.Name
					if active != "" && foldJSONKey(ls.Name) == foldJSONKey(active) {
						value = active
						activeIn = true
					}
					choices = append(choices, wire.Choice{Value: value, Title: ls.Name})
				}
				if active != "" && !activeIn {
					if len(choices) >= maxQuickLabels+1 {
						choices = choices[:maxQuickLabels]
					}
					choices = append(choices, wire.Choice{Value: active, Title: active})
				}
				if segmentedChoicesFit(choices) {
					sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentSegmented, Name: "label", Choices: choices, Value: activeValue, Action: &wire.Action{ID: "label"}})
					segmented = true
				}
			}
		}
		if !segmented {
			for _, ls := range popular {
				action := &wire.Action{ID: "label", Values: map[string]string{"label": ls.Name}}
				if r != nil && r.UIVersion < minActionValuesUIVersion {
					action = &wire.Action{ID: labelActionPrefix + ls.Name, Values: map[string]string{"label": ls.Name}}
				}
				sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: clipText(ls.Name, 200), Action: action})
			}
		}
	}
	if active != "" {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: t.clearLabel, Action: &wire.Action{ID: "clear-label"}})
	}
	return sec
}

// segmentedChoicesFit reports whether choices meet the wire's segmented limits:
// two to five choices, each title (or value when untitled) at most 12 runes.
func segmentedChoicesFit(choices []wire.Choice) bool {
	if len(choices) < 2 || len(choices) > maxQuickLabels+1 {
		return false
	}
	for _, ch := range choices {
		title := ch.Title
		if title == "" {
			title = ch.Value
		}
		if title == "" || utf8.RuneCountInString(title) > 12 {
			return false
		}
	}
	return true
}

func markdownViewTitle(t *texts, view string) string {
	switch view {
	case "overdue":
		return t.overdue
	case "upcoming":
		return t.upcoming
	case "all":
		return t.all
	case "search":
		return t.search
	default:
		return t.today
	}
}

type taskMarkdownExport struct {
	Text      string
	Shown     int
	Total     int
	Truncated bool
}

// buildTaskMarkdownExport renders the visible tasks as a Markdown checklist.
// Every field is normalized first (control, BiDi and invisible format
// characters removed, line breaks kept) and then redacted. Whole task lines
// are added only while the export stays within maxMarkdownBytes and
// maxMarkdownRunes, so no task is cut in half.
func buildTaskMarkdownExport(t *texts, st pageState, visible []task, data contextData, loc *time.Location, token string) taskMarkdownExport {
	return buildTaskMarkdownExportWithLimits(t, st, visible, data, loc, token, maxMarkdownRunes, maxMarkdownBytes)
}

func buildTaskMarkdownExportWithLimits(t *texts, st pageState, visible []task, data contextData, loc *time.Location, token string, maxRunes, maxBytes int) taskMarkdownExport {
	if t == nil {
		t = textsFor("en")
	}
	viewTitle := strings.TrimSpace(redactSecrets(cleanInlineText(markdownViewTitle(t, st.View)), token))
	heading := fmt.Sprintf(t.markdownHeading, viewTitle)
	if st.Label != "" {
		if label := strings.TrimSpace(redactSecrets(cleanInlineText(st.Label), token)); label != "" {
			heading = fmt.Sprintf(t.markdownHeadingLabel, viewTitle, label)
		}
	}
	out := heading + "\n\n"
	shown := 0
	total := len(visible)
	for _, item := range visible {
		title := strings.TrimSpace(redactSecrets(cleanInlineText(item.Content), token))
		if title == "" {
			title = strings.TrimSpace(redactSecrets(cleanInlineText(item.ID), token))
		}
		if title == "" {
			title = t.markdownTask
		}
		tag := ""
		if p := taskAppPriority(item); p != 0 {
			tag = fmt.Sprintf("[P%d] ", p)
		}
		var details []string
		if item.Due != nil {
			if due := strings.TrimSpace(redactSecrets(cleanInlineText(item.Due.label(loc)), token)); due != "" {
				if item.Due.IsRecurring {
					details = append(details, fmt.Sprintf(t.markdownDueRecurring, due))
				} else {
					details = append(details, fmt.Sprintf(t.markdownDue, due))
				}
			}
		}
		if p, ok := data.Projects[item.ProjectID]; ok {
			if name := strings.TrimSpace(redactSecrets(cleanInlineText(p.Name), token)); name != "" {
				details = append(details, fmt.Sprintf(t.markdownProject, name))
			}
		}
		if s, ok := data.Sections[item.SectionID]; ok {
			if name := strings.TrimSpace(redactSecrets(cleanInlineText(s.Name), token)); name != "" {
				details = append(details, fmt.Sprintf(t.markdownSection, name))
			}
		}
		var labels []string
		for _, raw := range item.Labels {
			if name := strings.TrimSpace(redactSecrets(cleanInlineText(raw), token)); name != "" {
				labels = append(labels, name)
			}
		}
		if len(labels) > 0 {
			details = append(details, fmt.Sprintf(t.markdownLabels, strings.Join(labels, ", ")))
		}
		line := "- [ ] " + tag + title
		if len(details) > 0 {
			line += " (" + strings.Join(details, "; ") + ")"
		}
		block := line + "\n"
		if len(out)+len(block) > maxBytes || utf8.RuneCountInString(out)+utf8.RuneCountInString(block) > maxRunes {
			break
		}
		out += block
		shown++
	}
	return taskMarkdownExport{Text: strings.TrimRight(out, "\n"), Shown: shown, Total: total, Truncated: shown < total}
}

func markdownComponent(r *ext.UIRequest, text string) wire.Component {
	if r != nil && r.UIVersion >= minCodeUIVersion {
		return wire.Component{Type: wire.ComponentCode, Language: "markdown", Text: text}
	}
	return wire.Component{Type: wire.ComponentText, Text: text, Style: wire.TextStyleCode}
}

func listMarkdownSection(r *ext.UIRequest, t *texts, st pageState, visible []task, data contextData, loc *time.Location, token string) *wire.Section {
	if len(visible) == 0 {
		return nil
	}
	title := t.showMarkdown
	if st.ShowMarkdown {
		title = t.hideMarkdown
	}
	sec := &wire.Section{Title: t.markdownTitle, Items: []wire.Component{
		{Type: wire.ComponentButton, Title: title, Action: &wire.Action{ID: "markdown"}},
	}}
	if !st.ShowMarkdown {
		return sec
	}
	md := buildTaskMarkdownExport(t, st, visible, data, loc, token)
	sec.Items = append(sec.Items, markdownComponent(r, md.Text))
	if md.Truncated {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.markdownTruncated, md.Shown, md.Total), 1800)})
	}
	return sec
}

func detailView(r *ext.UIRequest, st pageState, item task, data contextData, loc *time.Location) *wire.View {
	return detailViewWithToken(r, st, item, data, loc, "")
}

func detailViewWithToken(r *ext.UIRequest, st pageState, item task, data contextData, loc *time.Location, token string) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	st.Create = createArgs{}
	title := taskTitleWithToken(item, token)
	items := []wire.Component{{Type: wire.ComponentText, Text: title}}
	if p, ok := data.Projects[item.ProjectID]; ok {
		if name := safeInline(p.Name, token, 2000); name != "" {
			items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(t.project+": "+name, 2000), Style: wire.TextStyleSecondary})
		}
	}
	if item.Due != nil {
		due := t.due + ": " + safeInline(item.Due.label(loc), token, 2000)
		if item.Due.IsRecurring {
			due += " · " + t.recurring
		}
		items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(due, 2000)})
	}
	if len(item.Labels) > 0 {
		cleanLabels := make([]string, 0, len(item.Labels))
		for _, l := range item.Labels {
			if cl := safeInline(l, token, 2000); cl != "" {
				cleanLabels = append(cleanLabels, cl)
			}
		}
		if len(cleanLabels) > 0 {
			items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(t.labels+": "+strings.Join(cleanLabels, ", "), 2000)})
		}
	}
	linkID := item.ID
	if linkID == "" {
		linkID = st.TaskID
	}
	if validID(linkID) == nil {
		link := "https://app.todoist.com/app/task/" + url.PathEscape(linkID)
		if len(link) <= 2000 && wire.CheckHTTPS(link, "link") == nil {
			items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: link})
		}
	}
	items = append(items,
		wire.Component{Type: wire.ComponentButton, Title: t.complete, Action: &wire.Action{ID: "complete", Confirm: clipText(t.complete+"\n"+title, 1800)}},
		wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	)
	v := &wire.View{Title: title, State: ext.EncodeState(st), Sections: []wire.Section{{Title: t.detail, Items: items}}}
	if item.Description != "" {
		descText := redactSecrets(cleanMultilineText(item.Description), token)
		desc := capComponents(textComponents(descText), maxViewItems-len(items))
		if len(desc) > 0 {
			v.Sections = append(v.Sections, wire.Section{Title: t.description, Items: desc})
		}
	}
	return v
}

func (a *app) reviewCreateView(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	encoded, err := encodePageState(st)
	if err != nil {
		return nil, errors.New("task draft exceeds page state limit")
	}
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	token := a.currentToken()
	data, err := a.contextRead(ctx)
	if err != nil {
		return nil, err
	}
	title := safeInline(st.Create.Content, token, 2000)
	if title == "" {
		title = t.create
	}
	items := []wire.Component{{Type: wire.ComponentText, Text: title}}
	if st.Create.ProjectID != "" {
		name := safeInline(data.Projects[st.Create.ProjectID].Name, token, 2000)
		if name == "" {
			name = safeInline(st.Create.ProjectID, token, 2000)
		}
		if name != "" {
			items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(t.project+": "+name, 2000)})
		}
	}
	if st.Create.DueDate != "" {
		if due := safeInline(st.Create.DueDate, token, 2000); due != "" {
			items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(t.due+": "+due, 2000)})
		}
	}
	if len(st.Create.Labels) > 0 {
		cleanLabels := make([]string, 0, len(st.Create.Labels))
		for _, l := range st.Create.Labels {
			if cl := safeInline(l, token, 2000); cl != "" {
				cleanLabels = append(cleanLabels, cl)
			}
		}
		if len(cleanLabels) > 0 {
			items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(t.labels+": "+strings.Join(cleanLabels, ", "), 2000)})
		}
	}
	if st.Create.Description != "" {
		items = append(items, capComponents(textComponents(redactSecrets(cleanMultilineText(st.Create.Description), token)), maxViewItems-len(items)-1)...)
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.confirm, Action: &wire.Action{ID: "confirm-create", Confirm: clipText(t.create+"\n"+title, 1800)}})
	return &wire.View{Title: t.create, State: encoded, Sections: []wire.Section{{Items: items}}}, nil
}

func (a *app) createView(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	st.Create = createArgs{}
	data, err := a.contextRead(ctx)
	if err != nil {
		return nil, err
	}
	list := make([]project, 0, len(data.Projects))
	for _, p := range data.Projects {
		if validID(p.ID) != nil {
			continue
		}
		list = append(list, p)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Inbox != list[j].Inbox {
			return list[i].Inbox
		}
		ni, nj := strings.ToLower(list[i].Name), strings.ToLower(list[j].Name)
		if ni != nj {
			return ni < nj
		}
		return list[i].ID < list[j].ID
	})
	token := a.currentToken()
	projects := make([]wire.Choice, 0, len(list))
	for _, p := range list {
		name := safeInline(p.Name, token, 80)
		if name == "" {
			name = safeInline(p.ID, token, 80)
		}
		projects = append(projects, wire.Choice{Value: p.ID, Title: name})
	}
	items := []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "content", Label: t.detail},
		{Type: wire.ComponentField, Kind: "text", Name: "description", Label: t.description},
		{Type: wire.ComponentField, Kind: "text", Name: "labels", Label: t.labels, Placeholder: "research, planning"},
		{Type: wire.ComponentField, Kind: "text", Name: "due_date", Label: t.due, Placeholder: "YYYY-MM-DD"},
		{Type: wire.ComponentField, Name: "priority", Kind: "choice", Label: t.priority, Value: "4", Choices: []wire.Choice{{Value: "1", Title: "1"}, {Value: "2", Title: "2"}, {Value: "3", Title: "3"}, {Value: "4", Title: "4"}}},
	}
	if len(projects) > 0 {
		items = append(items, wire.Component{Type: wire.ComponentField, Kind: "choice", Name: "project_id", Label: t.project, Value: projects[0].Value, Choices: projects})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "submit-create", Submit: true}})
	encoded, err := encodePageState(st)
	if err != nil {
		return nil, err
	}
	return &wire.View{Title: t.create, State: encoded, Sections: []wire.Section{{Items: items}}}, nil
}

func capComponents(items []wire.Component, n int) []wire.Component {
	if n <= 0 {
		return nil
	}
	if len(items) <= n {
		return items
	}
	items = items[:n]
	items[n-1].Text = clipText(items[n-1].Text, 1700) + " […]"
	return items
}

func boundedKey(prefix, id string) string {
	key := prefix + id
	if len(key) <= 128 {
		return key
	}
	sum := sha256.Sum256([]byte(id))
	return prefix + hex.EncodeToString(sum[:16])
}

func textComponents(text string) []wire.Component {
	var out []wire.Component
	for _, line := range strings.Split(text, "\n") {
		r := []rune(line)
		for len(r) > 0 {
			n := min(len(r), 2000)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			r = r[n:]
		}
	}
	return out
}

func jsonValues(values map[string]string) []byte {
	out, _ := json.Marshal(values)
	return out
}

func randomID() string {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(bytes[:])
}
