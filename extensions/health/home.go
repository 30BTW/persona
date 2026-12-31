package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
)

type areaPresentation struct {
	titleKey  string
	detailKey string
	icon      string
	color     string
}

func presentation(area healthapi.AreaID) areaPresentation {
	switch area {
	case healthapi.AreaIntake:
		return areaPresentation{"area.intake.title", "area.intake.detail", "droplet", "blue"}
	case healthapi.AreaStrength:
		return areaPresentation{"area.strength.title", "area.strength.detail", "bolt", "orange"}
	case healthapi.AreaActivity:
		return areaPresentation{"area.activity.title", "area.activity.detail", "trend_up", "pink"}
	case healthapi.AreaArchive:
		return areaPresentation{"area.archive.title", "area.archive.detail", "folder", "gray"}
	case healthapi.AreaDevices:
		return areaPresentation{"area.devices.title", "area.devices.detail", "wifi", "green"}
	default:
		return areaPresentation{"home.title", "unavailable.detail", "heart", "pink"}
	}
}

func (svc *service) render(ctx context.Context, req *ext.UIRequest) (*wire.View, error) {
	lang := svc.language(req)
	req = withLanguage(req, lang)
	route, err := healthapi.ParseRoute(req.State)
	if err != nil {
		return svc.unavailableView(lang, true), nil
	}
	if route.Area == healthapi.AreaHome {
		return svc.homeView(ctx, req), nil
	}
	feature, ok := svc.registry.Feature(route.Area)
	if !ok || feature.Page == nil {
		return svc.unavailableView(lang, false), nil
	}
	view, err := feature.Page.Render(ctx, healthapi.PageRequest{UIRequest: req, Access: svc.accessHandle()})
	if err != nil {
		return nil, err
	}
	return prepareAreaView(view, route.Area, req)
}

// prepareAreaView is the single render/open outlet. Check nil before reading
// Title, then apply the default title and all state/cache invariants together.
func prepareAreaView(view *wire.View, area healthapi.AreaID, req *ext.UIRequest) (*wire.View, error) {
	if view == nil {
		return nil, errors.New("health: feature returned a nil view")
	}
	if view.Title == "" {
		view.Title = text(req.Locale, presentation(area).titleKey)
	}
	view, err := finalizeView(view, req.State)
	if err != nil {
		return nil, err
	}
	addWorkspaceButton(view, req)
	return view, nil
}

func (svc *service) action(ctx context.Context, req *ext.UIRequest) (*wire.ActionResult, error) {
	lang := svc.language(req)
	req = withLanguage(req, lang)
	if req.Action == "" {
		view, err := svc.render(ctx, req)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: view}, nil
	}
	if req.Action == "home" {
		return &wire.ActionResult{View: svc.homeView(ctx, req)}, nil
	}
	if req.Action == workspaceAction {
		return openWorkspace(req), nil
	}
	if area, ok := openAction(req.Action); ok {
		feature, registered := svc.registry.Feature(area)
		if !registered || feature.Page == nil {
			return &wire.ActionResult{
				View:  svc.homeView(ctx, req),
				Toast: text(lang, "toast.unavailable"),
			}, nil
		}
		target := *req
		target.State = healthapi.StateForArea(area)
		target.Action = ""
		view, err := feature.Page.Render(ctx, healthapi.PageRequest{UIRequest: &target, Access: svc.accessHandle()})
		if err != nil {
			return nil, err
		}
		view, err = prepareAreaView(view, area, &target)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: view}, nil
	}

	route, err := healthapi.ParseRoute(req.State)
	if err != nil {
		return &wire.ActionResult{View: svc.unavailableView(lang, true)}, nil
	}
	if route.Area == healthapi.AreaHome {
		if req.Action == saveConversationPreferences {
			return svc.saveConversationPreferences(ctx, req)
		}
		if req.Action == "back" {
			return &wire.ActionResult{View: svc.homeView(ctx, req)}, nil
		}
		return &wire.ActionResult{
			View:  svc.homeView(ctx, req),
			Toast: text(lang, "toast.unknown_action"),
		}, nil
	}
	if req.Action == "back" && areaAtRoot(route, req.State) {
		return &wire.ActionResult{View: svc.homeView(ctx, req)}, nil
	}
	feature, ok := svc.registry.Feature(route.Area)
	if !ok || feature.Page == nil {
		return &wire.ActionResult{
			View:  svc.unavailableView(lang, false),
			Toast: text(lang, "toast.unavailable"),
		}, nil
	}
	writeAction := false
	if writer, ok := feature.Page.(healthapi.WritePage); ok {
		if capability, write := writer.WriteCapability(req.Action); write {
			// Devices invalidates at its commit points, including for manual retries.
			writeAction = route.Area != healthapi.AreaDevices
			if !svc.allows(capability) {
				return nil, &ext.Error{
					Code:    wire.ErrorCodePermissionDenied,
					Message: text(lang, "toast.unavailable"),
				}
			}
		}
	}
	result, err := feature.Page.Action(ctx, healthapi.PageRequest{UIRequest: req, Access: svc.accessHandle()})
	if err != nil {
		return nil, err
	}
	if writeAction {
		// The feature returns only after its durable commit/receipt (and any
		// best-effort card projection). Invalidate other projections afterwards.
		svc.invalidateHome()
	}
	if result == nil {
		view, err := svc.render(ctx, req)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: view}, nil
	}
	if result.View != nil {
		result.View, err = finalizeView(result.View, req.State)
		if err != nil {
			return nil, err
		}
		addWorkspaceButton(result.View, req)
	}
	if result.Push != nil && len(result.Push.State) > healthapi.MaxStateBytes {
		return nil, healthapi.ErrInvalidState
	}
	return result, nil
}

// areaAtRoot distinguishes a true area root from an editor, panel or detail
// that keeps the same top-level page. Child back actions belong to the feature.
func areaAtRoot(route healthapi.Route, state string) bool {
	switch route.Area {
	case healthapi.AreaIntake:
		if route.Page != "" && route.Page != "intake" {
			return false
		}
		if strings.TrimSpace(state) == "" {
			return true
		}
		var local struct {
			Edit  bool   `json:"edit"`
			Panel string `json:"panel"`
		}
		if err := json.Unmarshal([]byte(state), &local); err != nil {
			return false
		}
		return !local.Edit && local.Panel == ""
	case healthapi.AreaArchive:
		return route.Page == "" || route.Page == "archive" || route.Page == "archive.overview"
	default:
		return route.Page == "" || route.Page == string(route.Area)
	}
}

func openAction(action string) (healthapi.AreaID, bool) {
	const prefix = "open:"
	if !strings.HasPrefix(action, prefix) {
		return "", false
	}
	area := healthapi.AreaID(strings.TrimPrefix(action, prefix))
	return area, area.Known()
}

func (svc *service) homeView(ctx context.Context, req *ext.UIRequest) *wire.View {
	lang := req.Locale
	statusReq := healthapi.StatusRequest{Locale: lang, Now: svc.clock.Now(), Location: svc.currentLocation(), Access: svc.accessHandle()}
	areas := healthapi.Areas()
	features := make(map[healthapi.AreaID]healthapi.Feature, len(areas))
	probes := make(map[healthapi.AreaID]<-chan homeStatusResult)
	probeCtx, cancel := context.WithTimeout(ctx, homeDeviceBudget)
	defer cancel()
	for _, area := range areas {
		if feature, ok := svc.registry.Feature(area); ok {
			features[area] = feature
			if usesPhone(area) && feature.Status != nil {
				reply := make(chan homeStatusResult, 1)
				probes[area] = reply
				go sendHomeStatus(probeCtx, feature.Status, statusReq, reply)
			}
		}
	}
	settings, showSettings := svc.conversationPreferencesSection(probeCtx, lang)
	rows := make([]wire.Component, 0, len(areas))
	for _, area := range areas {
		look := presentation(area)
		row := wire.Component{
			Type:      "row",
			Key:       string(area),
			Title:     text(lang, look.titleKey),
			Subtitle:  text(lang, look.detailKey),
			Icon:      look.icon,
			IconColor: look.color,
		}
		feature, registered := features[area]
		switch {
		case !registered:
			row.Value = text(lang, "status.not_connected")
		case feature.Status == nil:
			row.Value = text(lang, "status.unavailable")
		default:
			status, err := homeAreaStatus(ctx, probeCtx, probes[area], feature.Status, statusReq)
			switch {
			case usesPhone(area) && errors.Is(err, context.DeadlineExceeded):
				row.Value = text(lang, "area.devices.slow")
				row.Subtitle = text(lang, "area.devices.slow_detail")
				if area == healthapi.AreaActivity {
					row.Subtitle = text(lang, "area.activity.slow_detail")
				}
			case err != nil:
				row.Value = text(lang, "status.unavailable")
			default:
				if status.Detail != "" {
					row.Subtitle = status.Detail
				}
				if status.Value != "" {
					row.Value = status.Value
				} else if !status.Ready && (!usesPhone(area) || status.Detail == "") {
					row.Value = text(lang, "status.unavailable")
				}
			}
		}
		if registered && feature.Page != nil {
			state := healthapi.StateForArea(area)
			row.Action = &wire.Action{
				ID:   "open:" + string(area),
				Push: &wire.Push{State: state, Title: row.Title},
			}
		}
		rows = append(rows, row)
	}
	view := &wire.View{
		Title:   text(lang, "home.title"),
		State:   "",
		NoCache: true,
		Sections: []wire.Section{
			{
				Key:   "today",
				Title: text(lang, "home.today"),
				Items: []wire.Component{{Type: "text", Text: text(lang, "home.intro"), Style: "secondary"}},
			},
			{Key: "areas", Title: text(lang, "home.areas"), Items: rows},
			{
				Key:   "privacy",
				Title: text(lang, "home.privacy"),
				Items: []wire.Component{{Type: "text", Text: text(lang, "home.privacy_body"), Style: "caption"}},
			},
		},
	}
	if showSettings {
		view.Sections = append(view.Sections, settings)
	}
	addWorkspaceButton(view, req)
	return view
}

const homeDeviceBudget = 2 * time.Second

type homeStatusResult struct {
	status healthapi.Status
	err    error
}

func usesPhone(area healthapi.AreaID) bool {
	return area == healthapi.AreaActivity || area == healthapi.AreaDevices
}

func homeAreaStatus(ctx, probeCtx context.Context, reply <-chan homeStatusResult, provider healthapi.StatusProvider, req healthapi.StatusRequest) (healthapi.Status, error) {
	if reply == nil {
		return provider.HealthStatus(ctx, req)
	}
	// Prefer an already-completed check if a local area took longer than the
	// shared phone deadline.
	select {
	case result := <-reply:
		return result.status, result.err
	default:
	}
	select {
	case result := <-reply:
		return result.status, result.err
	case <-probeCtx.Done():
		return healthapi.Status{}, probeCtx.Err()
	}
}

func sendHomeStatus(ctx context.Context, provider healthapi.StatusProvider, req healthapi.StatusRequest, reply chan<- homeStatusResult) {
	// A relay can still be cancelling its call after the deadline. The
	// buffered reply lets cleanup finish independently of the page.
	status, err := provider.HealthStatus(ctx, req)
	reply <- homeStatusResult{status: status, err: err}
}

func (svc *service) unavailableView(lang string, invalidState bool) *wire.View {
	detailKey := "unavailable.detail"
	if invalidState {
		detailKey = "unavailable.invalid"
	}
	return &wire.View{
		Title:   text(lang, "unavailable.title"),
		State:   "",
		NoCache: true,
		Sections: []wire.Section{{
			Key: "unavailable",
			Items: []wire.Component{
				{Type: "text", Text: text(lang, detailKey), Style: "secondary"},
				{Type: "button", Title: text(lang, "unavailable.home"), Action: &wire.Action{ID: "home"}},
			},
		}},
	}
}

func withLanguage(req *ext.UIRequest, lang string) *ext.UIRequest {
	if req == nil {
		return &ext.UIRequest{UIParams: wire.UIParams{Locale: lang}}
	}
	clone := *req
	clone.Locale = lang
	return &clone
}

func finalizeView(view *wire.View, preserveState string) (*wire.View, error) {
	if view == nil {
		return nil, errors.New("health: feature returned a nil view")
	}
	if view.State == "" && preserveState != "" {
		view.State = preserveState
	}
	if len(view.State) > healthapi.MaxStateBytes {
		return nil, healthapi.ErrInvalidState
	}
	// Every Health page can contain sensitive records. Never let a client cache it.
	view.NoCache = true
	return view, nil
}
