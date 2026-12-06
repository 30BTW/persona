package extmgr

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/imessagewire"
)

// The triage_rules exemption for the Messages hand-off is source- and slot-aware (#23281 review): the imessage id
// plus the hand-off shape identify the slot, but only the package verified against the pinned official market may
// skip the generic inbox triage gate. A dev directory, browser upload, remote plugin or private-market package with
// the same shape is an ordinary extension and must still declare triage_rules.
func TestIMessageTriageRulesExemptPolicy(t *testing.T) {
	good := imessageLike(imessageTestVersion)
	officialSource := extension.Source{Kind: "market", Path: "official/" + imessagewire.ID}
	if !imessageTriageRulesExempt(good, officialSource, true) {
		t.Fatal("the verified official-market imessage package must consume the exemption")
	}

	// Every untrusted source, even with the exact good shape, keeps the generic gate.
	for _, src := range []extension.Source{
		{Kind: extension.SourceDev},
		{Kind: "upload", Path: "imessage.tar.gz"},
		{Kind: "remote", RPCSocket: "/tmp/imessage.sock"},
		{Kind: "dir", Path: "/tmp/imessage-dev"},
		{Kind: "https", Path: "https://example.com/imessage.tar.gz"},
		// A private market is a market source but is not verified against the pinned official key.
		{Kind: "market", Path: "private/imessage"},
	} {
		if imessageTriageRulesExempt(good, src, false) {
			t.Fatalf("the imessage shape from untrusted source %+v must not be exempt", src)
		}
	}
	// A market source without the official verification flag is the private-market case.
	if imessageTriageRulesExempt(good, officialSource, false) {
		t.Fatal("an unverified market imessage package must not be exempt")
	}

	// The official flag alone is not enough: the slot shape must match.
	badShape := imessageLike(imessageTestVersion)
	badShape.Node = nil
	if imessageTriageRulesExempt(badShape, officialSource, true) {
		t.Fatal("an imessage-id manifest without the hand-off shape must not be exempt")
	}
	otherID := imessageLike(imessageTestVersion)
	otherID.ID = "voice"
	otherID.Runtime.HTTP = true // the voice/volc shape rule wants an HTTP runtime
	if imessageTriageRulesExempt(otherID, officialSource, true) {
		t.Fatal("the exemption is scoped to the imessage slot id")
	}
	if imessageTriageRulesExempt(nil, officialSource, true) {
		t.Fatal("a nil manifest must not be exempt")
	}
}

// TestIMessageTriageGateBlocksUntrustedShapes drives the real wired registry (the same
// imessageTriageRulesExempt the hub installs in attachExtensions) through every non-official admission path with the
// good imessage hand-off manifest that deliberately omits triage_rules. Before the source-aware fix each of these
// was exempt on manifest id/shape alone and reached installation validation; now the generic triage gate rejects it.
func TestIMessageTriageGateBlocksUntrustedShapes(t *testing.T) {
	h, _, _ := marketHub(t)
	reg := h.extensions.reg
	ctx := t.Context()
	dir := imessagePackageDir(t, imessageTestVersion) // the good shape; its configuration has only machines, no triage_rules

	assertTriageRejected := func(t *testing.T, err error) {
		t.Helper()
		if err == nil {
			t.Fatal("the imessage-shaped package without triage_rules was accepted from an untrusted source")
		}
		if !strings.Contains(err.Error(), extension.TriageRulesField) {
			t.Fatalf("expected the triage_rules gate error, got: %v", err)
		}
	}

	t.Run("dev", func(t *testing.T) {
		_, err := reg.AddDevContext(ctx, dir, nil, nil)
		assertTriageRejected(t, err)
	})

	t.Run("upload", func(t *testing.T) {
		pkg := tarDir(t, dir)
		_, err := reg.PreviewUpload(ctx, "imessage.tar.gz", bytes.NewReader(pkg), "")
		assertTriageRejected(t, err)
	})

	t.Run("remote", func(t *testing.T) {
		reg.RemoteManifest = func(context.Context, extension.Remote) (*extension.Manifest, error) {
			return imessageLike(imessageTestVersion), nil
		}
		_, err := reg.Preview(ctx, "remote:rpc=/tmp/persona-imessage-triage-test.sock", "")
		assertTriageRejected(t, err)
	})

	t.Run("private market", func(t *testing.T) {
		pkg := tarDir(t, dir)
		sum := sha256.Sum256(pkg)
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(pkg)
		}))
		t.Cleanup(srv.Close)
		spec, err := extension.ParseMarket(srv.URL + "/index.json")
		if err != nil {
			t.Fatal(err)
		}
		mk := &extension.Market{Spec: spec, Client: srv.Client()}
		raw, err := json.Marshal(imessageLike(imessageTestVersion))
		if err != nil {
			t.Fatal(err)
		}
		m, err := extension.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		e := &extension.MarketEntry{
			Manifest: raw,
			Parsed:   m,
			Packages: []extension.MarketPackage{{URL: srv.URL + "/pkg.tar.gz", SHA256: hex.EncodeToString(sum[:])}},
		}
		_, err = reg.PreviewMarket(ctx, mk, "private-imessage-market", e, "")
		assertTriageRejected(t, err)
	})
}
