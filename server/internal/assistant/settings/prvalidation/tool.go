package prvalidation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// SettingsHost is the minimal surface persona_settings exposes to prvalidation setters.
type SettingsHost interface {
	PRValidationSettings(ctx context.Context) Settings
	UpdatePRValidationSettings(ctx context.Context, fn func(*Settings) error) error
}

// funcHost adapts read/write closures into a SettingsHost without adding methods to assistant.Service.
type funcHost struct {
	get    func(context.Context) Settings
	update func(context.Context, func(*Settings) error) error
}

// NewFuncHost wraps read/write closures as a SettingsHost.
func NewFuncHost(get func(context.Context) Settings, update func(context.Context, func(*Settings) error) error) SettingsHost {
	return funcHost{get: get, update: update}
}

func (h funcHost) PRValidationSettings(ctx context.Context) Settings { return h.get(ctx) }
func (h funcHost) UpdatePRValidationSettings(ctx context.Context, fn func(*Settings) error) error {
	return h.update(ctx, fn)
}

// ValidateCriterionPR checks a kind "pr" criterion artifact URL and head_oid under s.
// Standard GitHub PRs keep the strict head_oid requirement; URLs matching configured custom
// prefixes are admitted without requiring an observed GitHub head_oid.
func (s Settings) ValidateCriterionPR(a *assistantwire.CriterionArtifact, isGitHubPR bool, observedHead func(url string) string) error {
	isCustomPR := !isGitHubPR && s.MatchesPRURL(a.URL)
	if !isGitHubPR && !isCustomPR {
		if len(s.Prefixes()) > 0 {
			return fmt.Errorf(`artifacts: pull-request URL required: kind "pr" takes a GitHub pull request (https://github.com/<owner>/<repo>/pull/<n>) or a URL matching assistant.pr_url_prefixes; put other merge requests in kind "url"`)
		}
		return fmt.Errorf(`artifacts: pull-request URL required: kind "pr" takes a GitHub pull request (https://github.com/<owner>/<repo>/pull/<n>); put a merge request on another host in kind "url"`)
	}
	if a.HeadOid == "" && observedHead != nil {
		a.HeadOid = observedHead(a.URL)
	}
	if a.HeadOid == "" && !isCustomPR {
		return fmt.Errorf("head_oid required when no PR head has been observed for this URL: pass the 40-character head SHA in \"head_oid\", or put the pull-request link in report \"evidence\" or a kind \"url\" artifact")
	}
	return nil
}

// SetRequireDeliveryPR prepares a persona_settings change for assistant.require_delivery_pr.
func SetRequireDeliveryPR(ctx context.Context, raw json.RawMessage, h SettingsHost) (summary string, cardText func(i18n.Lang) string, apply func(context.Context) (string, error), err error) {
	var onPtr *bool
	if err = json.Unmarshal(raw, &onPtr); err != nil || onPtr == nil {
		return "", nil, nil, errors.New("value must be true or false")
	}
	on := *onPtr
	before := h.PRValidationSettings(ctx).RequireDeliveryPR()
	if on == before {
		return CatalogRequireDeliveryPRKey + " is unchanged", nil, nil, nil
	}
	word := map[bool]string{true: "assistant-settings_tool.on", false: "assistant-settings_tool.off"}
	cardText = func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_require_delivery_pr", i18n.Args{
			"before": i18n.T(l, word[before]),
			"after":  i18n.T(l, word[on]),
		})
	}
	apply = func(ctx context.Context) (string, error) {
		if err := h.UpdatePRValidationSettings(ctx, func(v *Settings) error {
			v.SetRequireDeliveryPR(on)
			return nil
		}); err != nil {
			return "", err
		}
		return fmt.Sprintf("%s is %v from the next review on.", CatalogRequireDeliveryPRKey, on), nil
	}
	return "", cardText, apply, nil
}

// SetPRURLPrefixes prepares a persona_settings change for assistant.pr_url_prefixes.
func SetPRURLPrefixes(ctx context.Context, raw json.RawMessage, h SettingsHost) (summary string, cardText func(i18n.Lang) string, apply func(context.Context) (string, error), err error) {
	var input []string
	if err = json.Unmarshal(raw, &input); err != nil {
		return "", nil, nil, errors.New(`value must be a JSON array of http:// or https:// URL prefixes (or [] to clear)`)
	}
	normalized, err := ValidatePrefixes(input)
	if err != nil {
		return "", nil, nil, err
	}
	before := h.PRValidationSettings(ctx).Prefixes()
	if slices.Equal(before, normalized) {
		return CatalogPRURLPrefixesKey + " is unchanged", nil, nil, nil
	}
	beforeText := FormatPrefixes(before)
	afterText := FormatPrefixes(normalized)
	cardText = func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_pr_url_prefixes", i18n.Args{
			"before": beforeText,
			"after":  afterText,
		})
	}
	apply = func(ctx context.Context) (string, error) {
		if err := h.UpdatePRValidationSettings(ctx, func(v *Settings) error {
			return v.SetPrefixes(normalized)
		}); err != nil {
			return "", err
		}
		return fmt.Sprintf("%s is now %s.", CatalogPRURLPrefixesKey, afterText), nil
	}
	return "", cardText, apply, nil
}
