package main

import (
	"context"
	"errors"
	"strconv"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
)

const (
	saveConversationPreferences = "conversation_preferences.save"
	ongoingMainChatField        = "ongoing_main_chat"
)

func (svc *service) conversationPreferencesSection(ctx context.Context, lang string) (wire.Section, bool) {
	store := svc.currentConversationPreferences()
	if store == nil || !svc.allows(healthapi.CapabilityConversationPreferencesWrite) {
		return wire.Section{}, false
	}
	prefs, err := store.loadOrImport(ctx)
	if err != nil {
		return wire.Section{}, false
	}
	return wire.Section{
		Key:   "conversation-settings",
		Title: text(lang, "home.settings"),
		Items: []wire.Component{
			{
				Type:  "row",
				Key:   conversationPreferencesKey,
				Title: text(lang, "conversation_preferences.title"),
				Control: &wire.RowControl{
					Kind: wire.RowControlKindSwitch,
					Name: ongoingMainChatField,
					On:   prefs.OngoingMainChat,
					Action: wire.Action{
						ID:     saveConversationPreferences,
						Values: map[string]string{"revision": strconv.FormatInt(prefs.Revision, 10)},
					},
				},
			},
			{Type: "text", Style: "caption", Text: text(lang, "conversation_preferences.detail")},
		},
	}, true
}

func (svc *service) saveConversationPreferences(ctx context.Context, req *ext.UIRequest) (*wire.ActionResult, error) {
	store := svc.currentConversationPreferences()
	lang := req.Locale
	if store == nil || !svc.allows(healthapi.CapabilityConversationPreferencesWrite) {
		return nil, &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: text(lang, "toast.unavailable")}
	}
	value := req.Values[ongoingMainChatField]
	revision, err := strconv.ParseInt(req.Values["revision"], 10, 64)
	if (value != "true" && value != "false") || err != nil || revision < 0 {
		return nil, &ext.Error{Code: "invalid_params", Message: text(lang, "conversation_preferences.invalid")}
	}
	prefs, err := store.save(ctx, revision, value == "true")
	if errors.Is(err, errConversationPreferencesRevision) {
		return &wire.ActionResult{
			View:  svc.homeView(ctx, req),
			Toast: text(lang, "conversation_preferences.conflict"),
		}, nil
	}
	if err != nil {
		return nil, err
	}
	toast := ""
	if err := syncConversationPreferences(ctx, store.hub, prefs); err != nil {
		toast = text(lang, "conversation_preferences.sync_unavailable")
	}
	svc.invalidateHome()
	return &wire.ActionResult{View: svc.homeView(ctx, req), Toast: toast}, nil
}
