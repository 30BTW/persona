package personas

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestInjectSignInIdentityAndMeshBranding(t *testing.T) {
	const sampleIndex = `<!doctype html><html><head><base href="/" /><link rel="icon" href="app-icon-64.png" type="image/png" media="(prefers-color-scheme: light)" /><link rel="icon" href="app-icon-dark-64.png" type="image/png" media="(prefers-color-scheme: dark)" /><link rel="manifest" href="manifest.webmanifest" /><meta name="apple-mobile-web-app-title" content="Persona" /><title>Persona</title></head><body><div id="root"></div></body></html>`

	def := string(InjectSignInIdentity([]byte(sampleIndex), &IndexSignInMeta{
		Identity: SignInIdentity{AssistantName: DefaultBrandName, LookID: extension.DefaultLook},
	}))
	if !strings.Contains(def, `<title>Persona</title>`) || !strings.Contains(def, `href="app-icon-64.png"`) ||
		!strings.Contains(def, `href="app-icon-dark-64.png"`) ||
		!strings.Contains(def, `<meta name="apple-mobile-web-app-title" content="Persona" />`) ||
		!strings.Contains(def, `<script id="persona-signin-identity" type="application/json">{"assistant_name":"Persona","look_id":"persona"}</script>`) {
		t.Fatalf("unexpected default index: %s", def)
	}

	custom := string(InjectSignInIdentity([]byte(sampleIndex), &IndexSignInMeta{
		Identity: SignInIdentity{AssistantName: `Mochi & </script><Friends>`, LookID: "aurora", LookRev: "rev1"},
		LightSVG: true, DarkSVG: true,
	}))
	if !strings.Contains(custom, `<title>Mochi &amp; &lt;/script&gt;&lt;Friends&gt;</title>`) ||
		!strings.Contains(custom, `<meta name="apple-mobile-web-app-title" content="Mochi &amp; &lt;/script&gt;&lt;Friends&gt;" />`) ||
		strings.Count(custom, "</script>") != 1 || !strings.Contains(custom, `\u003c/script\u003e`) ||
		(strings.Contains(custom, "</script><") && !strings.Contains(custom, "</script></head>")) ||
		!strings.Contains(custom, `href="api/v1/auth/identity/avatar/light?rev=rev1"`) ||
		!strings.Contains(custom, `href="api/v1/auth/identity/avatar/dark?rev=rev1"`) ||
		!strings.Contains(custom, `data-file="app-icon-64.png"`) ||
		!strings.Contains(custom, `type="image/svg+xml"`) {
		t.Fatalf("unexpected custom index: %s", custom)
	}

	mesh := IndexMetaFromMesh(&federation.SignInIdentity{
		LookID: "aurora", LookRev: "r1", LookName: "极光", LookNames: map[string]string{"en": "Aurora", "ja": "オーロラ"},
		LightSVG: true,
	}, i18n.En, "/persona")
	if mesh.Identity.AssistantName != "Aurora" || mesh.Identity.AvatarLight != "/persona/api/v1/auth/identity/avatar/light?rev=r1" || !mesh.LightSVG {
		t.Fatalf("IndexMetaFromMesh = %+v", mesh)
	}
}
