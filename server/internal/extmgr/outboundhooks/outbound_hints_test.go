package outboundhooks

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"runtime"
	"slices"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/outboundhookwire"
)

// hintItems builds one message-surface outbound item with the given bindings.
func hintItems(id string, hints ...wire.OutboundAnnotationHint) []wire.OutboundItem {
	return []wire.OutboundItem{{
		ID:              id,
		Surfaces:        []string{string(outboundhookwire.SurfaceMessage)},
		AnnotationHints: hints,
	}}
}

// TestOutboundProviderPrepareBindsDeclaredHint is the message-surface sample:
// the neutral hint comes from the provider's own manifest snapshot, so the
// binding survives a public-id rename and never trusts the prepare response.
func TestOutboundProviderPrepareBindsDeclaredHint(t *testing.T) {
	caller := &scriptedOutboundCaller{prepare: json.RawMessage(`{
		"annotations":[{"code":"style.group_review","severity":"soft","message":"x"}]}`)}
	items := hintItems("renamed-style-public-id", wire.OutboundAnnotationHint{
		Code: "style.group_review", Hint: string(outboundhookwire.AnnotationHintMissingDecisionAsk),
	})
	p := &outboundProvider{id: "renamed-style-public-id", caller: caller, items: items}

	res, err := p.Prepare(context.Background(), sampleOutboundHookRequest())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Annotations) != 1 {
		t.Fatalf("annotations = %+v", res.Annotations)
	}
	if got := res.Annotations[0].Hint; got != outboundhookwire.AnnotationHintMissingDecisionAsk {
		t.Fatalf("Hint = %q, want %q", got, outboundhookwire.AnnotationHintMissingDecisionAsk)
	}
}

// TestOutboundProviderPrepareHintsDoNotCrossProviders proves the same code in
// two independently installed providers resolves against each provider's own
// manifest snapshot: provider A's declaration must not leak into provider B.
func TestOutboundProviderPrepareHintsDoNotCrossProviders(t *testing.T) {
	code := "shared.annotation_code"
	a := &outboundProvider{
		id:     "provider-a",
		caller: &scriptedOutboundCaller{prepare: json.RawMessage(`{"annotations":[{"code":"shared.annotation_code","severity":"soft","message":"a"}]}`)},
		items: hintItems("provider-a", wire.OutboundAnnotationHint{
			Code: code, Hint: string(outboundhookwire.AnnotationHintMissingDecisionAsk),
		}),
	}
	b := &outboundProvider{
		id:     "provider-b",
		caller: &scriptedOutboundCaller{prepare: json.RawMessage(`{"annotations":[{"code":"shared.annotation_code","severity":"soft","message":"b"}]}`)},
		items: hintItems("provider-b", wire.OutboundAnnotationHint{
			Code: code, Hint: string(outboundhookwire.AnnotationHintDialectResidual),
		}),
	}
	for _, tc := range []struct {
		p    *outboundProvider
		want outboundhookwire.AnnotationHint
	}{{a, outboundhookwire.AnnotationHintMissingDecisionAsk}, {b, outboundhookwire.AnnotationHintDialectResidual}} {
		res, err := tc.p.Prepare(context.Background(), sampleOutboundHookRequest())
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Annotations[0].Hint; got != tc.want {
			t.Fatalf("provider %s hint = %q, want %q", tc.p.id, got, tc.want)
		}
	}
}

// TestOutboundProviderPrepareDoesNotBindAcrossSurfaces proves a document-only
// declaration does not attach to a message request and vice versa.
func TestOutboundProviderPrepareDoesNotBindAcrossSurfaces(t *testing.T) {
	caller := &scriptedOutboundCaller{prepare: json.RawMessage(`{
		"annotations":[{"code":"brief.referenced_doc_stale","severity":"info","message":"x"}]}`)}
	items := []wire.OutboundItem{{
		ID:       "brief",
		Surfaces: []string{string(outboundhookwire.SurfaceDocument)},
		AnnotationHints: []wire.OutboundAnnotationHint{{
			Code: "brief.referenced_doc_stale", Hint: string(outboundhookwire.AnnotationHintReferencedDocStale),
		}},
	}}
	p := &outboundProvider{id: "brief", caller: caller, items: items}
	res, err := p.Prepare(context.Background(), sampleOutboundHookRequest())
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Annotations[0].Hint; got != "" {
		t.Fatalf("document declaration must not bind on a message request, got %q", got)
	}

	docReq := sampleOutboundHookRequest()
	docReq.Surface = outboundhookwire.SurfaceDocument
	docReq.AnnotationsIn = nil
	res, err = p.Prepare(context.Background(), docReq)
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Annotations[0].Hint; got != outboundhookwire.AnnotationHintReferencedDocStale {
		t.Fatalf("document request hint = %q, want referenced_doc_stale", got)
	}
}

// TestOutboundProviderDualSurfaceItemScopesHintsByCategory covers an item that
// declares both surfaces: a message hint must not bind on a document request
// and the document hint must not bind on a message request.
func TestOutboundProviderDualSurfaceItemScopesHintsByCategory(t *testing.T) {
	items := []wire.OutboundItem{{
		ID:       "dual",
		Surfaces: []string{string(outboundhookwire.SurfaceMessage), string(outboundhookwire.SurfaceDocument)},
		AnnotationHints: []wire.OutboundAnnotationHint{
			{Code: "msg.code", Hint: string(outboundhookwire.AnnotationHintMissingDecisionAsk)},
			{Code: "doc.code", Hint: string(outboundhookwire.AnnotationHintReferencedDocStale)},
		},
	}}
	caller := &scriptedOutboundCaller{prepare: json.RawMessage(`{
		"annotations":[
			{"code":"msg.code","severity":"soft","message":"m"},
			{"code":"doc.code","severity":"info","message":"d"}]}`)}
	p := &outboundProvider{id: "dual", caller: caller, items: items}

	msgReq := sampleOutboundHookRequest()
	msgRes, err := p.Prepare(context.Background(), msgReq)
	if err != nil {
		t.Fatal(err)
	}
	if msgRes.Annotations[0].Hint != outboundhookwire.AnnotationHintMissingDecisionAsk {
		t.Fatalf("message code hint = %q, want missing_decision_ask", msgRes.Annotations[0].Hint)
	}
	if msgRes.Annotations[1].Hint != "" {
		t.Fatalf("document hint must not bind on a message request, got %q", msgRes.Annotations[1].Hint)
	}

	docReq := sampleOutboundHookRequest()
	docReq.Surface = outboundhookwire.SurfaceDocument
	docRes, err := p.Prepare(context.Background(), docReq)
	if err != nil {
		t.Fatal(err)
	}
	if docRes.Annotations[0].Hint != "" {
		t.Fatalf("message hint must not bind on a document request, got %q", docRes.Annotations[0].Hint)
	}
	if docRes.Annotations[1].Hint != outboundhookwire.AnnotationHintReferencedDocStale {
		t.Fatalf("document code hint = %q, want referenced_doc_stale", docRes.Annotations[1].Hint)
	}
}

// TestOutboundProviderPrepareUnknownCodeHasNoHint: a code the manifest omits
// still returns with an empty hint rather than an error.
func TestOutboundProviderPrepareUnknownCodeHasNoHint(t *testing.T) {
	caller := &scriptedOutboundCaller{prepare: json.RawMessage(`{
		"annotations":[{"code":"style.future_code","severity":"soft","message":"x"}]}`)}
	p := &outboundProvider{id: "style", caller: caller, items: hintItems("style")}
	res, err := p.Prepare(context.Background(), sampleOutboundHookRequest())
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Annotations[0].Hint; got != "" {
		t.Fatalf("undeclared code hint = %q, want empty", got)
	}
}

// TestOutboundHintsFromManifests loads the two real manifests and pins the
// declarations that replace the deleted composition-root hint registry. The
// bundled server manifests and the market-package source manifests must carry
// the same bindings.
func TestOutboundHintsFromManifests(t *testing.T) {
	cases := []struct {
		id       string
		server   string
		market   string
		surfaces []string
		hints    map[string]string
	}{
		{
			id:       "outbound-style",
			server:   "../../../extensions/outbound-style/manifest.json",
			market:   "../../../../extensions/outbound-style/persona-extension.json",
			surfaces: []string{"message"},
			hints: map[string]string{
				"style.group_review":     string(outboundhookwire.AnnotationHintMissingDecisionAsk),
				"style.dialect_residual": string(outboundhookwire.AnnotationHintDialectResidual),
			},
		},
		{
			id:       "proposal-brief",
			server:   "../../../extensions/proposal-brief/manifest.json",
			market:   "../../../../extensions/proposal-brief/persona-extension.json",
			surfaces: []string{"document"},
			hints: map[string]string{
				"brief.referenced_doc_stale": string(outboundhookwire.AnnotationHintReferencedDocStale),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			serverRaw, err := os.ReadFile(tc.server)
			if err != nil {
				t.Fatalf("read bundled manifest: %v", err)
			}
			m, err := extension.Parse(serverRaw)
			if err != nil {
				t.Fatalf("bundled manifest must validate: %v", err)
			}
			items := (&extension.Extension{Manifest: m}).OutboundItems()
			if len(items) != 1 {
				t.Fatalf("want one outbound item, got %d", len(items))
			}
			item := items[0]
			if item.ID != tc.id || !slices.Equal(item.Surfaces, tc.surfaces) {
				t.Fatalf("item = %+v, want id %s surfaces %v", item, tc.id, tc.surfaces)
			}
			if len(item.AnnotationHints) != len(tc.hints) {
				t.Fatalf("hints = %+v, want %v", item.AnnotationHints, tc.hints)
			}
			for _, declared := range item.AnnotationHints {
				if want, ok := tc.hints[declared.Code]; !ok || declared.Hint != want {
					t.Fatalf("declaration %+v does not match %v", declared, tc.hints)
				}
			}

			// The market source manifest derives the packaged one; compare the
			// outbound declaration so the two copies cannot drift.
			marketRaw, err := os.ReadFile(tc.market)
			if err != nil {
				t.Fatalf("read market manifest: %v", err)
			}
			mm, err := extension.Parse(marketRaw)
			if err != nil {
				t.Fatalf("market manifest must validate: %v", err)
			}
			marketItems := (&extension.Extension{Manifest: mm}).OutboundItems()
			if !reflect.DeepEqual(marketItems, items) {
				t.Fatalf("market and bundled outbound items differ:\nmarket=%+v\nbundled=%+v", marketItems, items)
			}

			// End-to-end binding through the provider adapter for a real code.
			for code, hint := range tc.hints {
				caller := &scriptedOutboundCaller{prepare: json.RawMessage(
					`{"annotations":[{"code":"` + code + `","severity":"soft","message":"x"}]}`)}
				p := &outboundProvider{id: tc.id, caller: caller, items: items}
				req := sampleOutboundHookRequest()
				if tc.surfaces[0] == "document" {
					req.Surface = outboundhookwire.SurfaceDocument
				}
				res, err := p.Prepare(context.Background(), req)
				if err != nil {
					t.Fatal(err)
				}
				if len(res.Annotations) != 1 || string(res.Annotations[0].Hint) != hint {
					t.Fatalf("code %s hint = %+v, want %s", code, res.Annotations, hint)
				}
			}
		})
	}
}

// TestOutboundHintsInstalledOrAbsent replaces the trimmed-build wiring test:
// without the extension installed there is no contributor and no hint; with the
// real manifest installed the provider binds its declared hint. A package that
// omits annotation_hints (older market package) still prepares normally but
// yields no card suggestion.
func TestOutboundHintsInstalledOrAbsent(t *testing.T) {
	if got := Contributors(nil); len(got) != 0 {
		t.Fatalf("absent build must list no outbound contributors, got %+v", got)
	}

	raw, err := os.ReadFile("../../../extensions/proposal-brief/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	m, err := extension.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	installed := &extension.Extension{
		Manifest: m,
		Record:   extension.Record{ID: "proposal-brief", Enabled: true},
	}
	got := Contributors([]*extension.Extension{installed})
	if len(got) != 1 || got[0].ID != "proposal-brief" {
		t.Fatalf("installed contributor = %+v", got)
	}

	items := installed.OutboundItems()
	caller := &scriptedOutboundCaller{prepare: json.RawMessage(`{
		"annotations":[{"code":"brief.referenced_doc_stale","severity":"info","message":"x"}]}`)}
	p := &outboundProvider{id: "proposal-brief", caller: caller, items: items}
	req := sampleOutboundHookRequest()
	req.Surface = outboundhookwire.SurfaceDocument
	res, err := p.Prepare(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if res.Annotations[0].Hint != outboundhookwire.AnnotationHintReferencedDocStale {
		t.Fatalf("installed manifest must bind the hint, got %q", res.Annotations[0].Hint)
	}

	// An older manifest without annotation_hints: prepare works, hint is empty.
	old := `{"manifest_version":1,"id":"legacy-brief","name":"Legacy","version":"0.1.0",
		"engines":{"extension_protocol":1},
		"runtime":{"command":{"` + runtime.GOOS + `-` + runtime.GOARCH + `":"bin/x"},"http":true},
		"activation_events":["on_startup"],
		"contributes":{"outbound":[{"id":"legacy-brief","surfaces":["document"]}]}}`
	oldM, err := extension.Parse([]byte(old))
	if err != nil {
		t.Fatal(err)
	}
	oldItems := (&extension.Extension{Manifest: oldM}).OutboundItems()
	oldCaller := &scriptedOutboundCaller{prepare: json.RawMessage(`{
		"annotations":[{"code":"brief.referenced_doc_stale","severity":"info","message":"x"}]}`)}
	oldP := &outboundProvider{id: "legacy-brief", caller: oldCaller, items: oldItems}
	oldRes, err := oldP.Prepare(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if oldRes.Annotations[0].Hint != "" {
		t.Fatalf("manifest without annotation_hints must produce no hint, got %q", oldRes.Annotations[0].Hint)
	}
}
