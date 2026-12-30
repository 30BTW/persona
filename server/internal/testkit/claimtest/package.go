// Package claimtest supplies synthetic installations and PostgreSQL assertions
// for the manager's ownership and restore tests.
//
//persona:layer testkit
package claimtest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/modapi"
	"pgregory.net/rapid"
)

const ProviderID = "claimed-provider"

func Manifest(t *testing.T, manifest string) *extension.Manifest {
	t.Helper()
	raw, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	full, err := extension.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return full
}

func Installed(t *testing.T, manifest string) *extension.Extension {
	t.Helper()
	full := Manifest(t, manifest)
	installed := time.UnixMicro(1766476800123456).UTC()
	record := extension.Record{
		ID: ProviderID, Source: extension.SourceInstalled, Version: full.Version,
		Enabled: true, InstalledAt: installed, UpdatedAt: installed,
		Granted: full.Permissions, GrantedDigest: extension.Digest(full),
	}
	return &extension.Extension{Record: record, Full: full, Manifest: full}
}

func Contract(p *extension.Extension) modapi.ClaimedModuleContract {
	records := slices.Clone(p.Record.Granted.Storage.Records)
	var contributions []string
	for point := range p.Full.Contributes {
		if ids := p.Full.Items(point); len(ids) > 0 {
			contributions = append(contributions, point+"/"+ids[0])
			break
		}
	}
	return modapi.ClaimedModuleContract{ID: ProviderID, RequiredRecords: records, RequiredContributions: contributions,
		AllowUnclaimedDevelopment: true}
}

func Target(p *extension.Extension, contract modapi.ClaimedModuleContract) modapi.ClaimedInstallationTarget {
	return modapi.ClaimedInstallationTarget{
		Extension: contract.ID, StorageKey: p.Record.StorageKey(), SpaceID: "space-stable-1",
		InstallationGeneration: p.Record.InstalledAt.UnixMicro(),
	}
}

// DrawContributionsOff switches off any of the contributions the contract requires, all of them included. The package
// goes on declaring them (p.Full).
func DrawContributionsOff(rt *rapid.T, p *extension.Extension, contract modapi.ClaimedModuleContract) []string {
	all := rapid.SampledFrom([]bool{false, false, false, true}).Draw(rt, "all-off")
	var off []string
	for _, contribution := range contract.RequiredContributions {
		if rapid.Bool().Draw(rt, contribution+" off") || all {
			off = append(off, contribution)
		}
	}
	p.Manifest = p.Full.Without(off)
	return off
}

// StagePrevious uses the registry to compute the previous version's actual directory fingerprint.
func StagePrevious(t *testing.T, root string, store extension.Store, row *extension.Record, previous extension.Manifest) {
	t.Helper()
	previous.Version = "0.1.0"
	previous.Icon = ""
	raw, err := json.Marshal(&previous)
	if err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	for _, cmd := range previous.Runtime.Command.ByPlatform {
		path := filepath.Join(src, cmd)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(extension.ManifestPath(src), raw, 0644); err != nil {
		t.Fatal(err)
	}
	reg := extension.NewRegistry(t.TempDir(), store, nil, 0)
	pv, err := reg.Preview(t.Context(), "dir:"+src, "")
	if err != nil {
		t.Fatal(err)
	}
	installed, err := reg.Install(t.Context(), pv.ID, pv.Digest, "owner")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "installed", row.StorageKey())
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(installed.Dir, filepath.Join(dir, previous.Version)); err != nil {
		t.Fatal(err)
	}
	row.PreviousOrigin, row.PreviousMarketKey = row.Origin, row.MarketKey
	row.PreviousVersion, row.PreviousPackageDigest = previous.Version, installed.Record.PackageDigest
}
