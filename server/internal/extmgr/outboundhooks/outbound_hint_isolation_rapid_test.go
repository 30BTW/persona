package outboundhooks

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/outboundhookwire"
	"pgregory.net/rapid"
)

// isolationDecl is the independently modeled declaration of one provider for
// one surface. The oracle map is built from these models, never by calling the
// production lookup under test.
type isolationDecl struct {
	surface string
	code    string
	hint    string
}

// TestOutboundHintIsolationRapid randomizes provider public ids (including
// identity-preserving renames), shared codes across providers, dual surfaces,
// declaration order and unknown returned codes. For every provider and request
// surface the bound hint must equal an independent per-provider/surface/code
// table: another provider's declaration must never leak.
func TestOutboundHintIsolationRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		surfaces := []string{"message", "document"}
		messageHints := []string{
			string(outboundhookwire.AnnotationHintMissingDecisionAsk),
			string(outboundhookwire.AnnotationHintDialectResidual),
		}
		documentHints := []string{string(outboundhookwire.AnnotationHintReferencedDocStale)}
		sharedCode := "shared.signal"
		unknownPool := []string{"unknown.one", "style.future", "brief.future"}

		providerCount := rapid.IntRange(1, 4).Draw(rt, "provider_count")
		type provider struct {
			id      string
			storage string
			items   []wire.OutboundItem
			oracle  map[string]map[string]string // surface -> code -> hint
		}
		providers := make([]provider, 0, providerCount)

		for i := 0; i < providerCount; i++ {
			id := rapid.StringMatching(`[a-z0-9-]{3,20}`).Draw(rt, "id")
			if id == "" {
				id = "provider"
			}
			storage := id
			// Sometimes model an identity-preserving rename with a stable key.
			if rapid.Bool().Draw(rt, "rename") {
				storage = "stable-key-" + rapid.StringMatching(`[a-z0-9]{2,10}`).Draw(rt, "storage")
			}
			chosen := make([]string, 0, 2)
			for _, surface := range surfaces {
				if rapid.Bool().Draw(rt, "has_"+surface) {
					chosen = append(chosen, surface)
				}
			}
			if len(chosen) == 0 {
				chosen = []string{"message"}
			}

			oracle := map[string]map[string]string{}
			var items []wire.OutboundItem
			for _, surface := range chosen {
				hintChoices := messageHints
				if surface == "document" {
					hintChoices = documentHints
				}
				decls := make([]isolationDecl, 0)
				used := map[string]bool{}
				count := rapid.IntRange(0, 3).Draw(rt, "hint_count_"+surface)
				for j := 0; j < count; j++ {
					code := rapid.StringMatching(`[a-z]+\.[a-z_]{2,20}`).Draw(rt, "code")
					if rapid.Bool().Draw(rt, "shared_code") {
						code = sharedCode
					}
					if used[code] {
						continue
					}
					used[code] = true
					hint := hintChoices[rapid.IntRange(0, len(hintChoices)-1).Draw(rt, "hint")]
					decls = append(decls, isolationDecl{surface: surface, code: code, hint: hint})
					if oracle[surface] == nil {
						oracle[surface] = map[string]string{}
					}
					oracle[surface][code] = hint
				}
				// Random declaration order.
				decls = rapidPermute(rt, decls)
				item := wire.OutboundItem{ID: id, Surfaces: []string{surface}}
				for _, d := range decls {
					item.AnnotationHints = append(item.AnnotationHints, wire.OutboundAnnotationHint{
						Code: d.code, Hint: d.hint,
					})
				}
				items = append(items, item)
			}
			// Sometimes split/merge order of items across surfaces.
			if rapid.Bool().Draw(rt, "shuffle_items") {
				items = rapidPermute(rt, items)
			}
			providers = append(providers, provider{id: id, storage: storage, items: items, oracle: oracle})
		}

		for pi, p := range providers {
			for _, surface := range surfaces {
				requestSurface := outboundhookwire.Surface(surface)
				// Codes returned by the extension: declared for this surface,
				// declared for the other surface, the shared code, or unknown.
				returned := make([]string, 0, 6)
				for _, s := range surfaces {
					for code := range p.oracle[s] {
						returned = append(returned, code)
					}
				}
				for range 2 {
					returned = append(returned, unknownPool[rapid.IntRange(0, len(unknownPool)-1).Draw(rt, "unknown")])
				}
				// Add the shared code explicitly when another provider declares
				// it, so cross-provider isolation is exercised.
				for oi, other := range providers {
					if oi == pi {
						continue
					}
					for _, s := range surfaces {
						for code := range other.oracle[s] {
							if code == sharedCode {
								returned = append(returned, sharedCode)
							}
						}
					}
				}
				// Deduplicate while preserving a deterministic random order.
				seen := map[string]bool{}
				codes := make([]string, 0, len(returned))
				for _, code := range returned {
					if !seen[code] {
						seen[code] = true
						codes = append(codes, code)
					}
				}
				codes = rapidPermute(rt, codes)

				res := wire.OutboundPrepareResult{}
				for _, code := range codes {
					res.Annotations = append(res.Annotations, wire.OutboundAnnotation{
						Code: code, Severity: "soft", Message: "x",
					})
				}
				got := fromWireOutboundPrepare(res, requestSurface, p.items)
				if len(got.Annotations) != len(codes) {
					rt.Fatalf("surface %s provider %s: %d annotations, want %d", surface, p.id, len(got.Annotations), len(codes))
				}
				for i, ann := range got.Annotations {
					want := ""
					if table := p.oracle[surface]; table != nil {
						want = table[codes[i]]
					}
					if string(ann.Hint) != want {
						rt.Fatalf("provider %s surface %s code %q hint = %q, want %q (declared=%v)",
							p.id, surface, codes[i], ann.Hint, want, p.oracle)
					}
				}
			}
		}
	})
}

// rapidPermute returns a deterministically reproducible permutation driven by
// the property test's draws.
func rapidPermute[T any](rt *rapid.T, xs []T) []T {
	out := append([]T(nil), xs...)
	for i := len(out) - 1; i > 0; i-- {
		j := rapid.IntRange(0, i).Draw(rt, fmt.Sprintf("swap_%d", i))
		out[i], out[j] = out[j], out[i]
	}
	return out
}
