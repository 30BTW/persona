package uiplacementsadapt

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// TemplateSource supplies the built-in Web templates: the released behavior they start from, the leaves each one sets
// on top, and the fold entry that belongs to the background activity setting and never to a template.
type TemplateSource interface {
	ReleasedSource
	WebTemplate(assistantwire.UIPlacementTemplate) []assistantwire.UIPlacementBucket
	LegacyFoldTarget() *assistantwire.UIPlacementTarget
}

// webScopes are the only scopes a template covers.
var webScopes = []assistantwire.UIPlacementScope{"web:regular", "web:compact"}

func isWebScope(scope assistantwire.UIPlacementScope) bool { return slices.Contains(webScopes, scope) }

// editsWeb reports whether a batch changes the Web arrangement. Timeline scenes and the background activity fold are
// settings of their own, so a write to them at a Web scope does not count.
func editsWeb(operations []assistantwire.UIPlacementOp) bool {
	counts := func(target assistantwire.UIPlacementTarget) bool {
		return isWebScope(target.Scope) && !isLegacyBackgroundTarget(&target)
	}
	return slices.ContainsFunc(operations, func(op assistantwire.UIPlacementOp) bool {
		return op.Target != nil && counts(*op.Target) ||
			slices.ContainsFunc(op.Confirmed, func(c assistantwire.UIPlacementConfirmation) bool { return counts(c.Target) })
	})
}

// withWebScopes adds both Web widths to the scopes a write invalidates: choosing or leaving a template changes both.
func withWebScopes(scopes []assistantwire.UIPlacementScope) []assistantwire.UIPlacementScope {
	scopes = slices.Clone(scopes)
	for _, scope := range webScopes {
		if !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	return scopes
}

// shown returns the record as clients see it. While a template is on, the stored Web choices wait as the custom
// arrangement and the template stands in their place. The revision and every other member are the stored ones, so an
// edit decided on this image is an edit of what the person was looking at.
func shown(current Record, recommendation assistantwire.UIPlacementRecommendation) (Record, error) {
	var chosen struct {
		WebTemplate assistantwire.UIPlacementTemplate `json:"web_template"`
	}
	if err := json.Unmarshal(current.Stored, &chosen); err != nil || chosen.WebTemplate == "" {
		return current, err
	}
	var row settingshape.Preserving[storedLayout]
	if err := json.Unmarshal(current.Stored, &row); err != nil {
		return current, err
	}
	return dressed(current, row, recommendation, chosen.WebTemplate)
}

func dressed(current Record, row settingshape.Preserving[storedLayout], recommendation assistantwire.UIPlacementRecommendation, template assistantwire.UIPlacementTemplate) (Record, error) {
	if current.Templates == nil {
		return current, errors.New("UI placements: Web templates unavailable")
	}
	if template != assistantwire.UIPlacementTemplateStandard && template != assistantwire.UIPlacementTemplateCompact {
		return current, errors.New("UI placements: unknown Web template")
	}
	// Templates are decided on the merged composer whatever view the request negotiated.
	recommendation.Baseline = ComposerBaseline(recommendation.Baseline)
	rec, err := readRecommendation(recommendation)
	if err != nil {
		return current, err
	}
	stored := row.Value()
	layout, err := restore(stored.layout(true))
	if err != nil {
		return current, err
	}
	rows := current.Templates.ReleasedForHost(assistantwire.UIPlacementHostWeb)
	for _, scope := range webScopes {
		rows = attachUnmergedComposerStatusForPlan(rows, scope)
	}
	released, err := decodeReleasedCatalog(rows, current.Templates.OrderGroups())
	if err != nil {
		return current, err
	}
	d := decoder{}
	host := read(&d, uiplacements.ParseHost(string(assistantwire.UIPlacementHostWeb)))
	sheet := d.sheet(CanonicalComposerSlots(current.Templates.WebTemplate(template)))
	kept := read(&d, uiplacements.ParseKey(current.Templates.LegacyFoldTarget().ID.String()))
	if d.err != nil {
		return current, d.err
	}
	wire := layoutWire{value: assistantwire.UIPlacementLayout{Owner: stored.Owner.Value()}}
	uiplacements.Dress(layout, rec, uiplacements.NewTemplate(host, released, sheet, kept)).Accept(&wire)
	stored.WebTemplate = ""
	stored.Baseline, stored.Overrides = undeclaredWeb(stored.Baseline), undeclaredWeb(stored.Overrides)
	current.Stored, err = json.Marshal(row.With(stored.mergeComposer(wire.value)))
	return current, err
}

// undeclaredWeb empties the Web choices of a sheet and keeps what a newer build stored next to them (settingshape). A
// binding with such members stays bound to no host, which shows the entry at its released place, as Dress does. The
// template's own values are then merged over these.
func undeclaredWeb(buckets []settingshape.Preserving[storedBucket]) []settingshape.Preserving[storedBucket] {
	next := withoutWeb(buckets)
	for _, bucket := range buckets {
		old := bucket.Value()
		if !isWebScope(old.Scope) {
			continue
		}
		empty := storedBucket{Scope: old.Scope, RegionID: old.RegionID}
		if old.Indent != nil && len(old.Indent.UnknownNames()) != 0 {
			empty.Indent = new(old.Indent.With(assistantwire.UIPlacementIndent{}))
		}
		for _, entry := range old.Entries {
			kept := storedEntry{ID: entry.Value().ID}
			if binding := entry.Value().Binding; binding != nil && len(binding.UnknownNames()) != 0 {
				kept.Binding = new(binding.With(assistantwire.UIPlacementBinding{Hosts: []string{}}))
			}
			if kept.Binding != nil || len(entry.UnknownNames()) != 0 {
				empty.Entries = append(empty.Entries, entry.With(kept))
			}
		}
		if empty.Indent != nil || len(empty.Entries) != 0 || len(bucket.UnknownNames()) != 0 {
			next = append(next, bucket.With(empty))
		}
	}
	return next
}

func withoutWeb(buckets []settingshape.Preserving[storedBucket]) []settingshape.Preserving[storedBucket] {
	return slices.DeleteFunc(slices.Clone(buckets), func(bucket settingshape.Preserving[storedBucket]) bool {
		return isWebScope(bucket.Value().Scope)
	})
}

func onlyWeb(buckets []settingshape.Preserving[storedBucket]) []settingshape.Preserving[storedBucket] {
	return slices.DeleteFunc(slices.Clone(buckets), func(bucket settingshape.Preserving[storedBucket]) bool {
		return !isWebScope(bucket.Value().Scope)
	})
}

// keepTemplate restores the Web choices after a write that did not change the arrangement.
func (row storedLayout) keepTemplate(before storedLayout) storedLayout {
	row.Baseline = append(withoutWeb(row.Baseline), onlyWeb(before.Baseline)...)
	row.Overrides = append(withoutWeb(row.Overrides), onlyWeb(before.Overrides)...)
	row.WebTemplate = before.WebTemplate
	return row
}

// staysOnTemplate settles a write to a Web scope that was decided on the arrangement a template shows. When Web would
// look exactly as it did, the person has not left the template: the template and the stored Web choices go back where
// they were, and only what the write did to other scopes and settings remains. image is the stored row before the write,
// and current is that row as the template shows it.
func staysOnTemplate(current Record, image json.RawMessage, recommendation assistantwire.UIPlacementRecommendation, row settingshape.Preserving[storedLayout], next storedLayout) (storedLayout, bool, error) {
	written := current
	var err error
	if written.Stored, err = json.Marshal(row.With(next)); err != nil {
		return next, false, err
	}
	_, before, err := webView(current, recommendation)
	if err != nil {
		return next, false, err
	}
	_, after, err := webView(written, recommendation)
	if err != nil {
		return next, false, err
	}
	d := decoder{}
	kept := read(&d, uiplacements.ParseKey(current.Templates.LegacyFoldTarget().ID.String()))
	if d.err != nil {
		return next, false, d.err
	}
	var stored settingshape.Preserving[storedLayout]
	if err := json.Unmarshal(image, &stored); err != nil {
		return next, false, err
	}
	// Putting the Web choices back would also undo a write to the fold at a Web scope.
	if before.Matches(after, kept) && reflect.DeepEqual(webFold(row.Value()), webFold(next)) {
		return next.keepTemplate(stored.Value()), true, nil
	}
	// Use the same test as the Custom segment. An automatic baseline can contain many Web
	// entries even when the owner has never customized anything.
	original := current
	original.Stored = image
	_, own, err := webView(original, recommendation)
	if err != nil {
		return next, false, err
	}
	// Recreating the same Custom must not displace a different saved arrangement.
	if own.Matches(after, kept) {
		return next, false, nil
	}
	state, err := templateState(original, stored, recommendation, own, false)
	if err != nil {
		return next, false, err
	}
	if state.HasCustom {
		next.PreviousWebCustom = stored.Value().webCustom()
	}
	return next, false, nil
}

// webFold lists what a row stores for the background activity fold at the Web scopes.
func webFold(row storedLayout) (entries []assistantwire.UIPlacementEntry) {
	for _, bucket := range slices.Concat(bucketValues(row.Baseline), bucketValues(row.Overrides)) {
		for _, entry := range bucket.Entries {
			if isWebScope(bucket.Scope) && bucket.RegionID == legacyBackgroundRegion && entry.ID == legacyBackgroundEntry {
				entries = append(entries, entry)
			}
		}
	}
	return entries
}

// shownReceipt projects a committed row for a receipt the way the next read will show it.
func shownReceipt(current Record, recommendation assistantwire.UIPlacementRecommendation, row settingshape.Preserving[storedLayout]) (assistantwire.UIPlacementLayout, error) {
	if template := row.Value().WebTemplate; template != "" {
		visible, err := dressed(current, row, recommendation, template)
		if err != nil {
			return assistantwire.UIPlacementLayout{}, err
		}
		if err := json.Unmarshal(visible.Stored, &row); err != nil {
			return assistantwire.UIPlacementLayout{}, err
		}
	}
	return row.Value().receipt(current.EntryPresentation, current.ComposerSlots), nil
}

// webView resolves the Web arrangement of a row, on the wire and for comparison.
func webView(current Record, recommendation assistantwire.UIPlacementRecommendation) ([]assistantwire.UIPlacementResolvedBucket, uiplacements.ResolvedView, error) {
	var view uiplacements.ResolvedView
	current.EntryPresentation = true
	row, layout, err := decodeRow(current)
	if err != nil {
		return nil, view, err
	}
	recommendation.Baseline = ComposerBaseline(recommendation.Baseline)
	rec, err := current.recommendation(recommendation)
	if err != nil {
		return nil, view, err
	}
	resolved, err := resolveHost(row.Value(), layout, rec, true, assistantwire.UIPlacementHostWeb, current.Templates)
	if err != nil {
		return nil, view, err
	}
	merged := resolved.buckets
	for _, scope := range webScopes {
		merged = attachUnmergedComposerStatusForPlan(merged, scope)
	}
	view, err = decodeResolvedView(merged)
	return resolved.buckets, view, err
}

// ReadTemplates tells which Web arrangement is in effect. The stored field wins. Without it, choices that show
// exactly what a template shows are that template, so an automatic baseline never counts as a change. With layouts
// set it also returns what each template shows.
func ReadTemplates(current Record, recommendation assistantwire.UIPlacementRecommendation, layouts bool) (*assistantwire.UIPlacementWebTemplate, error) {
	if current.Templates == nil {
		return nil, errors.New("UI placements: Web templates unavailable")
	}
	var row settingshape.Preserving[storedLayout]
	if err := json.Unmarshal(current.Stored, &row); err != nil {
		return nil, err
	}
	// webView resolves the row's own sheets. Only shown or dressed substitutes a template.
	_, ownView, err := webView(current, recommendation)
	if err != nil {
		return nil, err
	}
	return templateState(current, row, recommendation, ownView, layouts)
}

func templateState(current Record, row settingshape.Preserving[storedLayout], recommendation assistantwire.UIPlacementRecommendation, ownView uiplacements.ResolvedView, layouts bool) (*assistantwire.UIPlacementWebTemplate, error) {
	d := decoder{}
	kept := read(&d, uiplacements.ParseKey(current.Templates.LegacyFoldTarget().ID.String()))
	if d.err != nil {
		return nil, d.err
	}
	state := &assistantwire.UIPlacementWebTemplate{}
	state.Mode = assistantwire.UIPlacementTemplateCustom
	state.HasPreviousCustom = row.Value().PreviousWebCustom != nil
	for _, template := range []assistantwire.UIPlacementTemplate{assistantwire.UIPlacementTemplateStandard, assistantwire.UIPlacementTemplateCompact} {
		if !layouts && state.Mode != assistantwire.UIPlacementTemplateCustom {
			break // the choices match one template already, and nobody asked what the other one shows
		}
		worn, err := dressed(current, row, recommendation, template)
		if err != nil {
			return nil, err
		}
		buckets, view, err := webView(worn, recommendation)
		if err != nil {
			return nil, err
		}
		if ownView.Matches(view, kept) {
			state.Mode = template
		}
		if !layouts {
			continue
		}
		if !current.ComposerSlots {
			buckets = legacyResolvedComposerSlots(buckets)
		}
		if template == assistantwire.UIPlacementTemplateStandard {
			state.Standard = buckets
		} else {
			state.Compact = buckets
		}
	}
	state.HasCustom = state.Mode == assistantwire.UIPlacementTemplateCustom
	if chosen := row.Value().WebTemplate; chosen != "" {
		state.Mode = chosen
	}
	return state, nil
}

// templateOperation recognizes the batch-exclusive choices of a Web arrangement.
func templateOperation(request assistantwire.UIPlacementPatch) (assistantwire.UIPlacementOp, bool) {
	if len(request.Operations) != 1 {
		return assistantwire.UIPlacementOp{}, false
	}
	op := request.Operations[0]
	return op, op.Op == assistantwire.UIPlacementOpSwitchTemplate || op.Op == assistantwire.UIPlacementOpSwapCustom
}

// patchTemplate selects or swaps an arrangement under the same revision check.
func patchTemplate(current Record, row settingshape.Preserving[storedLayout], recommendation assistantwire.UIPlacementRecommendation, request assistantwire.UIPlacementPatch, op assistantwire.UIPlacementOp, next assistantwire.UIPlacementRevision) (Record, error) {
	reject := func(code assistantwire.UIPlacementRejectCode, reread bool) (Record, error) {
		return Record{Rejection: &assistantwire.UIPlacementRejection{Code: code, Reread: reread}}, nil
	}
	stored := row.Value()
	switch {
	case request.Owner != stored.Owner.Value():
		return reject(assistantwire.UIPlacementRejectCodeOwnerMismatch, false)
	case request.Owner.Kind != assistantwire.UIPlacementOwnerKindHubPublic, request.PresetID != "":
		return reject(assistantwire.UIPlacementRejectCodeInvalidOperation, false)
	case op.Op == assistantwire.UIPlacementOpSwitchTemplate && !op.Template.Valid(),
		op.Op == assistantwire.UIPlacementOpSwapCustom && (op.Template != "" || op.Target != nil || len(op.Confirmed) > 0):
		return reject(assistantwire.UIPlacementRejectCodeInvalidOperation, false)
	case request.Revision != stored.Revision, op.Revision != stored.Revision:
		return reject(assistantwire.UIPlacementRejectCodeRevisionConflict, true)
	}
	switch {
	case op.Op == assistantwire.UIPlacementOpSwapCustom:
		if stored.PreviousWebCustom == nil {
			return reject(assistantwire.UIPlacementRejectCodeInvalidOperation, false)
		}
		previous := stored.PreviousWebCustom
		stored.PreviousWebCustom = stored.webCustom()
		stored.Baseline = restoreWeb(stored.Baseline, previous.Baseline)
		stored.Overrides = restoreWeb(stored.Overrides, previous.Overrides)
		stored.WebTemplate = ""
	case op.Template == assistantwire.UIPlacementTemplateCustom:
		state, err := ReadTemplates(current, recommendation, false)
		if err != nil {
			return Record{}, err
		}
		if !state.HasCustom {
			return reject(assistantwire.UIPlacementRejectCodeInvalidOperation, false)
		}
		stored.WebTemplate = ""
	default:
		stored.WebTemplate = op.Template
	}
	stored.Revision = next
	stored.ProtectedUndo = nil
	out, row := current, row.With(stored)
	var err error
	if out.Stored, err = json.Marshal(row); err != nil {
		return Record{}, err
	}
	// The fold setting is not part of the arrangement: keep reporting an adopted timeline's value, change nothing.
	if out, err = DerivedTimelineRecord(out, recommendation); err != nil {
		return Record{}, err
	}
	layout, err := shownReceipt(current, recommendation, row)
	if err != nil {
		return Record{}, err
	}
	out.Receipt = &assistantwire.UIPlacementReceipt{Layout: layout}
	projectTimelineMembership(&out.Receipt.Layout, current.IncludeTimeline)
	out.Scopes = slices.Clone(webScopes)
	out.TimelineOnly = !out.TimelineAdopted
	return out, nil
}
