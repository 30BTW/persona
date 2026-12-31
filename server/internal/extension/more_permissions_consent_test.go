package extension

import (
	"context"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"pgregory.net/rapid"
)

func installedForConsent(m *Manifest) *Extension {
	return &Extension{
		Full:   m,
		Record: Record{Granted: m.Permissions, GrantedDigest: Digest(m)},
	}
}

func TestMorePermissionsDetectsSecretProvidersAndUploads(t *testing.T) {
	baseManifest := mustParse(t)(with(t, func(m map[string]any) {
		m["contributes"] = map[string]any{
			"ui": []any{map[string]any{"id": "shelf", "title": "Shelf", "placement": "nav_page"}},
		}
	}))

	withSecretProvider := mustParse(t)(with(t, func(m map[string]any) {
		m["contributes"] = map[string]any{
			"ui": []any{map[string]any{"id": "shelf", "title": "Shelf", "placement": "nav_page"}},
			"secret_providers": []any{
				map[string]any{"id": "vault", "name": "Example Vault", "schemes": []string{"exv"}},
			},
		}
	}))
	withExtraScheme := mustParse(t)(with(t, func(m map[string]any) {
		m["contributes"] = map[string]any{
			"ui": []any{map[string]any{"id": "shelf", "title": "Shelf", "placement": "nav_page"}},
			"secret_providers": []any{
				map[string]any{"id": "vault", "name": "Example Vault", "schemes": []string{"exv", "exv2"}},
			},
		}
	}))

	withUploadBase := mustParse(t)(with(t, func(m map[string]any) {
		m["contributes"] = map[string]any{
			"ui": []any{map[string]any{
				"id": "shelf", "title": "Shelf", "placement": "nav_page",
				"upload": map[string]any{"accept": []any{".epub", ".txt"}, "max_bytes": 100 << 20, "max_files": 5},
			}},
		}
	}))
	withUploadWiderExt := mustParse(t)(with(t, func(m map[string]any) {
		m["contributes"] = map[string]any{
			"ui": []any{map[string]any{
				"id": "shelf", "title": "Shelf", "placement": "nav_page",
				"upload": map[string]any{"accept": []any{".epub", ".txt", ".pdf"}, "max_bytes": 100 << 20, "max_files": 5},
			}},
		}
	}))
	withUploadLargerBytes := mustParse(t)(with(t, func(m map[string]any) {
		m["contributes"] = map[string]any{
			"ui": []any{map[string]any{
				"id": "shelf", "title": "Shelf", "placement": "nav_page",
				"upload": map[string]any{"accept": []any{".epub", ".txt"}, "max_bytes": 200 << 20, "max_files": 5},
			}},
		}
	}))
	withUploadMoreFiles := mustParse(t)(with(t, func(m map[string]any) {
		m["contributes"] = map[string]any{
			"ui": []any{map[string]any{
				"id": "shelf", "title": "Shelf", "placement": "nav_page",
				"upload": map[string]any{"accept": []any{".epub", ".txt"}, "max_bytes": 100 << 20, "max_files": 10},
			}},
		}
	}))
	withUploadNarrower := mustParse(t)(with(t, func(m map[string]any) {
		m["contributes"] = map[string]any{
			"ui": []any{map[string]any{
				"id": "shelf", "title": "Shelf", "placement": "nav_page",
				"upload": map[string]any{"accept": []any{".epub"}, "max_bytes": 50 << 20, "max_files": 2},
			}},
		}
	}))

	cases := []struct {
		name      string
		old, next *Manifest
		wantMore  bool
		wantAdded bool
	}{
		{"adding secret_providers requires consent", baseManifest, withSecretProvider, true, true},
		{"adding another secret scheme requires consent", withSecretProvider, withExtraScheme, true, true},
		{"keeping secret_providers needs no consent", withSecretProvider, withSecretProvider, false, false},
		{"removing secret_providers needs no consent", withSecretProvider, baseManifest, false, false},
		{"adding ui upload requires consent", baseManifest, withUploadBase, true, true},
		{"widening ui upload accept requires consent", withUploadBase, withUploadWiderExt, true, true},
		{"raising ui upload max_bytes requires consent", withUploadBase, withUploadLargerBytes, true, true},
		{"raising ui upload max_files requires consent", withUploadBase, withUploadMoreFiles, true, true},
		{"narrowing ui upload needs no consent", withUploadBase, withUploadNarrower, false, false},
		{"removing ui upload needs no consent", withUploadBase, baseManifest, false, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MorePermissions(installedForConsent(tc.old), tc.next); got != tc.wantMore {
				t.Errorf("MorePermissions = %v, want %v", got, tc.wantMore)
			}
			added := Added(tc.old, tc.next)
			if got := len(added) > 0; got != tc.wantAdded {
				t.Errorf("len(Added) > 0 = %v (lines=%+v), want %v", got, added, tc.wantAdded)
			}
		})
	}
}

// A panel told which conversation is shown is agreed to one by one: an upgrade held for another one, or for the same one
// under another id, says so. The same panels again, or fewer, ask nothing.
func TestMorePermissionsDetectsConversationPanels(t *testing.T) {
	panels := func(ids ...string) *Manifest {
		return mustParse(t)(with(t, func(m map[string]any) {
			ui := []any{map[string]any{"id": "plain", "title": "Plain", "placement": "side_panel"}}
			for _, id := range ids {
				ui = append(ui, map[string]any{"id": id, "title": "Notes", "placement": "side_panel", "conversation": true})
			}
			m["contributes"] = map[string]any{"ui": ui}
			m["permissions"] = map[string]any{"hub": []any{"assistant.read"}}
		}))
	}
	for _, tc := range []struct {
		name      string
		old, next *Manifest
		want      string
	}{
		{"the first", panels(), panels("a"), "See which conversation you have open"},
		{"a second", panels("a"), panels("a", "b"), "See which conversation you have open from more panels"},
		{"another id", panels("a"), panels("b"), "See which conversation you have open from more panels"},
		{"the same", panels("a", "b"), panels("b", "a"), ""},
		{"fewer", panels("a", "b"), panels("a"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cur := installedForConsent(tc.old)
			if got := MorePermissions(cur, tc.next); got != (tc.want != "") {
				t.Errorf("MorePermissions = %v", got)
			}
			if tc.want != "" && !AutoUpgradeNeedsConsent(cur, tc.next) {
				t.Error("upgraded without asking")
			}
			var got string
			for _, line := range AddedIn(i18n.En, tc.old, tc.next) {
				got += line.Title
			}
			if got != tc.want {
				t.Errorf("explained %q, want %q", got, tc.want)
			}
		})
	}
	if cur := installedForConsent(panels("a", "b")); AutoUpgradeNeedsConsent(cur, panels("b", "a")) {
		t.Error("the same panels are asked about again")
	}
}

func TestUpgradeRefusesConsentBypassForSecretProviderAndUpload(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name   string
		mutate func(m map[string]any)
	}{
		{
			name: "secret_providers",
			mutate: func(m map[string]any) {
				m["contributes"] = map[string]any{
					"ui": []any{map[string]any{"id": "shelf", "title": "Shelf", "placement": "nav_page"}},
					"secret_providers": []any{
						map[string]any{"id": "vault", "name": "Example Vault", "schemes": []string{"exv"}},
					},
				}
			},
		},
		{
			name: "ui_upload",
			mutate: func(m map[string]any) {
				m["contributes"] = map[string]any{
					"ui": []any{map[string]any{
						"id": "shelf", "title": "Shelf", "placement": "nav_page",
						"upload": map[string]any{"accept": []any{".txt"}, "max_bytes": 1024},
					}},
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRegistry(t.TempDir(), newMemStore(), nil, 0)
			pkg1 := t.TempDir()
			writePackage(t, pkg1, func(m map[string]any) {
				m["version"] = "1.0.0"
				m["contributes"] = map[string]any{
					"ui": []any{map[string]any{"id": "shelf", "title": "Shelf", "placement": "nav_page"}},
				}
			})
			pv1, err := r.Preview(ctx, pkg1, "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.Install(ctx, pv1.ID, pv1.Digest, "cli"); err != nil {
				t.Fatal(err)
			}

			pkg2 := t.TempDir()
			writePackage(t, pkg2, func(m map[string]any) {
				m["version"] = "1.1.0"
				m["contributes"] = map[string]any{
					"ui": []any{map[string]any{"id": "shelf", "title": "Shelf", "placement": "nav_page"}},
				}
				tc.mutate(m)
			})
			pv2, err := r.Preview(ctx, pkg2, "example-notes")
			if err != nil {
				t.Fatal(err)
			}
			if !pv2.MorePermissions {
				t.Fatalf("Preview.MorePermissions = false for added %s, want true", tc.name)
			}
			if _, err := r.Upgrade(ctx, "example-notes", pv2.ID, "", "cli"); err == nil {
				t.Fatalf("Upgrade without consent digest succeeded despite added %s", tc.name)
			}

			pv3, err := r.Preview(ctx, pkg2, "example-notes")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.Upgrade(ctx, "example-notes", pv3.ID, pv3.Digest, "cli"); err != nil {
				t.Fatalf("Upgrade with matching consent digest failed: %v", err)
			}
		})
	}
}

func TestMorePermissionsConsentGapProperty(t *testing.T) {
	allSchemes := []string{"exv", "kms", "op"}
	allExts := []string{".epub", ".pdf", ".txt"}

	rapid.Check(t, func(rt *rapid.T) {
		drawManifest := func(prefix string) *Manifest {
			var schemes []string
			for _, s := range allSchemes {
				if rapid.Bool().Draw(rt, prefix+"_scheme_"+s) {
					schemes = append(schemes, s)
				}
			}

			hasUpload := rapid.Bool().Draw(rt, prefix+"_hasUpload")
			var upload map[string]any
			if hasUpload {
				var accept []any
				for _, ext := range allExts {
					if rapid.Bool().Draw(rt, prefix+"_ext_"+ext) {
						accept = append(accept, ext)
					}
				}
				if len(accept) == 0 {
					accept = []any{".txt"}
				}
				upload = map[string]any{
					"accept":    accept,
					"max_bytes": rapid.SampledFrom([]int{1024, 4096, 16384}).Draw(rt, prefix+"_maxBytes"),
				}
				if mf := rapid.SampledFrom([]int{0, 1, 5, 10}).Draw(rt, prefix+"_maxFiles"); mf > 0 {
					upload["max_files"] = mf
				}
			}

			raw := with(t, func(m map[string]any) {
				ui := map[string]any{"id": "shelf", "title": "Shelf", "placement": "nav_page"}
				if upload != nil {
					ui["upload"] = upload
				}
				contribs := map[string]any{"ui": []any{ui}}
				if len(schemes) > 0 {
					contribs["secret_providers"] = []any{
						map[string]any{"id": "vault", "name": "Vault", "schemes": schemes},
					}
				}
				m["contributes"] = contribs
			})
			parsed, err := Parse(raw)
			if err != nil {
				rt.Fatalf("Parse(%s): %v", prefix, err)
			}
			return parsed
		}

		oldM := drawManifest("old")
		newM := drawManifest("new")

		wantScheme := slices.ContainsFunc(newM.Schemes(), func(s string) bool {
			return !slices.Contains(oldM.Schemes(), s)
		})
		oldUp := oldM.UIs()[0].Upload
		newUp := newM.UIs()[0].Upload
		wantUpload := newUp != nil && (oldUp == nil || !uploadCovers(oldUp, newUp))

		want := wantScheme || wantUpload
		gotMore := MorePermissions(installedForConsent(oldM), newM)
		gotAdded := len(Added(oldM, newM)) > 0

		if gotMore != want {
			rt.Fatalf("MorePermissions = %v, want %v (scheme=%v upload=%v)", gotMore, want, wantScheme, wantUpload)
		}
		if gotAdded != want {
			rt.Fatalf("len(Added)>0 = %v, want %v (scheme=%v upload=%v)", gotAdded, want, wantScheme, wantUpload)
		}
	})
}
