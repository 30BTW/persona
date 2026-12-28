package syncsucc

import (
	"context"
	"errors"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
)

func testRule() Rule { return NewRule("lark", "larksync") }

func TestClaimOnlyVerifiedSuccessor(t *testing.T) {
	r := testRule()
	m := &extension.Manifest{ID: "lark"}
	other := &extension.Manifest{ID: "another"}

	verified := []extension.Source{
		{Kind: extension.SourceBuiltin},
		{Kind: "market", Path: "official/lark"},
	}
	unverified := []extension.Source{
		{Kind: "dir", Path: "/tmp/lark"},
		{Kind: "file", Path: "/tmp/lark.tar.gz"},
		{Kind: "upload", Path: "lark.zip"},
		{Kind: "https", Path: "https://example/lark.tar.gz"},
		{Kind: "remote", Path: "rpc=/x.sock"},
		{Kind: "installed", Path: "dir:/tmp/lark"},
		{Kind: "market", Path: "private-market/lark"}, // not official
	}
	for _, src := range verified {
		if !r.Claim(m, src, true, "larksync") {
			t.Errorf("verified source %+v must claim the connector", src)
		}
		for _, bad := range unverified {
			if r.Claim(m, bad, false, "larksync") {
				t.Errorf("unverified source %+v must not claim", bad)
			}
		}
	}
	for _, src := range unverified {
		if r.Claim(m, src, false, "larksync") {
			t.Errorf("non-builtin/non-official source %+v must not claim", src)
		}
	}
	if r.Claim(other, extension.Source{Kind: extension.SourceBuiltin}, true, "larksync") {
		t.Fatal("another extension id must be refused")
	}
	if r.Claim(m, extension.Source{Kind: extension.SourceBuiltin}, true, "larkcli") {
		t.Fatal("a different connector id must be refused")
	}
	if r.Claim(nil, extension.Source{Kind: extension.SourceBuiltin}, true, "larksync") {
		t.Fatal("a nil manifest must be refused")
	}
	if !r.Matches("larksync") || r.Matches("other") {
		t.Fatal("Matches must name only the declared connector")
	}
}

// Property: the claim is exactly the conjunction of declared ids and verified provenance.
func TestClaimProperty(t *testing.T) {
	r := testRule()
	rapid.Check(t, func(t *rapid.T) {
		extID := rapid.SampledFrom([]string{"lark", "other", "larkx"}).Draw(t, "extID")
		connectorID := rapid.SampledFrom([]string{"larksync", "larkcli", "feishu"}).Draw(t, "connectorID")
		kind := rapid.SampledFrom([]string{
			extension.SourceBuiltin, "market", "dir", "upload", "file", "https", "remote", "installed",
		}).Draw(t, "kind")
		official := rapid.Bool().Draw(t, "official")
		src := extension.Source{Kind: kind}
		want := extID == "lark" && connectorID == "larksync" && VerifiedSource(src, official)
		got := r.Claim(&extension.Manifest{ID: extID}, src, official, connectorID)
		if got != want {
			t.Fatalf("Claim(ext=%q conn=%q kind=%q official=%v)=%v want %v", extID, connectorID, kind, official, got, want)
		}
	})
}

func TestVerifiedSource(t *testing.T) {
	cases := []struct {
		src      extension.Source
		official bool
		want     bool
	}{
		{extension.Source{Kind: extension.SourceBuiltin}, false, true},
		{extension.Source{Kind: "market"}, true, true},
		{extension.Source{Kind: "market"}, false, false},
		{extension.Source{Kind: "dir"}, true, false},
		{extension.Source{Kind: "upload"}, true, false},
		{extension.Source{Kind: "installed"}, true, false},
		{extension.Source{Kind: ""}, true, false},
	}
	for _, c := range cases {
		if got := VerifiedSource(c.src, c.official); got != c.want {
			t.Errorf("VerifiedSource(%+v,%v)=%v want %v", c.src, c.official, got, c.want)
		}
	}
}

// Property: exactly one side provides. The extension provides only in extension tenure with a matching, verified
// package; otherwise the hub side provides, never both.
func TestConnectorProviderProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		owner := rapid.SampledFrom([]string{"builtin", "extension"}).Draw(t, "owner")
		match := rapid.Bool().Draw(t, "match")
		verified := rapid.Bool().Draw(t, "verified")
		extProvides := ExtensionProvidesConnector(owner, match, verified)
		want := owner == "extension" && match && verified
		if extProvides != want {
			t.Fatalf("extensionProvides(%q,%v,%v)=%v want %v", owner, match, verified, extProvides, want)
		}
		if extProvides && !ExtensionProvidesConnector(owner, match, verified) {
			t.Fatal("inconsistent provider decision")
		}
	})
}

// Only the declared successor is kept, and only the saved built-in owner lets it go.
func TestMayRemove(t *testing.T) {
	const back, unknown = "hand_back_first", "owner_unknown"
	for _, c := range []struct {
		name  string
		rule  Rule
		id    string
		owner string
		err   error
		want  string
	}{
		{"the built-in has it", testRule(), "lark", "builtin", nil, ""},
		{"the extension has it", testRule(), "lark", "extension", nil, back},
		{"an owner nobody knows", testRule(), "lark", "", nil, back},
		{"the owner cannot be read", testRule(), "lark", "builtin", errors.New("no database"), unknown},
		{"another extension", testRule(), "other", "extension", nil, ""},
		{"another extension, unreadable", testRule(), "other", "", errors.New("no database"), ""},
		{"no declaration", NewRule("", ""), "lark", "extension", nil, ""},
	} {
		err := c.rule.MayRemove(func(context.Context) (string, error) { return c.owner, c.err })(t.Context(), c.id)
		var m *i18n.Message
		if (err == nil) != (c.want == "") || err != nil && (!errors.As(err, &m) || !strings.HasSuffix(m.Key, "."+c.want)) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}
