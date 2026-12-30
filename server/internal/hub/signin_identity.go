package hub

import (
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/hub/personas"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/webasset"
)

const (
	signInIdentityPath     = "/api/v1/auth/identity"
	signInAvatarPathPrefix = personas.SignInAvatarPathPrefix
	defaultBrandName       = personas.DefaultBrandName
	defaultBuiltinMgrName  = i18n.BuiltinAssistantSeedName
	signInAvatarTargetPx   = 256
	meshSignInTimeout      = 2 * time.Second
)

type (
	signInIdentity     = personas.SignInIdentity
	indexSignInMeta    = personas.IndexSignInMeta
	signInLookManifest = personas.SignInLookManifest
)

type resolvedSignInIdentity struct {
	identity   signInIdentity
	customName string
	lookName   string
	lookNames  map[string]string
	lightFile  string
	darkFile   string
	lightSVG   bool
	darkSVG    bool
	pkg        *personaPackage
}

// customDefaultManagerName returns the owner's custom display name for the default manager, or "" when the
// built-in assistant still has its unrenamed seed name or no identity is stored.
func (h *Hub) customDefaultManagerName(ctx context.Context) string {
	return h.customManagerName(ctx, h.defaultOwner(ctx))
}

// customManagerName is customDefaultManagerName for manager defID, the default one or not.
func (h *Hub) customManagerName(ctx context.Context, defID string) string {
	var name string
	if ms := h.managerStore(); ms != nil {
		if b, err := ms.BusIdentityByID(ctx, defID); err == nil && b != nil {
			name = b.Name
		}
	} else if bs := h.busStore(); bs != nil {
		if list, err := h.busIdentities(ctx, bs); err == nil {
			for _, b := range list {
				if b.ID == defID {
					name = b.Name
					break
				}
			}
		}
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	if defID == assistantwire.AssistantID && name == defaultBuiltinMgrName && !h.builtinNameCustom(ctx) {
		return ""
	}
	return name
}

func (h *Hub) resolveSignInIdentity(ctx context.Context, lang i18n.Lang, prefix string) resolvedSignInIdentity {
	res, _ := h.resolveSignInIdentityWithFile(ctx, lang, prefix, "")
	return res
}

// resolveAssistantDisplayName resolves the default manager's prompt display name without ever issuing a synchronous
// remote extensions.hub_call RPC. Local looks and already-cached extension look bundles (including tiered manifests)
// are read in memory; a cold on-demand LookRef falls back to its reported LookItem metadata so manager.hello never
// calls back into the connecting manager while it is still waiting on BusHub.waitHello.
func (h *Hub) resolveAssistantDisplayName(ctx context.Context, lang i18n.Lang) string {
	if custom := h.customDefaultManagerName(ctx); custom != "" {
		return custom
	}
	chosenID := extension.DefaultLook
	if c, err := h.lookChoice(ctx); err == nil && c != nil {
		if norm := compat.Looks(c.ID); norm != "" {
			chosenID = norm
		}
	}
	if chosenID == extension.DefaultLook || !personaIDPattern.MatchString(chosenID) {
		return defaultBrandName
	}
	nameFromPkg := func(pkg *personaPackage) (string, bool) {
		info, err := h.personaInfo(pkg)
		var m signInLookManifest
		if err != nil || json.Unmarshal(info.Manifest, &m) != nil {
			return "", false
		}
		if loc := personas.LocalizedLookName(strings.TrimSpace(m.Name), m.Names, lang); loc != "" {
			return loc, true
		}
		return defaultBrandName, true
	}
	lookSwapMu.RLock()
	if pkg, err := h.localPersonaPackageLocked(chosenID); err == nil && pkg != nil {
		lookSwapMu.RUnlock()
		if name, ok := nameFromPkg(pkg); ok {
			return name
		}
		return defaultBrandName
	}
	lookSwapMu.RUnlock()
	if ext := h.extensionLookByIDCached(chosenID); ext != nil {
		if name, ok := nameFromPkg(ext); ok {
			return name
		}
		return defaultBrandName
	}
	if item, ok := h.reportedExtensionLookItem(chosenID); ok {
		if loc := personas.LocalizedLookName(strings.TrimSpace(item.Name), item.Names, lang); loc != "" {
			return loc
		}
	}
	return defaultBrandName
}

// resolveSignInIdentityWithFile resolves the sign-in branding and, when variant is "light" or "dark", opens that
// avatar file. Local looks are read under lookSwapMu.RLock; extension looks live in memory (MapFS) and may fetch
// from a manager on cache miss, so they run outside lookSwapMu to avoid stalling swaps.
func (h *Hub) resolveSignInIdentityWithFile(ctx context.Context, lang i18n.Lang, prefix, variant string) (resolvedSignInIdentity, fs.File) {
	res := resolvedSignInIdentity{
		customName: h.customDefaultManagerName(ctx),
		identity:   signInIdentity{AssistantName: defaultBrandName, LookID: extension.DefaultLook},
	}
	chosenID := extension.DefaultLook
	if c, err := h.lookChoice(ctx); err == nil && c != nil {
		if norm := compat.Looks(c.ID); norm != "" {
			chosenID = norm
		}
	}
	applyPkg := func(pkg *personaPackage) fs.File {
		info, err := h.personaInfo(pkg)
		var m signInLookManifest
		if err != nil || json.Unmarshal(info.Manifest, &m) != nil {
			return nil
		}
		lightFile, err := pkg.file(personas.PickSignInAvatarFile(m, signInAvatarTargetPx, false))
		if err != nil {
			return nil
		}
		darkFile, err := pkg.file(personas.PickSignInAvatarFile(m, signInAvatarTargetPx, true))
		if err != nil {
			darkFile = lightFile
		}
		var opened fs.File
		if variant != "" {
			target := lightFile
			if variant == "dark" {
				target = darkFile
			}
			if opened, err = pkg.fsys.Open(target); err != nil {
				return nil
			}
		}
		res.pkg, res.lightFile, res.darkFile = pkg, lightFile, darkFile
		res.lightSVG = strings.HasSuffix(strings.ToLower(lightFile), ".svg")
		res.darkSVG = strings.HasSuffix(strings.ToLower(darkFile), ".svg")
		res.lookName = strings.TrimSpace(m.Name)
		if len(m.Names) > 0 {
			res.lookNames = m.Names
		}
		res.identity = signInIdentity{
			AssistantName: defaultBrandName, LookID: pkg.id, LookRev: info.Rev,
			AvatarLight: personas.SignInAvatarURL(prefix, "light", info.Rev),
			AvatarDark:  personas.SignInAvatarURL(prefix, "dark", info.Rev),
			Accent:      personas.ExtractSignInAccent(m),
		}
		return opened
	}
	var opened fs.File
	if chosenID != extension.DefaultLook && personaIDPattern.MatchString(chosenID) {
		var local bool
		lookSwapMu.RLock()
		if pkg, err := h.localPersonaPackageLocked(chosenID); err == nil && pkg != nil {
			local, opened = true, applyPkg(pkg)
		}
		lookSwapMu.RUnlock()
		if !local {
			if ext := h.extensionLookByID(chosenID); ext != nil {
				opened = applyPkg(ext)
			}
		}
	}
	if res.customName != "" {
		res.identity.AssistantName = res.customName
	} else if res.identity.LookID != extension.DefaultLook {
		if loc := personas.LocalizedLookName(res.lookName, res.lookNames, lang); loc != "" {
			res.identity.AssistantName = loc
		}
	}
	return res, opened
}

// meshSignInIdentity builds the center hub's compact sign-in branding for hubRecord. Returns nil when the hub
// uses default branding (built-in look + no custom name) so default hubRecords carry zero extra fields.
func (h *Hub) meshSignInIdentity(ctx context.Context) *federation.SignInIdentity {
	res := h.resolveSignInIdentity(ctx, i18n.Default, "")
	if res.identity.LookID == extension.DefaultLook && res.customName == "" {
		return nil
	}
	out := &federation.SignInIdentity{
		AssistantName: res.customName,
		LookID:        res.identity.LookID,
		LookRev:       res.identity.LookRev,
		LightSVG:      res.lightSVG,
		DarkSVG:       res.darkSVG,
		Accent:        res.identity.Accent,
	}
	if res.customName == "" && res.identity.LookID != extension.DefaultLook {
		out.LookName = res.lookName
		out.LookNames = res.lookNames
	}
	return out
}

// indexSignInIdentity returns the identity serveIndex should inject into index.html for r. On a member hub,
// this always reads the center hub's synced record (never the member's local look/manager state); nil means
// the center record is not yet known so index.html stays un-injected and the client fetches live.
func (h *Hub) indexSignInIdentity(r *http.Request) *indexSignInMeta {
	lang := h.requestLang(r)
	prefix := webasset.ForwardedPrefix(r)
	if h.peerComponent().IsMember() {
		centerID := h.peerComponent().CenterID()
		rec := h.peerComponent().RecordOf(centerID)
		if rec == nil || rec.HubID != centerID || rec.Center != centerID {
			return nil
		}
		if rec.SignIn == nil {
			return &indexSignInMeta{
				Identity: signInIdentity{AssistantName: defaultBrandName, LookID: extension.DefaultLook},
			}
		}
		return personas.IndexMetaFromMesh(rec.SignIn, lang, prefix)
	}
	res := h.resolveSignInIdentity(r.Context(), lang, prefix)
	return &indexSignInMeta{Identity: res.identity, LightSVG: res.lightSVG, DarkSVG: res.darkSVG}
}

// centerSignInIdentity serves the unauthenticated sign-in identity JSON and the currently chosen look's still
// avatar (light/dark) inside centerAPI so member hubs forward both straight to the primary hub.
func (h *Hub) centerSignInIdentity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == signInIdentityPath:
			h.serveSignInIdentity(w, r)
			return
		case strings.HasPrefix(r.URL.Path, signInAvatarPathPrefix):
			h.serveSignInAvatar(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Hub) serveSignInIdentity(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Add("Vary", "Accept-Language")
	w.Header().Add("Vary", "X-Forwarded-Prefix")
	res := h.resolveSignInIdentity(r.Context(), h.requestLang(r), webasset.ForwardedPrefix(r))
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		return
	}
	writeJSON(w, res.identity)
}

func (h *Hub) serveSignInAvatar(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.URL.RawPath != "" {
		http.NotFound(w, r)
		return
	}
	variant := strings.TrimPrefix(r.URL.Path, signInAvatarPathPrefix)
	if variant != "light" && variant != "dark" {
		http.NotFound(w, r)
		return
	}
	res, f := h.resolveSignInIdentityWithFile(r.Context(), i18n.Default, "", variant)
	if res.pkg == nil || f == nil {
		if f != nil {
			_ = f.Close()
		}
		http.NotFound(w, r)
		return
	}
	file := res.lightFile
	if variant == "dark" {
		file = res.darkFile
	}
	rev := res.identity.LookRev
	defer f.Close()
	ct := mime.TypeByExtension(path.Ext(file))
	if strings.HasSuffix(strings.ToLower(file), ".svg") {
		ct = "image/svg+xml"
	} else if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	immutable := rev != "" && r.URL.Query().Get("rev") == rev
	personas.FileHeaders(w, file, immutable)
	if !immutable {
		w.Header().Set("Cache-Control", "no-store")
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = io.Copy(w, f)
}
