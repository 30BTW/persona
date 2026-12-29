package hub

import (
	"context"
	"encoding/json"
	"io/fs"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/lookupload"
	"github.com/nwverse/persona/server/internal/hub/personas"
)

// Looks (docs/extensions/extensions.md "Avatars", docs/apple/persona.md): one list of every look a user can choose — the ones the apps
// draw themselves (builtin), the persona packages on the hub (hub) and the ones extensions declare (extension) — and
// which one is chosen, kept on the hub so every device of the user shows the same one.
//
// An extension's look is served as a persona package: the hub makes its persona.json (format 1) from the manifest's
// item and gives out only the files it names, SVGs cleaned. So GET /api/v1/personas lists it too, and apps that know
// only persona packages show it as they show the others.

const (
	lookKey = "look" // the setting: the chosen look
	// lookFetchTimeout bounds one on-demand HubLookBundle RPC fetch from the owning manager.
	lookFetchTimeout = 15 * time.Second
)

// builtinLookNames are the names of the looks the apps draw (extension.BuiltinLooks), shown on the picker's cards.
var builtinLookNames = map[string]struct {
	name  string
	names map[string]string
}{
	"persona": {"团子", map[string]string{"en": "Mochi", "ja": "だんご"}},
}

// lookView is one look as the apps list it; the wire shape and legacy look-id JSON adaptation live in lookupload.
type lookView = lookupload.View

// lookChoice is the setting: the look the user chose and when.
type lookChoice = lookupload.Choice

// lookCurrent is GET /api/v1/looks's current: the chosen one and the one to show.
type lookCurrent = lookupload.Current

// lookSource says which extension a persona package comes from (nil: the hub's own).
type lookSource struct {
	extension, name string
	appIcon         string
}

// extensionLooks resolves every reported extension look across managers (on-demand LookRefs cached by digest, or
// legacy inline Looks). A look with the id of one of the hub's own packages is left out.
func (h *Hub) extensionLooks() []*personaPackage {
	return personas.ResolveAllLooks(&h.ext.looks, h.extReporters(), h.extReportOf, h.builtinPersonaIDs(),
		h.fetchExtensionLookBundle, openExtensionPersonaPackage, h.logExtensionLookError)
}

// extensionLookByID resolves one extension look by id without pulling unrelated bundles.
func (h *Hub) extensionLookByID(id string) *personaPackage {
	pkg, _ := personas.ResolveLookByID(&h.ext.looks, id, h.extReporters(), h.extReportOf, h.builtinPersonaIDs(),
		h.fetchExtensionLookBundle, openExtensionPersonaPackage, h.logExtensionLookError)
	return pkg
}

func (h *Hub) fetchExtensionLookBundle(mgrID string, ref extwire.LookRef, lookID string) (extwire.LookBundle, error) {
	ctx, cancel := context.WithTimeout(context.Background(), lookFetchTimeout)
	defer cancel()
	params := map[string]string{"extension": ref.Extension, "id": lookID}
	if ref.Digest != "" {
		params["digest"] = ref.Digest
	}
	var bundle extwire.LookBundle
	return bundle, h.extCallTo(ctx, mgrID, extwire.HubLookBundle, params, &bundle)
}

func openExtensionPersonaPackage(fsys fs.FS, id, extID, extName string) (*personaPackage, error) {
	p, err := openPersona(fsys, id)
	if err == nil {
		p.source = &lookSource{extension: extID, name: extName, appIcon: extension.DefaultLook}
	}
	return p, err
}

func (h *Hub) logExtensionLookError(id, extID string, err error) {
	if h.logger != nil {
		h.logf("look %s of %s left out: %v", id, extID, err)
	}
}

// looks is every look, in the picker's order: the built-in ones, the hub's packages, the extensions'.
func (h *Hub) looks() []lookView {
	extPkgs := h.extensionLooks()
	lookSwapMu.RLock()
	defer lookSwapMu.RUnlock()
	out := []lookView{}
	for _, id := range extension.BuiltinLooks {
		b := builtinLookNames[id]
		out = append(out, lookView{ID: id, Source: "builtin", Name: b.name, Names: b.names, AppIcon: id})
	}
	for _, p := range h.personaPackagesWithExtLocked(extPkgs) {
		info, err := h.personaInfo(p)
		if err != nil {
			h.logf("persona %s left out: %v", p.id, err)
			continue
		}
		var m struct {
			Name      string            `json:"name"`
			Names     map[string]string `json:"names"`
			Subtitle  string            `json:"subtitle"`
			Subtitles map[string]string `json:"subtitles"`
		}
		_ = json.Unmarshal(info.Manifest, &m)
		v := lookView{ID: p.id, Source: "hub", Name: m.Name, Names: m.Names, Subtitle: m.Subtitle, Subtitles: m.Subtitles,
			AppIcon: extension.DefaultLook, Rev: info.Rev, Bytes: info.Bytes, Manifest: info.Manifest, Uploaded: lookupload.IsUploadedManifest(p.raw)}
		if s := p.source; s != nil {
			v.Source, v.Extension, v.ExtensionName, v.AppIcon = "extension", s.extension, s.name, s.appIcon
		}
		out = append(out, v)
	}
	return out
}

// lookChoice is the chosen look as stored (nil: never chosen, or no store).
func (h *Hub) lookChoice(ctx context.Context) (*lookChoice, error) {
	if h.store == nil {
		return nil, nil
	}
	var c lookChoice
	if ok, err := h.store.Setting(ctx, lookKey, &c); err != nil {
		return nil, err
	} else if !ok || c.ID == "" {
		return nil, nil
	}
	return &c, nil
}

// lookCurrentOf is what the apps are told is chosen and shown, given the looks there are.
func lookCurrentOf(c *lookChoice, looks []lookView) lookCurrent {
	return lookupload.CurrentOf(c, looks, extension.DefaultLook)
}

// chooseLook stores the choice and tells the apps.
func (h *Hub) chooseLook(ctx context.Context, id string, looks []lookView) (lookCurrent, error) {
	id = compat.Looks(id)
	c := &lookChoice{ID: id, UpdatedAt: time.Now().UTC().Truncate(time.Second)}
	if err := h.store.PutSetting(ctx, lookKey, c); err != nil {
		return lookCurrent{}, err
	}
	cur := lookCurrentOf(c, looks)
	h.broadcast(map[string]any{"type": "look", "id": id, "effective": cur.Effective})
	h.peerComponent().MeshTouch()
	h.managerUpdated(h.defaultOwner(ctx)) // the look may name the assistant (Hello.AssistantName)
	return cur, nil
}

// looksReported is the manager's news for the extensions' looks (a new report): the apps are told the list changed.
func (h *Hub) looksReported(old, now extwire.Report) {
	if !slices.Equal(personas.LooksReportSignature(old), personas.LooksReportSignature(now)) {
		h.broadcast(map[string]any{"type": "personas"})
		h.peerComponent().MeshTouch()
		if personas.ReportHasTieredLook(now) {
			h.personaTiersWake()
		}
	}
}

// looksGone: an extension with looks was removed. When the chosen look was one of its own and no one gives it now,
// the choice goes back to the default (switched off, the choice stays: the default only shows meanwhile).
func (h *Hub) looksGone(ctx context.Context, ids []string) {
	if h.store == nil {
		return
	}
	if !h.quiesce.beginOrDefer(func() {
		h.looksGoneMu.Lock()
		h.looksGonePending = append(h.looksGonePending, ids...)
		h.looksGoneMu.Unlock()
	}) {
		return
	}
	defer h.quiesce.end()
	chosen, err := h.lookChoice(ctx)
	if err != nil {
		h.logf("look: read choice after removal: %v", err)
		return
	}
	if chosen == nil || !slices.Contains(ids, chosen.ID) {
		return
	}
	looks := h.looks()
	if slices.ContainsFunc(looks, func(v lookView) bool { return v.ID == chosen.ID }) {
		return
	}
	if _, err := h.chooseLook(ctx, extension.DefaultLook, looks); err != nil {
		h.logf("look: back to the default after %s went: %v", chosen.ID, err)
	}
}

func (h *Hub) resumeLooksGone() {
	if h.store == nil {
		return
	}
	h.looksGoneMu.Lock()
	ids := h.looksGonePending
	h.looksGonePending = nil
	h.looksGoneMu.Unlock()
	if len(ids) == 0 {
		return
	}
	h.nodeWorkers.Add(1)
	go func() {
		defer h.nodeWorkers.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		h.looksGone(ctx, ids)
	}()
}
