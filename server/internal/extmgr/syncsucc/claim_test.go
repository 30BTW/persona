package syncsucc

import (
	"context"
	"errors"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
)

func testRule() Rule {
	return NewRule("lark",
		map[string]string{"connectors": "larksync", "channel": "feishu"},
		map[string]string{"connectors": "lark.sync", "channel": "lark.bot"})
}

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
		for point, id := range map[string]string{"connectors": "larksync", "channel": "feishu"} {
			if !r.Claim(point, id, m, src, true) {
				t.Errorf("verified source %+v must claim %s/%s", src, point, id)
			}
		}
		for _, bad := range unverified {
			if r.Claim("connectors", "larksync", m, bad, false) {
				t.Errorf("unverified source %+v must not claim the connector", bad)
			}
			if r.Claim("channel", "feishu", m, bad, false) {
				t.Errorf("unverified source %+v must not claim the channel", bad)
			}
		}
	}
	for _, src := range unverified {
		if r.Claim("connectors", "larksync", m, src, false) {
			t.Errorf("non-builtin/non-official source %+v must not claim", src)
		}
	}
	if r.Claim("connectors", "larksync", other, extension.Source{Kind: extension.SourceBuiltin}, true) {
		t.Fatal("another extension id must be refused the connector")
	}
	if r.Claim("channel", "feishu", other, extension.Source{Kind: extension.SourceBuiltin}, true) {
		t.Fatal("another extension id must be refused the channel")
	}
	if r.Claim("connectors", "larkcli", m, extension.Source{Kind: extension.SourceBuiltin}, true) {
		t.Fatal("a different connector id must be refused")
	}
	if r.Claim("channel", "app", m, extension.Source{Kind: extension.SourceBuiltin}, true) {
		t.Fatal("a different channel id must be refused")
	}
	if r.Claim("connectors", "larksync", nil, extension.Source{Kind: extension.SourceBuiltin}, true) {
		t.Fatal("a nil manifest must be refused")
	}
	if !r.Matches("connectors", "larksync") || r.Matches("connectors", "other") {
		t.Fatal("Matches must name only the declared connector")
	}
	if !r.Matches("channel", "feishu") || r.Matches("channel", "other") {
		t.Fatal("Matches must name only the declared channel")
	}
}

// Property: the claim is exactly the conjunction of declared point ids and verified provenance.
func TestClaimProperty(t *testing.T) {
	r := testRule()
	rapid.Check(t, func(t *rapid.T) {
		extID := rapid.SampledFrom([]string{"lark", "other", "larkx"}).Draw(t, "extID")
		point := rapid.SampledFrom([]string{"connectors", "channel", "mcp_tools"}).Draw(t, "point")
		id := rapid.SampledFrom([]string{"larksync", "larkcli", "feishu", "app", "ask_user"}).Draw(t, "id")
		kind := rapid.SampledFrom([]string{
			extension.SourceBuiltin, "market", "dir", "upload", "file", "https", "remote", "installed",
		}).Draw(t, "kind")
		official := rapid.Bool().Draw(t, "official")
		src := extension.Source{Kind: kind}
		reserved, knownPoint := r.IDFor(point)
		want := extID == "lark" && knownPoint && id == reserved && VerifiedSource(src, official)
		got := r.Claim(point, id, &extension.Manifest{ID: extID}, src, official)
		if got != want {
			t.Fatalf("Claim(%s/%s ext=%q kind=%q official=%v)=%v want %v", point, id, extID, kind, official, got, want)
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
func TestExtensionProvidesProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		owner := rapid.SampledFrom([]string{"builtin", "extension"}).Draw(t, "owner")
		match := rapid.Bool().Draw(t, "match")
		verified := rapid.Bool().Draw(t, "verified")
		extProvides := ExtensionProvides(owner, match, verified)
		want := owner == "extension" && match && verified
		if extProvides != want {
			t.Fatalf("ExtensionProvides(%q,%v,%v)=%v want %v", owner, match, verified, extProvides, want)
		}
	})
}

// Only the extension named by any capability tenure is kept, while it names one as the owner.
// When the owner cannot be read, no extension may go.
func TestMayRemove(t *testing.T) {
	const back, unknown = "hand_back_first", "owner_unknown"
	records := extension.Permissions{Storage: &extension.StoragePermission{Records: []string{"notes"}}}
	it := extension.Record{ID: "new-name", StorageID: "old-name", Granted: records}
	extTenure := func(id string) []capabilitywire.Tenure {
		return []capabilitywire.Tenure{
			{Owner: capabilitywire.OwnerExtension, Extension: capabilitywire.SuccessorID(id)},
			{Owner: capabilitywire.OwnerBuiltin},
		}
	}
	for _, c := range []struct {
		name   string
		states []capabilitywire.Tenure
		err    error
		want   string
	}{
		{"nobody ever", nil, nil, ""},
		{"the built-in has both", []capabilitywire.Tenure{
			{Owner: capabilitywire.OwnerBuiltin},
			{Owner: capabilitywire.OwnerBuiltin},
		}, nil, ""},
		{"the built-in has it, and an older release left the id", []capabilitywire.Tenure{
			{Owner: capabilitywire.OwnerBuiltin, Extension: "new-name"},
		}, nil, ""},
		{"it has sync", extTenure("new-name"), nil, back},
		{"the one whose public id is its storage key has it", extTenure("old-name"), nil, ""},
		{"another one has it", extTenure("other"), nil, ""},
		{"it has the bot", []capabilitywire.Tenure{{Owner: capabilitywire.OwnerExtension, Extension: "new-name"}}, nil, back},
		{"unreadable", nil, errors.New("no database"), unknown},
		{"unreadable, and it may keep nothing now", nil, errors.New("no database"), unknown},
		{"an extension nobody named", []capabilitywire.Tenure{{Owner: capabilitywire.OwnerExtension, Extension: ""}}, nil, unknown},
	} {
		saved := func(context.Context) ([]capabilitywire.Tenure, error) { return c.states, c.err }
		err := MayRemove(saved)(t.Context(), it)
		var m *i18n.Message
		if (err == nil) != (c.want == "") || err != nil && (!errors.As(err, &m) || !strings.HasSuffix(m.Key, "."+c.want)) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}

// Property: the removal decision is the conjunction over every saved capability tenure, and a read error blocks all.
func TestMayRemoveProperty(t *testing.T) {
	ids := []string{"", "lark", "other"}
	rapid.Check(t, func(rt *rapid.T) {
		states := make([]capabilitywire.Tenure, rapid.IntRange(0, 3).Draw(rt, "n"))
		for i := range states {
			states[i] = capabilitywire.Tenure{
				Owner:     capabilitywire.Owner(rapid.SampledFrom([]string{"builtin", "extension"}).Draw(rt, "owner")),
				Extension: capabilitywire.SuccessorID(rapid.SampledFrom(ids).Draw(rt, "ext")),
			}
		}
		err := MayRemove(func(context.Context) ([]capabilitywire.Tenure, error) { return states, nil })(t.Context(), extension.Record{ID: "lark"})
		wantBlocked := false
		for _, s := range states {
			if s.Owner == capabilitywire.OwnerExtension && (s.Extension == "" || s.Extension == "lark") {
				wantBlocked = true
			}
		}
		if (err != nil) != wantBlocked {
			t.Fatalf("states=%+v err=%v wantBlocked=%v", states, err, wantBlocked)
		}
	})
}
