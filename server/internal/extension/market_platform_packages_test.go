package extension

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// The official market publishes an extension with programs for the hub only as one package per platform (#44695,
// scripts/extensions/catalog.py package_platforms). These tests hold the reading side of it. They use nothing newer than
// v0.26.0, so this file also runs inside a checkout of an older release.

var publishedPlatforms = []string{"darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64"}

// platformMarket is a signed market whose packages are in an OCI registry that notes every archive it hands out.
type platformMarket struct {
	market  *Market
	blobs   map[string][]byte // digest → an archive or an OCI manifest
	fetched []string          // the archives asked for, as "<version> <platform>"
	names   map[string]string // an archive's digest → its name in fetched
	key     string
	sign    func([]byte) []byte
}

func newPlatformMarket(t *testing.T) *platformMarket {
	pm := &platformMarket{blobs: map[string][]byte{}, names: map[string]string{}}
	pm.key, pm.sign = testKey(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		digest := path.Base(r.URL.Path)
		body, ok := pm.blobs[digest]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if name := pm.names[digest]; name != "" {
			pm.fetched = append(pm.fetched, name)
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	target, _ := url.Parse(srv.URL)
	pm.market = &Market{Spec: MarketSpec{Kind: "https", URL: "https://example.com/catalog.json"}, TrustedKeys: []string{pm.key},
		Client: &http.Client{Transport: mappedRegistryTransport{target, http.DefaultTransport}}}
	return pm
}

// publish puts one package per platform of version in the registry and returns the catalog entry that lists them.
func (pm *platformMarket) publish(t *testing.T, version string, platforms []string) *MarketEntry {
	t.Helper()
	command := map[string]any{}
	for _, p := range platforms {
		command[p] = "bin/notes-" + p
	}
	manifest := with(t, func(m map[string]any) {
		m["version"] = version
		m["runtime"] = map[string]any{"command": command}
	})
	var packages []MarketPackage
	for _, p := range platforms {
		archive := tarGz(t, map[string]string{ManifestFile: string(manifest), "bin/notes-" + p: version + " " + p})
		oci := ociTestManifest(t, archive)
		pm.blobs["sha256:"+ociSum(archive)], pm.blobs["sha256:"+ociSum(oci)] = archive, oci
		pm.names["sha256:"+ociSum(archive)] = version + " " + p
		packages = append(packages, MarketPackage{Platforms: []string{p}, SHA256: ociSum(archive), Size: int64(len(archive)),
			URL: "oci:ghcr.io/example/market/notes@sha256:" + ociSum(oci)})
	}
	return pm.entry(t, manifest, packages)
}

func (pm *platformMarket) entry(t *testing.T, manifest json.RawMessage, packages []MarketPackage) *MarketEntry {
	t.Helper()
	raw := pm.sign(releaseCatalog(t, MarketRelease{Manifest: manifest, Packages: packages}))
	f, err := ParseCatalogKeysForBuild(raw, []string{pm.key}, 202611100000)
	if err != nil || len(f.Index.Extensions) != 1 {
		t.Fatalf("catalog: %+v, %v", f, err)
	}
	return &f.Index.Extensions[0]
}

func hubPlatforms() []string {
	if slices.Contains(publishedPlatforms, Platform()) {
		return publishedPlatforms
	}
	return append([]string{Platform()}, publishedPlatforms...)
}

func TestInstallAndUpgradeDownloadOnlyThisPlatformsPackage(t *testing.T) {
	ctx := t.Context()
	pm := newPlatformMarket(t)
	r, _, _ := newTestRegistry(t)
	check := func(p *Extension, version string) {
		t.Helper()
		own := version + " " + Platform()
		if !slices.Equal(pm.fetched, []string{own}) {
			t.Fatalf("downloaded %q, want only %q", pm.fetched, own)
		}
		programs, err := filepath.Glob(filepath.Join(p.Dir, "bin", "*"))
		if err != nil || len(programs) != 1 {
			t.Fatalf("installed programs %q, %v", programs, err)
		}
		if b, err := os.ReadFile(programs[0]); err != nil || string(b) != own {
			t.Fatalf("installed program %q, %v", b, err)
		}
		pm.fetched = nil
	}

	pv, err := r.PreviewMarket(ctx, pm.market, "example", pm.publish(t, "1.2.0", hubPlatforms()), "")
	if err != nil {
		t.Fatal(err)
	}
	p, err := r.Install(ctx, pv.ID, pv.Digest, "cli")
	if err != nil {
		t.Fatal(err)
	}
	check(p, "1.2.0")

	pv, err = r.PreviewMarket(ctx, pm.market, "example", pm.publish(t, "1.3.0", hubPlatforms()), p.Full.ID)
	if err != nil {
		t.Fatal(err)
	}
	if p, err = r.Upgrade(ctx, p.Full.ID, pv.ID, pv.Digest, "cli"); err != nil {
		t.Fatal(err)
	}
	check(p, "1.3.0")
}

func TestPlatformPackageRefusals(t *testing.T) {
	others := slices.DeleteFunc(slices.Clone(hubPlatforms()), func(p string) bool { return p == Platform() })
	own := func(e *MarketEntry) *MarketPackage { return e.PackageFor(Platform()) }
	for _, tt := range []struct {
		name    string
		prepare func(*testing.T, *platformMarket) *MarketEntry
		says    string
		fetches int
	}{
		{"no package for this platform", func(t *testing.T, pm *platformMarket) *MarketEntry {
			return pm.publish(t, "1.2.0", others)
		}, Platform(), 0},
		{"changed bytes", func(t *testing.T, pm *platformMarket) *MarketEntry {
			e := pm.publish(t, "1.2.0", hubPlatforms())
			blob := pm.blobs["sha256:"+own(e).SHA256]
			blob[len(blob)-1] ^= 1
			return e
		}, "", 1},
		{"another platform's package under this platform's name", func(t *testing.T, pm *platformMarket) *MarketEntry {
			e := pm.publish(t, "1.2.0", hubPlatforms())
			wrong := *e.PackageFor(others[0])
			wrong.Platforms = []string{Platform()}
			return pm.entry(t, e.Manifest, []MarketPackage{wrong})
		}, "bin/notes-" + Platform(), 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pm := newPlatformMarket(t)
			r, _, _ := newTestRegistry(t)
			e := tt.prepare(t, pm)
			_, err := r.PreviewMarket(t.Context(), pm.market, "example", e, "")
			if err == nil || !strings.Contains(err.Error(), tt.says) || len(pm.fetched) != tt.fetches {
				t.Fatalf("error %v after downloading %q", err, pm.fetched)
			}
			if left, _ := os.ReadDir(filepath.Join(r.dir, "staging")); len(left) != 0 {
				t.Fatalf("left behind: %v", left)
			}
		})
	}
}

// releasedPackage and releasedPackageFor are how the released hubs read `packages`: MarketPackage's fields and packageFor
// as v0.26.0 and v0.27.0 shipped them. They stay as they are when the code moves on: those hubs read today's catalog.
type releasedPackage struct {
	Platforms []string `json:"platforms,omitempty"`
	URL       string   `json:"url"`
	SHA256    string   `json:"sha256"`
	Size      int64    `json:"size,omitempty"`
}

func releasedPackageFor(packages []releasedPackage, platform string) *releasedPackage {
	for i, p := range packages {
		if len(p.Platforms) == 0 || slices.Contains(p.Platforms, platform) {
			return &packages[i]
		}
	}
	return nil
}

// Whatever a catalog lists, a released hub and this one take the same package. From one package per platform each
// takes its own, and a hub of a platform that has none takes nothing, so it is not offered what it cannot run.
func TestReleasedHubsTakeTheSamePlatformPackage(t *testing.T) {
	all := append([]string{"windows-amd64", "windows-arm64"}, publishedPlatforms...)
	rapid.Check(t, func(t *rapid.T) {
		published := rapid.SliceOfNDistinct(rapid.SampledFrom(all), 1, len(all), rapid.ID[string]).Draw(t, "published")
		var packages []MarketPackage
		for _, p := range published {
			packages = append(packages, MarketPackage{Platforms: []string{p}, URL: p + ".tar.gz", SHA256: strings.Repeat("a", 64), Size: 1})
		}
		whole := rapid.IntRange(-1, len(packages)).Draw(t, "whole package at")
		if whole >= 0 {
			packages = slices.Insert(packages, whole, MarketPackage{URL: "whole.tar.gz", SHA256: strings.Repeat("b", 64), Size: 4})
		}
		raw, err := json.Marshal(packages)
		if err != nil {
			t.Fatal(err)
		}
		var released []releasedPackage
		if d := json.NewDecoder(bytes.NewReader(raw)); d.Decode(&released) != nil || len(released) != len(packages) {
			t.Fatalf("a released hub cannot read %s", raw)
		}
		platform := rapid.SampledFrom(all).Draw(t, "hub")
		now, then := packageFor(packages, platform), releasedPackageFor(released, platform)
		if (now == nil) != (then == nil) || now != nil && (now.URL != then.URL || now.SHA256 != then.SHA256 || now.Size != then.Size) {
			t.Fatalf("this hub takes %+v, a released one %+v", now, then)
		}
		if whole < 0 {
			if slices.Contains(published, platform) != (now != nil) || now != nil && now.URL != platform+".tar.gz" {
				t.Fatalf("%s takes %+v of %v", platform, now, published)
			}
		}
	})
}
