package personas

import (
	"bytes"
	"encoding/json"
	"html"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const (
	// DefaultBrandName is the default product brand name used when no custom name or look name applies.
	DefaultBrandName = "Persona"
	// SignInAvatarPathPrefix is the HTTP route prefix for the sign-in look avatar endpoint.
	SignInAvatarPathPrefix = "/api/v1/auth/identity/avatar/"
)

var (
	signInHexColorRe   = lazyre.New(`^#[0-9a-fA-F]{6}$`)
	indexTitleTag      = []byte(`<title>Persona</title>`)
	indexAppleTitleTag = []byte(`<meta name="apple-mobile-web-app-title" content="Persona" />`)
	indexLightIconTag  = []byte(`<link rel="icon" href="app-icon-64.png" type="image/png" media="(prefers-color-scheme: light)" />`)
	indexDarkIconTag   = []byte(`<link rel="icon" href="app-icon-dark-64.png" type="image/png" media="(prefers-color-scheme: dark)" />`)
	indexHeadCloseTag  = []byte(`</head>`)
)

// SignInIdentity is the minimal unauthenticated identity exposed for the signed-out web sign-in page.
type SignInIdentity = signInIdentity

type signInIdentity struct {
	AssistantName string                   `json:"assistant_name"`
	LookID        string                   `json:"look_id"`
	LookRev       string                   `json:"look_rev,omitempty"`
	AvatarLight   string                   `json:"avatar_light,omitempty"`
	AvatarDark    string                   `json:"avatar_dark,omitempty"`
	Accent        *federation.SignInAccent `json:"accent,omitempty"`
}

// IndexSignInMeta holds everything serveIndex needs to personalize index.html before first paint.
type IndexSignInMeta = indexSignInMeta

type indexSignInMeta struct {
	Identity SignInIdentity
	LightSVG bool
	DarkSVG  bool
}

// SignInLookManifest is the subset of persona.json read for sign-in branding and display names.
type SignInLookManifest = signInLookManifest

type signInLookManifest struct {
	Name   string            `json:"name"`
	Names  map[string]string `json:"names,omitempty"`
	Avatar struct {
		Sizes map[string]string `json:"sizes"`
		SVG   string            `json:"svg,omitempty"`
		Dark  *struct {
			Sizes map[string]string `json:"sizes,omitempty"`
			SVG   string            `json:"svg,omitempty"`
		} `json:"dark,omitempty"`
	} `json:"avatar"`
	Colors *struct {
		Light map[string]string `json:"light,omitempty"`
		Dark  map[string]string `json:"dark,omitempty"`
	} `json:"colors,omitempty"`
}

// PickSignInAvatarFile mirrors web/src/lib/persona.ts avatarFile: SVG wins for its scheme unless dark PNGs
// override the light SVG; otherwise pick the smallest PNG >= px, or the largest available.
func PickSignInAvatarFile(m SignInLookManifest, px int, dark bool) string {
	var darkSizes map[string]string
	if dark && m.Avatar.Dark != nil {
		if m.Avatar.Dark.SVG != "" {
			return m.Avatar.Dark.SVG
		}
		if len(m.Avatar.Dark.Sizes) > 0 {
			darkSizes = m.Avatar.Dark.Sizes
		}
	}
	if len(darkSizes) == 0 && m.Avatar.SVG != "" {
		return m.Avatar.SVG
	}
	sizesMap := m.Avatar.Sizes
	if len(darkSizes) > 0 {
		sizesMap = darkSizes
	}
	type sizedFile struct {
		px   int
		file string
	}
	var sizes []sizedFile
	for k, v := range sizesMap {
		n, err := strconv.Atoi(k)
		if err != nil || n <= 0 || v == "" {
			continue
		}
		sizes = append(sizes, sizedFile{px: n, file: v})
	}
	if len(sizes) == 0 {
		return ""
	}
	sort.Slice(sizes, func(i, j int) bool {
		if sizes[i].px != sizes[j].px {
			return sizes[i].px < sizes[j].px
		}
		return sizes[i].file < sizes[j].file
	})
	for _, s := range sizes {
		if s.px >= px {
			return s.file
		}
	}
	return sizes[len(sizes)-1].file
}

// ExtractSignInAccent mirrors web/src/ui/look.ts personaAccent: valid #rrggbb light/dark accent colors,
// filling a missing scheme from the other.
func ExtractSignInAccent(m SignInLookManifest) *federation.SignInAccent {
	if m.Colors == nil {
		return nil
	}
	var light, dark string
	if v := strings.TrimSpace(m.Colors.Light["accent"]); signInHexColorRe.MatchString(v) {
		light = strings.ToLower(v)
	}
	if v := strings.TrimSpace(m.Colors.Dark["accent"]); signInHexColorRe.MatchString(v) {
		dark = strings.ToLower(v)
	}
	if light == "" && dark == "" {
		return nil
	}
	if light == "" {
		light = dark
	}
	if dark == "" {
		dark = light
	}
	return &federation.SignInAccent{Light: light, Dark: dark}
}

// LocalizedLookName mirrors web/src/lib/persona.ts localized: exact language, else English (except zh-Hans),
// else the manifest's source name.
func LocalizedLookName(fallback string, names map[string]string, lang i18n.Lang) string {
	if v := strings.TrimSpace(names[string(lang)]); v != "" {
		return v
	}
	if lang != i18n.ZhHans {
		if v := strings.TrimSpace(names[string(i18n.En)]); v != "" {
			return v
		}
	}
	return strings.TrimSpace(fallback)
}

// SignInAvatarURL formats the sign-in avatar endpoint URL with optional reverse-proxy prefix and rev query.
func SignInAvatarURL(prefix, variant, rev string) string {
	return prefix + SignInAvatarPathPrefix + variant + "?rev=" + url.QueryEscape(rev)
}

// IndexMetaFromMesh derives IndexSignInMeta from the center hub's synced mesh sign-in branding.
func IndexMetaFromMesh(ms *federation.SignInIdentity, lang i18n.Lang, prefix string) *IndexSignInMeta {
	lookID := extension.DefaultLook
	if ms.LookID != "" {
		lookID = ms.LookID
	}
	id := SignInIdentity{
		AssistantName: DefaultBrandName,
		LookID:        lookID,
	}
	if lookID != extension.DefaultLook && ms.LookRev != "" {
		id.LookRev = ms.LookRev
		id.AvatarLight = SignInAvatarURL(prefix, "light", ms.LookRev)
		id.AvatarDark = SignInAvatarURL(prefix, "dark", ms.LookRev)
		id.Accent = ms.Accent
	} else {
		id.LookID = extension.DefaultLook
	}
	if name := strings.TrimSpace(ms.AssistantName); name != "" {
		id.AssistantName = name
	} else if id.LookID != extension.DefaultLook {
		if loc := LocalizedLookName(ms.LookName, ms.LookNames, lang); loc != "" {
			id.AssistantName = loc
		}
	}
	return &IndexSignInMeta{
		Identity: id,
		LightSVG: ms.LightSVG,
		DarkSVG:  ms.DarkSVG,
	}
}

// InjectSignInIdentity personalizes index.html server-side so the very first paint carries the owner's assistant
// name, browser tab title, and look favicons with zero flash.
func InjectSignInIdentity(index []byte, meta *IndexSignInMeta) []byte {
	if meta == nil {
		return index
	}
	out := index
	name := strings.TrimSpace(meta.Identity.AssistantName)
	if name == "" {
		name = DefaultBrandName
	}
	if name != DefaultBrandName {
		escaped := html.EscapeString(name)
		out = bytes.Replace(out, indexTitleTag, []byte(`<title>`+escaped+`</title>`), 1)
		out = bytes.Replace(out, indexAppleTitleTag, []byte(`<meta name="apple-mobile-web-app-title" content="`+escaped+`" />`), 1)
	}
	if meta.Identity.LookID != extension.DefaultLook && meta.Identity.LookRev != "" {
		revQ := url.QueryEscape(meta.Identity.LookRev)
		lightType := "image/png"
		if meta.LightSVG {
			lightType = "image/svg+xml"
		}
		darkType := "image/png"
		if meta.DarkSVG {
			darkType = "image/svg+xml"
		}
		lightTag := []byte(`<link rel="icon" href="api/v1/auth/identity/avatar/light?rev=` + revQ + `" data-file="app-icon-64.png" type="` + lightType + `" media="(prefers-color-scheme: light)" />`)
		darkTag := []byte(`<link rel="icon" href="api/v1/auth/identity/avatar/dark?rev=` + revQ + `" data-file="app-icon-dark-64.png" type="` + darkType + `" media="(prefers-color-scheme: dark)" />`)
		out = bytes.Replace(out, indexLightIconTag, lightTag, 1)
		out = bytes.Replace(out, indexDarkIconTag, darkTag, 1)
	}
	if payload, err := json.Marshal(meta.Identity); err == nil && bytes.Contains(out, indexHeadCloseTag) {
		script := make([]byte, 0, len(payload)+96)
		script = append(script, `<script id="persona-signin-identity" type="application/json">`...)
		script = append(script, payload...)
		script = append(script, `</script></head>`...)
		out = bytes.Replace(out, indexHeadCloseTag, script, 1)
	}
	return out
}
