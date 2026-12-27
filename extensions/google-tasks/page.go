package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	maxPageTasks = 100
	maxPageLists = 50
)

type pageState struct {
	View       string     `json:"v,omitempty"`
	ListID     string     `json:"l,omitempty"`
	ListPage   int        `json:"lp,omitempty"`
	Query      string     `json:"q,omitempty"`
	TaskID     string     `json:"t,omitempty"`
	Mode       string     `json:"m,omitempty"`
	ActionSeed string     `json:"s,omitempty"`
	Draft      createArgs `json:"d,omitempty"`
}

func validPageView(v string) bool {
	switch v {
	case "", "all", "lists", "today", "overdue", "upcoming", "search":
		return true
	default:
		return false
	}
}

func validPageMode(m string) bool {
	switch m {
	case "", "list", "setup-personal", "reauth", "create", "review", "detail", "confirm-delete":
		return true
	default:
		return false
	}
}

func encodeBoundedState(st pageState) string {
	if st.Mode != "review" {
		st.Draft = createArgs{}
	}
	encoded := ext.EncodeState(st)
	if len(encoded) <= wire.StateMost {
		return encoded
	}
	st.Draft = createArgs{}
	encoded = ext.EncodeState(st)
	if len(encoded) <= wire.StateMost {
		return encoded
	}
	st.Query = ""
	encoded = ext.EncodeState(st)
	if len(encoded) <= wire.StateMost {
		return encoded
	}
	return ext.EncodeState(pageState{View: "all"})
}

func pageLang(locale string) string {
	lower := strings.ToLower(strings.TrimSpace(locale))
	switch {
	case lower == "", strings.HasPrefix(lower, "zh"):
		return "zh-Hans"
	case strings.HasPrefix(lower, "ja"):
		return "ja"
	default:
		return "en"
	}
}

func safePageTaskTitle(raw, locale string, limit int) string {
	s := sanitizeSingleLine(raw)
	if s == "" {
		s = untitledLabel(pageLang(locale))
	}
	return clipText(s, limit)
}

func safePageListTitle(raw, locale string, limit int) string {
	s := sanitizeSingleLine(raw)
	if s == "" {
		switch pageLang(locale) {
		case "zh-Hans":
			s = "（未命名清单）"
		case "ja":
			s = "（無題リスト）"
		default:
			s = "(untitled list)"
		}
	}
	return clipText(s, limit)
}

func (a *app) state(r *ext.UIRequest) (pageState, error) {
	if r == nil {
		return pageState{}, errors.New("missing UI request")
	}
	if len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if strings.TrimSpace(r.State) != "" {
		if err := decodeStrictJSONObject(json.RawMessage(r.State), wire.StateMost, &st); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if !validPageView(st.View) || !validPageMode(st.Mode) {
		return pageState{}, errors.New("invalid page state")
	}
	if err := validText(st.Query, 200, false); err != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.TaskID != "" {
		if err := validID(st.TaskID); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if st.ListID != "" {
		if err := validID(st.ListID); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if st.ListPage < 0 {
		return pageState{}, errors.New("invalid page state")
	}
	if st.ActionSeed != "" && !validActionSeed(st.ActionSeed) {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Mode != "review" {
		st.Draft = createArgs{}
	}
	return st, nil
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	if r == nil {
		return nil, errors.New("missing UI request")
	}
	st, err := a.state(r)
	if err != nil {
		st = pageState{}
	}
	return a.page(ctx, r, st)
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	if r == nil {
		return nil, errors.New("missing UI request")
	}
	st, err := a.state(r)
	if err != nil {
		return nil, err
	}
	cli := a.snapshotClient()
	t := textsFor(r.Locale)
	switch r.Action {
	case "refresh":
		a.mu.Lock()
		if a.client == cli {
			a.clearListsCacheLocked()
			a.lastErr = nil
		}
		a.mu.Unlock()
		st.Mode, st.Draft, st.ListPage = "list", createArgs{}, 0
	case "oauth-setup-personal":
		st.Mode, st.Draft = "setup-personal", createArgs{}
	case "oauth-reauth":
		if cli == nil || cli.auth == nil {
			return nil, errNotConfigured
		}
		if _, err := cli.auth.startOAuth(); err != nil {
			return nil, err
		}
		st.Mode, st.Draft = "reauth", createArgs{}
		a.notifyAuthAndPage()
	case "oauth-save-json":
		if cli == nil || cli.auth == nil {
			return nil, errNotConfigured
		}
		creds, err := parseGoogleClientJSON(r.Values["client_json"])
		if err != nil {
			return nil, err
		}
		if err := cli.auth.savePersonalClientJSON(creds); err != nil {
			return nil, err
		}
		a.mu.Lock()
		if a.client == cli {
			a.clearListsCacheLocked()
			a.lastErr = nil
		}
		a.mu.Unlock()
		if !cli.configured() {
			if _, err := cli.auth.startOAuth(); err != nil {
				return nil, err
			}
		}
		a.notifyAuthAndPage()
		v, err := a.page(ctx, r, pageState{View: "all"})
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: t.personalSavedToast, View: v}, nil
	case "oauth-start":
		if cli == nil || cli.auth == nil {
			return nil, errNotConfigured
		}
		if _, err := cli.auth.startOAuth(); err != nil {
			return nil, err
		}
		if cli.configured() {
			st.Mode = "reauth"
		} else {
			st.Mode = ""
		}
		st.Draft = createArgs{}
		a.notifyAuthAndPage()
	case "oauth-finish":
		if cli == nil || cli.auth == nil {
			return nil, errNotConfigured
		}
		callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		if err := cli.auth.exchangeCode(callCtx, r.Values["callback_input"]); err != nil {
			return nil, err
		}
		a.mu.Lock()
		if a.client == cli {
			a.clearListsCacheLocked()
			a.lastErr = nil
		}
		a.mu.Unlock()
		a.clearReminderBackoff()
		probeErr := cli.probeTasksAPI(callCtx)
		a.recordFor(cli, probeErr)
		a.notifyAuthAndPage()
		v, err := a.page(ctx, r, pageState{View: "all"})
		if err != nil {
			return nil, err
		}
		toast := t.connectedToast
		if errors.Is(probeErr, errServiceDisabled) {
			toast = t.connectedNeedEnableToast
		}
		return &wire.ActionResult{Toast: toast, View: v}, nil
	case "oauth-disconnect":
		if cli == nil || cli.auth == nil {
			return nil, errNotConfigured
		}
		if err := cli.auth.disconnect(); err != nil {
			return nil, err
		}
		a.mu.Lock()
		if a.client == cli {
			a.clearListsCacheLocked()
			a.lastErr = nil
		}
		a.mu.Unlock()
		a.notifyAuthAndPage()
		v, err := a.page(ctx, r, pageState{})
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: t.disconnectedToast, View: v}, nil
	case "view":
		viewName := r.Values["view"]
		if !validPageView(viewName) || viewName == "" {
			return nil, errors.New("invalid view")
		}
		st.View, st.Mode, st.TaskID, st.Draft, st.ListPage = viewName, "list", "", createArgs{}, 0
	case "list-page":
		p, err := strconv.Atoi(r.Values["page"])
		if err != nil || p < 0 {
			return nil, errors.New("invalid list page")
		}
		st.View, st.Mode, st.TaskID, st.Draft, st.ListPage = "lists", "list", "", createArgs{}, p
	case "select-list":
		if err := validID(r.Values["id"]); err != nil {
			return nil, err
		}
		st.ListID, st.View, st.Mode, st.Draft = r.Values["id"], "lists", "list", createArgs{}
	case "search":
		q := r.Values["q"]
		if err := validText(q, 200, false); err != nil {
			return nil, errors.New("search query is invalid or too long")
		}
		st.View, st.Query, st.Mode, st.Draft = "search", q, "list", createArgs{}
	case "detail":
		if err := validID(r.Values["id"]); err != nil {
			return nil, err
		}
		if r.Values["list_id"] != "" {
			if err := validID(r.Values["list_id"]); err != nil {
				return nil, err
			}
			st.ListID = r.Values["list_id"]
		}
		st.TaskID, st.Mode, st.ActionSeed, st.Draft = r.Values["id"], "detail", randomID(), createArgs{}
	case "back":
		st.Mode, st.TaskID, st.Draft = "list", "", createArgs{}
	case "create":
		st.Mode, st.ActionSeed, st.Draft = "create", randomID(), createArgs{}
	case "submit-create":
		draft := createArgs{
			Title:      r.Values["title"],
			Notes:      r.Values["notes"],
			Due:        r.Values["due"],
			TaskListID: r.Values["tasklist_id"],
		}
		if _, _, err := draft.validate(a.defaultListID()); err != nil {
			return nil, err
		}
		st.Draft, st.Mode = draft, "review"
		if !validActionSeed(st.ActionSeed) {
			st.ActionSeed = randomID()
		}
		if len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("task draft exceeds page state limit")
		}
	case "confirm-create":
		if !validActionSeed(st.ActionSeed) {
			return nil, errors.New("the create form expired; reopen it")
		}
		if _, _, err := st.Draft.validate(a.defaultListID()); err != nil {
			return nil, err
		}
		raw, _ := json.Marshal(st.Draft)
		res, err := a.doAction(ctx, "ui-create:"+st.ActionSeed, "gtasks_create", raw)
		if err != nil {
			return nil, err
		}
		toast, _ := res["text"].(string)
		return &wire.ActionResult{Toast: toast, Pop: true}, nil
	case "complete", "reopen":
		if err := validID(st.TaskID); err != nil {
			return nil, err
		}
		if !validActionSeed(st.ActionSeed) {
			return nil, errors.New("the task view expired; reopen it")
		}
		done := r.Action == "complete"
		raw, _ := json.Marshal(completeArgs{TaskID: st.TaskID, TaskListID: st.ListID, Completed: &done})
		res, err := a.doAction(ctx, "ui-"+r.Action+":"+st.ActionSeed, "gtasks_complete", raw)
		if err != nil {
			return nil, err
		}
		toast, _ := res["text"].(string)
		return &wire.ActionResult{Toast: toast, Pop: true}, nil
	case "ask-delete":
		if err := validID(st.TaskID); err != nil {
			return nil, err
		}
		st.Mode, st.Draft = "confirm-delete", createArgs{}
	case "confirm-delete":
		if err := validID(st.TaskID); err != nil {
			return nil, err
		}
		if !validActionSeed(st.ActionSeed) {
			return nil, errors.New("the task view expired; reopen it")
		}
		raw, _ := json.Marshal(deleteArgs{TaskID: st.TaskID, TaskListID: st.ListID})
		res, err := a.doAction(ctx, "ui-delete:"+st.ActionSeed, "gtasks_delete", raw)
		if err != nil {
			return nil, err
		}
		toast, _ := res["text"].(string)
		return &wire.ActionResult{Toast: toast, Pop: true}, nil
	default:
		return nil, errors.New("unknown action")
	}
	v, err := a.page(ctx, r, st)
	if err != nil {
		return nil, err
	}
	return &wire.ActionResult{View: v}, nil
}

func credModeBadgeText(cli *client, t uiTexts) string {
	if cli != nil && cli.auth != nil && cli.auth.credentialMode() == credModePersonalJSON {
		return t.credModePersonal
	}
	return ""
}

func (a *app) personalSetupView(t uiTexts, st pageState, canGoBack bool) *wire.View {
	sections := []wire.Section{
		{
			Title: t.personalSetupTitle,
			Items: []wire.Component{
				{Type: wire.ComponentText, Text: t.personalSetupDesc},
				{Type: wire.ComponentLink, Title: t.personalStep1Link, URL: googlePersonalSetupURL},
				{Type: wire.ComponentText, Text: t.personalStep1Desc},
			},
		},
		{
			Items: []wire.Component{
				{Type: wire.ComponentField, Kind: "secret", Name: "client_json", Label: t.personalStep2Label, Placeholder: t.personalStep2Ph},
				{Type: wire.ComponentButton, Title: t.personalSaveBtn, Action: &wire.Action{ID: "oauth-save-json", Submit: true}},
			},
		},
	}
	if canGoBack {
		sections = append(sections, wire.Section{
			Items: []wire.Component{
				{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
			},
		})
	}
	sections = append(sections, wire.Section{
		Items: []wire.Component{{Type: wire.ComponentText, Text: t.dueDateOnlyNote}},
	})
	return &wire.View{Title: t.title, State: encodeBoundedState(st), Sections: sections}
}

func (a *app) oauthConnectView(cli *client, t uiTexts, st pageState, canGoBack bool) *wire.View {
	authURL := ""
	enableURL := googleTasksAPILibraryURL
	redirectURI := defaultRedirectURI
	if cli != nil && cli.auth != nil {
		authURL = cli.auth.pendingAuthURL()
		enableURL = cli.auth.tasksEnableURL(nil)
		redirectURI = cli.auth.redirectURI()
	}
	headerItems := []wire.Component{
		{Type: wire.ComponentText, Text: t.connectDesc},
		{Type: wire.ComponentText, Text: t.enableAPIStepDesc},
		{Type: wire.ComponentLink, Title: t.enableTasksAPILink, URL: enableURL},
		{Type: wire.ComponentRow, Title: "Redirect URI", Subtitle: clipText(sanitizeSingleLine(redirectURI), 300)},
	}
	if badge := credModeBadgeText(cli, t); badge != "" {
		headerItems = append(headerItems, wire.Component{Type: wire.ComponentRow, Title: t.credModeLabel, Subtitle: badge})
	}
	sections := []wire.Section{
		{
			Title: t.connectTitle,
			Items: headerItems,
		},
	}
	if authURL == "" || !strings.HasPrefix(authURL, "https://") {
		items := []wire.Component{
			{Type: wire.ComponentButton, Title: t.genAuthLink, Action: &wire.Action{ID: "oauth-start"}},
			{Type: wire.ComponentButton, Title: t.personalSwitchBtn, Action: &wire.Action{ID: "oauth-setup-personal"}},
		}
		if canGoBack {
			items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
		}
		sections = append(sections, wire.Section{Items: items})
	} else {
		items := []wire.Component{
			{Type: wire.ComponentLink, Title: t.openAuthLink, URL: authURL},
			{Type: wire.ComponentText, Text: t.connectSteps},
			{Type: wire.ComponentField, Kind: "text", Name: "callback_input", Label: t.callbackLabel, Placeholder: t.callbackPlaceholder},
			{Type: wire.ComponentButton, Title: t.finishConnect, Action: &wire.Action{ID: "oauth-finish", Submit: true}},
			{Type: wire.ComponentButton, Title: t.regenAuthLink, Action: &wire.Action{ID: "oauth-start"}},
			{Type: wire.ComponentButton, Title: t.personalSwitchBtn, Action: &wire.Action{ID: "oauth-setup-personal"}},
		}
		if canGoBack {
			items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
		}
		sections = append(sections, wire.Section{Items: items})
	}
	sections = append(sections, wire.Section{
		Items: []wire.Component{{Type: wire.ComponentText, Text: t.dueDateOnlyNote}},
	})
	return &wire.View{Title: t.title, State: encodeBoundedState(st), Sections: sections}
}

func (a *app) errorDiagnosticView(cli *client, t uiTexts, st pageState, err error) *wire.View {
	title := t.errTitleUpstream
	advice := t.errAdviceUpstream
	enableURL := ""

	retryTitle := t.retryRefreshBtn
	switch {
	case errors.Is(err, errServiceDisabled):
		title = t.errTitleServiceDisabled
		advice = t.errAdviceServiceDisabled
		if cli != nil && cli.auth != nil {
			enableURL = cli.auth.tasksEnableURL(err)
		} else {
			enableURL = googleTasksAPILibraryURL
		}
		retryTitle = t.enabledRetryBtn
	case errors.Is(err, errInsufficientScope):
		title = t.errTitleInsufficientScope
		advice = t.errAdviceInsufficientScope
	case errors.Is(err, errAuth):
		title = t.errTitleAuthExpired
		advice = t.errAdviceAuthExpired
	}

	errDetail := ""
	if err != nil {
		errDetail = sanitizeErrorText(err.Error())
	}
	diagItems := []wire.Component{
		{Type: wire.ComponentText, Text: advice},
		{Type: wire.ComponentRow, Title: t.errDetailLabel, Subtitle: clipText(errDetail, 300)},
	}
	if enableURL != "" {
		diagItems = append(diagItems, wire.Component{
			Type:  wire.ComponentLink,
			Title: t.enableTasksAPILink,
			URL:   enableURL,
		})
	}

	actionItems := []wire.Component{
		{Type: wire.ComponentButton, Title: retryTitle, Action: &wire.Action{ID: "refresh"}},
		{Type: wire.ComponentButton, Title: t.reauthBtn, Action: &wire.Action{ID: "oauth-reauth"}},
		{Type: wire.ComponentButton, Title: t.replacePersonalBtn, Action: &wire.Action{ID: "oauth-setup-personal"}},
		{Type: wire.ComponentButton, Title: t.disconnectOnlyBtn, Action: &wire.Action{ID: "oauth-disconnect", Confirm: t.disconnectConfirm}},
	}

	footerItems := []wire.Component{
		{Type: wire.ComponentText, Text: t.dueDateOnlyNote},
	}
	if badge := credModeBadgeText(cli, t); badge != "" {
		footerItems = append(footerItems, wire.Component{
			Type:     wire.ComponentRow,
			Title:    t.credModeLabel,
			Subtitle: badge,
		})
	}

	return &wire.View{
		Title: t.title,
		State: encodeBoundedState(st),
		Sections: []wire.Section{
			{Title: title, Items: diagItems},
			{Items: actionItems},
			{Items: footerItems},
		},
	}
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	cli := a.snapshotClient()
	t := textsFor(r.Locale)
	hasCreds := cli != nil && cli.auth != nil && cli.auth.hasClientCredentials()
	if st.Mode == "setup-personal" {
		return a.personalSetupView(t, st, hasCreds), nil
	}
	if !hasCreds {
		return a.personalSetupView(t, st, false), nil
	}
	if !cli.configured() {
		return a.oauthConnectView(cli, t, st, false), nil
	}
	if st.Mode == "reauth" {
		return a.oauthConnectView(cli, t, st, true), nil
	}

	rawLists, listsMore, err := a.cachedListsWithMoreFor(ctx, cli)
	if err != nil {
		return a.errorDiagnosticView(cli, t, st, err), nil
	}
	validLists := make([]taskList, 0, len(rawLists))
	listNames := make(map[string]string, len(rawLists))
	for _, l := range rawLists {
		if validID(l.ID) != nil {
			continue
		}
		safeTitle := safePageListTitle(l.Title, r.Locale, 120)
		validLists = append(validLists, taskList{ID: l.ID, Title: safeTitle, Updated: l.Updated})
		listNames[l.ID] = safeTitle
	}
	if st.ListID == "" || validID(st.ListID) != nil {
		if len(validLists) > 0 {
			st.ListID = validLists[0].ID
		} else {
			st.ListID = a.defaultListID()
		}
	}

	switch st.Mode {
	case "create":
		return a.createView(t, st, validLists, listsMore), nil
	case "review":
		return a.reviewCreateView(t, st, r.Locale, listNames), nil
	case "detail", "confirm-delete":
		if validID(st.TaskID) != nil {
			st.Mode, st.TaskID = "list", ""
		} else {
			item, err := cli.getTask(ctx, st.ListID, st.TaskID)
			a.recordFor(cli, err)
			if err != nil {
				return a.errorDiagnosticView(cli, t, st, err), nil
			}
			return a.detailView(t, st, r.Locale, item, listNames), nil
		}
	}

	switch st.View {
	case "all", "lists", "today", "overdue", "upcoming", "search":
	default:
		st.View = "all"
	}

	now, err := timeInZone(r.TZ)
	if err != nil {
		now = time.Now().UTC()
	}

	scanLists := validLists
	omittedLists := 0
	if len(scanLists) > maxPageLists {
		omittedLists = len(scanLists) - maxPageLists
		scanLists = scanLists[:maxPageLists]
	}
	scanTruncated := omittedLists > 0 || listsMore

	var allItems []task
	var tasksTruncated bool
	scannedListIDs := make(map[string]bool, len(scanLists))
	for _, l := range scanLists {
		part, more, err := cli.listTasksWithMore(ctx, l.ID, false, 2)
		a.recordFor(cli, err)
		if err != nil {
			return a.errorDiagnosticView(cli, t, st, err), nil
		}
		scannedListIDs[l.ID] = true
		if more {
			tasksTruncated = true
		}
		allItems = append(allItems, part...)
	}

	allCount := len(filterTasks(allItems, "all", "open", "", now))
	todayCount := len(filterTasks(allItems, "today", "open", "", now))
	overdueCount := len(filterTasks(allItems, "overdue", "open", "", now))
	upcomingCount := len(filterTasks(allItems, "upcoming", "open", "", now))

	items := allItems
	selectedListMore := false
	if st.View == "lists" {
		items = nil
		if scannedListIDs[st.ListID] {
			for _, item := range allItems {
				if item.TaskListID == st.ListID {
					items = append(items, item)
				}
			}
		} else if _, known := listNames[st.ListID]; known {
			part, more, err := cli.listTasksWithMore(ctx, st.ListID, false, 2)
			a.recordFor(cli, err)
			if err != nil {
				return a.errorDiagnosticView(cli, t, st, err), nil
			}
			items = part
			selectedListMore = more
		}
	}

	filterView := st.View
	if filterView == "lists" || filterView == "search" {
		filterView = "all"
	}
	query := ""
	if st.View == "search" {
		query = st.Query
	}
	filtered := filterTasks(items, filterView, "open", query, now)
	totalFiltered := len(filtered)
	if len(filtered) > maxPageTasks {
		filtered = filtered[:maxPageTasks]
	}

	countsPartial := scanTruncated || tasksTruncated
	navLabel := func(label string, count int, active bool) string {
		s := label
		if count >= 0 {
			if countsPartial {
				s = fmt.Sprintf("%s (%d+)", label, count)
			} else {
				s = fmt.Sprintf("%s (%d)", label, count)
			}
		}
		if active {
			s = "● " + s
		}
		return s
	}

	navItems := []wire.Component{
		{Type: wire.ComponentButton, Title: navLabel(t.all, allCount, st.View == "all"), Action: &wire.Action{ID: "view", Values: map[string]string{"view": "all"}}},
		{Type: wire.ComponentButton, Title: navLabel(t.today, todayCount, st.View == "today"), Action: &wire.Action{ID: "view", Values: map[string]string{"view": "today"}}},
		{Type: wire.ComponentButton, Title: navLabel(t.overdue, overdueCount, st.View == "overdue"), Action: &wire.Action{ID: "view", Values: map[string]string{"view": "overdue"}}},
		{Type: wire.ComponentButton, Title: navLabel(t.upcoming, upcomingCount, st.View == "upcoming"), Action: &wire.Action{ID: "view", Values: map[string]string{"view": "upcoming"}}},
		{Type: wire.ComponentButton, Title: navLabel(t.lists, -1, st.View == "lists"), Action: &wire.Action{ID: "view", Values: map[string]string{"view": "lists"}}},
		{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "create"}},
	}

	sections := []wire.Section{
		{Items: navItems},
		{Items: []wire.Component{
			{Type: wire.ComponentField, Kind: "text", Name: "q", Label: t.search, Value: clipText(sanitizeSingleLine(st.Query), 200)},
			{Type: wire.ComponentButton, Title: t.search, Action: &wire.Action{ID: "search", Submit: true}},
		}},
	}

	totalListsLabel := strconv.Itoa(len(validLists))
	if listsMore {
		totalListsLabel += "+"
	}

	var noticeItems []wire.Component
	if omittedLists > 0 {
		if listsMore {
			noticeItems = append(noticeItems, wire.Component{
				Type: wire.ComponentText,
				Text: fmt.Sprintf(t.partialListsMoreNoteFmt, len(scanLists), len(validLists), omittedLists),
			})
		} else {
			noticeItems = append(noticeItems, wire.Component{
				Type: wire.ComponentText,
				Text: fmt.Sprintf(t.partialListsNoteFmt, len(scanLists), len(validLists), omittedLists),
			})
		}
		if st.View != "lists" {
			noticeItems = append(noticeItems, wire.Component{
				Type:   wire.ComponentButton,
				Title:  fmt.Sprintf(t.browseAllListsBtnFmt, totalListsLabel),
				Action: &wire.Action{ID: "view", Values: map[string]string{"view": "lists"}},
			})
		}
	} else if listsMore {
		noticeItems = append(noticeItems, wire.Component{
			Type: wire.ComponentText,
			Text: fmt.Sprintf(t.upstreamListsTruncatedFmt, len(validLists)),
		})
	}
	if tasksTruncated || selectedListMore {
		noticeItems = append(noticeItems, wire.Component{
			Type: wire.ComponentText,
			Text: t.partialTasksPagesNote,
		})
	}
	if totalFiltered > maxPageTasks {
		noticeItems = append(noticeItems, wire.Component{
			Type: wire.ComponentText,
			Text: fmt.Sprintf(t.partialTasksShownFmt, maxPageTasks, totalFiltered),
		})
	}
	if len(noticeItems) > 0 {
		sections = append(sections, wire.Section{Items: noticeItems})
	}

	if st.View == "lists" && len(validLists) > 0 {
		totalPages := (len(validLists) + maxPageLists - 1) / maxPageLists
		if st.ListPage >= totalPages {
			st.ListPage = totalPages - 1
		}
		if st.ListPage < 0 {
			st.ListPage = 0
		}
		start := st.ListPage * maxPageLists
		end := min(start+maxPageLists, len(validLists))
		pageLists := validLists[start:end]

		var listBtns []wire.Component
		if totalPages > 1 && st.ListPage > 0 {
			listBtns = append(listBtns, wire.Component{
				Type:   wire.ComponentButton,
				Title:  t.prevListsPage,
				Action: &wire.Action{ID: "list-page", Values: map[string]string{"page": strconv.Itoa(st.ListPage - 1)}},
			})
		}
		for _, l := range pageLists {
			title := l.Title
			if l.ID == st.ListID {
				title = "● " + title
			}
			listBtns = append(listBtns, wire.Component{
				Type:   wire.ComponentButton,
				Title:  clipText(title, 128),
				Action: &wire.Action{ID: "select-list", Values: map[string]string{"id": l.ID}},
			})
		}
		if totalPages > 1 && st.ListPage+1 < totalPages {
			listBtns = append(listBtns, wire.Component{
				Type:   wire.ComponentButton,
				Title:  t.nextListsPage,
				Action: &wire.Action{ID: "list-page", Values: map[string]string{"page": strconv.Itoa(st.ListPage + 1)}},
			})
		}
		sectionTitle := t.lists
		if totalPages > 1 {
			sectionTitle = fmt.Sprintf(t.listsPageTitleFmt, start+1, end, totalListsLabel)
		}
		sections = append(sections, wire.Section{Title: sectionTitle, Items: listBtns})
	}

	var taskItems []wire.Component
	for _, item := range filtered {
		subParts := []string{}
		if name, ok := listNames[item.TaskListID]; ok && name != "" {
			subParts = append(subParts, clipText(name, 120))
		}
		if d := dueDate(item.Due); d != "" {
			subParts = append(subParts, d)
		}
		row := wire.Component{
			Type:     wire.ComponentRow,
			Title:    safePageTaskTitle(item.Title, r.Locale, 160),
			Subtitle: clipText(strings.Join(subParts, " · "), 240),
		}
		if validID(item.ID) == nil && validID(item.TaskListID) == nil {
			row.Action = &wire.Action{
				ID:     "detail",
				Values: map[string]string{"id": item.ID, "list_id": item.TaskListID},
			}
		}
		taskItems = append(taskItems, row)
	}
	if len(taskItems) == 0 {
		taskItems = append(taskItems, wire.Component{Type: wire.ComponentEmpty, Title: t.emptyList})
	}
	sections = append(sections, wire.Section{Items: taskItems})

	footerItems := []wire.Component{
		{Type: wire.ComponentText, Text: t.dueDateOnlyNote},
	}
	if badge := credModeBadgeText(cli, t); badge != "" {
		footerItems = append(footerItems, wire.Component{
			Type:     wire.ComponentRow,
			Title:    t.credModeLabel,
			Subtitle: badge,
		})
	}
	footerItems = append(footerItems,
		wire.Component{Type: wire.ComponentButton, Title: t.personalSwitchBtn, Action: &wire.Action{ID: "oauth-setup-personal"}},
		wire.Component{Type: wire.ComponentButton, Title: t.disconnectBtn, Action: &wire.Action{ID: "oauth-disconnect", Confirm: t.disconnectConfirm}},
	)
	sections = append(sections, wire.Section{Items: footerItems})

	return &wire.View{
		Title:    t.title,
		State:    encodeBoundedState(st),
		Sections: sections,
	}, nil
}

func (a *app) createView(t uiTexts, st pageState, lists []taskList, listsMore bool) *wire.View {
	var choices []wire.Choice
	for _, l := range lists {
		if validID(l.ID) != nil {
			continue
		}
		choices = append(choices, wire.Choice{Value: l.ID, Title: clipText(l.Title, 120)})
	}
	items := []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "title", Label: t.taskTitle},
		{Type: wire.ComponentField, Kind: "text", Name: "notes", Label: t.notes},
		{Type: wire.ComponentField, Kind: "text", Name: "due", Label: t.due, Placeholder: "YYYY-MM-DD"},
	}
	if len(choices) > 0 {
		defVal := st.ListID
		matched := false
		for _, c := range choices {
			if c.Value == defVal {
				matched = true
				break
			}
		}
		if !matched {
			defVal = choices[0].Value
		}
		items = append(items, wire.Component{Type: wire.ComponentField, Kind: "choice", Name: "tasklist_id", Label: t.tasklist, Value: defVal, Choices: choices})
	}
	if listsMore {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: fmt.Sprintf(t.upstreamListsTruncatedFmt, len(choices))})
	}
	items = append(items,
		wire.Component{Type: wire.ComponentText, Text: t.dueDateOnlyNote},
		wire.Component{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "submit-create", Submit: true}},
		wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	)
	return &wire.View{Title: t.create, State: encodeBoundedState(st), Sections: []wire.Section{{Items: items}}}
}

func (a *app) reviewCreateView(t uiTexts, st pageState, locale string, listNames map[string]string) *wire.View {
	listLabel := st.Draft.TaskListID
	if listLabel == "" {
		listLabel = a.defaultListID()
	}
	if name, ok := listNames[listLabel]; ok && name != "" {
		listLabel = name
	}
	items := []wire.Component{
		{Type: wire.ComponentRow, Title: t.taskTitle, Subtitle: safePageTaskTitle(st.Draft.Title, locale, 300)},
		{Type: wire.ComponentRow, Title: t.tasklist, Subtitle: clipText(sanitizeSingleLine(listLabel), 160)},
	}
	if due := sanitizeSingleLine(st.Draft.Due); due != "" {
		items = append(items, wire.Component{Type: wire.ComponentRow, Title: t.due, Subtitle: clipText(due, 40)})
	}
	if notes := sanitizeMultiline(st.Draft.Notes); notes != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(notes, 1000)})
	}
	items = append(items,
		wire.Component{Type: wire.ComponentButton, Title: t.confirm, Action: &wire.Action{ID: "confirm-create"}},
		wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "create"}},
	)
	return &wire.View{Title: t.review, State: encodeBoundedState(st), Sections: []wire.Section{{Items: items}}}
}

func (a *app) detailView(t uiTexts, st pageState, locale string, item task, listNames map[string]string) *wire.View {
	statusText := t.statusOpen
	if item.Status == "completed" {
		statusText = t.statusDone
	}
	listLabel := item.TaskListID
	if name, ok := listNames[item.TaskListID]; ok && name != "" {
		listLabel = name
	}
	safeTitle := safePageTaskTitle(item.Title, locale, 200)
	items := []wire.Component{
		{Type: wire.ComponentRow, Title: safeTitle, Subtitle: clipText(statusText+" · "+sanitizeSingleLine(listLabel), 240)},
	}
	if d := dueDate(item.Due); d != "" {
		items = append(items, wire.Component{Type: wire.ComponentRow, Title: t.due, Subtitle: d})
	}
	if notes := sanitizeMultiline(item.Notes); notes != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(notes, 1800)})
	}
	if item.Status == "completed" {
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.reopen, Action: &wire.Action{ID: "reopen"}})
	} else {
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.complete, Action: &wire.Action{ID: "complete"}})
	}
	if st.Mode == "confirm-delete" {
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.confirmDelete, Action: &wire.Action{ID: "confirm-delete"}})
	} else {
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.del, Action: &wire.Action{ID: "ask-delete"}})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	return &wire.View{Title: clipText(safeTitle, 40), State: encodeBoundedState(st), Sections: []wire.Section{{Items: items}}}
}

func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
