package record

import (
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

const testKindDM = "dm"

// mediumProfile is a frozen item shape. want is the rule written down before
// the property test runs: an explicit channel or kind is authoritative, and
// only a row with no medium evidence falls back to the historical source name.
type mediumProfile struct {
	name    string
	source  string
	kind    string
	channel string // "" means no connector channel
	mail    bool
	want    bool
}

var mediumProfiles = []mediumProfile{
	{"current mail", "mail", KindMail, "", true, true},
	{"renamed mail source", "mail-renamed", KindMail, "", true, true},
	{"mail source with explicit chat kind", "mail", testKindDM, "", false, false},
	{"chat source with mail kind", "chat", KindMail, "", false, true},
	{"new source without medium", "newsletter", "", "", false, false},
	{"legacy source-only mail", "mail", "", "", false, true},
	{"chat direct channel", "chat", testKindDM, string(connectorwire.ChannelDirect), false, false},
	{"mail source with explicit other channel", "mail", "", string(connectorwire.ChannelOther), false, false},
	{"chat source with mail channel", "chat", "", string(connectorwire.ChannelMail), false, true},
	{"mail channel and payload", "mail", "", string(connectorwire.ChannelMail), true, true},
	{"lark group", "larkcli", KindGroup, "", false, false},
	{"mail payload without kind", "mail", "", "", true, true},
	{"anonymous item", "", "", "", false, false},
}

// specMedium is the independently written oracle for mailMedium.
func specMedium(it *InboxItem) bool {
	if it.Connector != nil && it.Connector.Channel != nil && it.Connector.Channel.Kind != "" {
		return it.Connector.Channel.Kind == connectorwire.ChannelMail
	}
	if it.Kind != "" {
		return it.Kind == KindMail
	}
	if it.Mail != nil {
		return true
	}
	return it.Source == "mail"
}

// specReceived is the independently written oracle for ReceivedMail.
func specReceived(it *InboxItem, e *InboxChainEntry) bool {
	if e.Via != "" {
		// An entry this item received itself follows the item's medium; an
		// imported member keeps its own Via for the old-source distinction.
		if e.Via == it.Source {
			return specMedium(it)
		}
		return e.Via == "mail"
	}
	if l := e.Link; l != nil && l.Type == LinkSource && (l.UID != 0 || l.Position != "" || l.URL != "") {
		return l.UID != 0
	}
	return specMedium(it)
}

func specPreviewFromMail(it *InboxItem) bool {
	for i := range it.Chain {
		e := &it.Chain[i]
		if e.Kind == ChainReceived && !e.At.IsZero() && e.At.Equal(it.UpdatedAt) {
			return specReceived(it, e)
		}
	}
	return specMedium(it)
}

func rapidItem(p mediumProfile, id string) *InboxItem {
	it := &InboxItem{ID: id, Source: p.source, Kind: p.kind}
	if p.channel != "" {
		it.Connector = &assistantwire.InboxConnector{Channel: &connectorwire.ThingChannel{Kind: connectorwire.ThingChannelKind(p.channel)}}
	}
	if p.mail {
		it.Mail = &InboxMail{UIDs: []uint32{1}}
	}
	return it
}

func rapidEntry(via string, link *InboxChainLink, at time.Time) *InboxChainEntry {
	return &InboxChainEntry{Kind: ChainReceived, Via: via, Link: link, At: at}
}

// TestReceivedMailMediumRapid generates source renames, opposite media,
// missing Via, old UID/position links, timestamps and manual merge order.
// Every expectation comes from the frozen profiles and the written rules,
// never from the functions under test.
func TestReceivedMailMediumRapid(t *testing.T) {
	at := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	other := at.Add(-time.Minute)
	rapid.Check(t, func(rt *rapid.T) {
		p := rapid.SampledFrom(mediumProfiles).Draw(rt, "profile")
		it := rapidItem(p, "item")
		if got := it.mailMedium(); got != p.want {
			rt.Fatalf("profile %q: mailMedium=%v, want %v", p.name, got, p.want)
		}

		via := rapid.SampledFrom([]string{"", p.source, "mail", "chat", "newsletter"}).Draw(rt, "via")
		linkKind := rapid.SampledFrom([]string{"none", "uid", "position", "url"}).Draw(rt, "link")
		var link *InboxChainLink
		switch linkKind {
		case "uid":
			link = &InboxChainLink{Type: LinkSource, UID: 8}
		case "position":
			link = &InboxChainLink{Type: LinkSource, Position: "123"}
		case "url":
			link = &InboxChainLink{Type: LinkSource, URL: "https://example.com/thread"}
		}
		entryAt := rapid.SampledFrom([]time.Time{at, other, time.Time{}}).Draw(rt, "at")
		e := rapidEntry(via, link, entryAt)
		wantReceived := specReceived(it, e)
		if got := it.ReceivedMail(e); got != wantReceived {
			rt.Fatalf("profile %q via=%q link=%s zeroAt=%v: ReceivedMail=%v, want %v",
				p.name, via, linkKind, entryAt.IsZero(), got, wantReceived)
		}

		// SourcePreviewFromMail matches the received entry at UpdatedAt; with
		// no matching entry the item medium is used.
		it.UpdatedAt = at
		it.Chain = []InboxChainEntry{*e}
		if got := it.SourcePreviewFromMail(); got != specPreviewFromMail(it) {
			rt.Fatalf("profile %q preview at=%s: got %v, want %v",
				p.name, entryAt.Format(time.RFC3339), got, specPreviewFromMail(it))
		}
		it.UpdatedAt = other.Add(-time.Hour)
		if got := it.SourcePreviewFromMail(); got != p.want {
			rt.Fatalf("profile %q preview without matching time: got %v, want %v", p.name, got, p.want)
		}

		// Manual merge order changes only the member listing order, never each
		// member's own medium flag.
		mailMember := rapidItem(mediumProfiles[0], "mail:member")
		mailMember.UpdatedAt = at
		mailMember.Chain = []InboxChainEntry{*rapidEntry("mail", nil, at)}
		newsMember := rapidItem(mediumProfiles[4], "news:member")
		newsMember.UpdatedAt = at
		newsMember.Chain = []InboxChainEntry{*rapidEntry("newsletter", nil, at)}
		mailContext := "MAILBODY\n--=_m\nContent-Type: text/plain; charset=x-mail\n\nMAILACT"
		newsContext := "CHATBODY\n--=_c\nContent-Type: text/plain; charset=x-chat\n\nCHATACT"
		mailMember.Context = mailContext
		newsMember.Context = newsContext
		survivor := rapidItem(mediumProfiles[10], "chat:survivor") // explicit non-mail kind
		survivor.UpdatedAt = at
		survivor.Chain = []InboxChainEntry{*rapidEntry(survivor.Source, nil, at)}
		members := map[string]*InboxItem{mailMember.ID: mailMember, newsMember.ID: newsMember}
		order := rapid.Bool().Draw(rt, "merge order")
		if order {
			survivor.MergedFrom = []assistantwire.InboxMergeRef{
				{ID: newsMember.ID, Source: newsMember.Source},
				{ID: mailMember.ID, Source: mailMember.Source},
			}
		} else {
			survivor.MergedFrom = []assistantwire.InboxMergeRef{
				{ID: mailMember.ID, Source: mailMember.Source},
				{ID: newsMember.ID, Source: newsMember.Source},
			}
		}
		parts := []string{"SURVIVOR GAP"}
		for _, ref := range survivor.MergedFrom {
			parts = append(parts, members[ref.ID].Context)
		}
		survivor.Context = strings.Join(parts, "\n\n")
		got := survivor.ReadContext(members)
		if !strings.Contains(got, "MAILBODY") || strings.Contains(got, "x-mail") || strings.Contains(got, "MAILACT") {
			rt.Fatalf("mail member segment not cleaned in merge order %v:\n%s", order, got)
		}
		if !strings.Contains(got, newsContext) {
			rt.Fatalf("unverified new-source member must stay verbatim in merge order %v:\n%s", order, got)
		}
	})

	// Fixed historical link/Via cases.
	legacy := &InboxItem{Source: "mail"}
	if !legacy.ReceivedMail(rapidEntry("", &InboxChainLink{Type: LinkSource, UID: 8}, at)) {
		t.Fatal("old UID link must identify mail")
	}
	if legacy.ReceivedMail(rapidEntry("", &InboxChainLink{Type: LinkSource, Position: "123"}, at)) {
		t.Fatal("chat position must not identify mail")
	}
	if legacy.ReceivedMail(rapidEntry("", &InboxChainLink{Type: LinkSource, URL: "https://example.com"}, at)) {
		t.Fatal("URL only identifies another source")
	}
	newSource := &InboxItem{Source: "newsletter"}
	if newSource.ReceivedMail(rapidEntry("", nil, at)) {
		t.Fatal("new source without medium must not fall back to mail")
	}

	// A merged member's Via is authoritative on a non-mail survivor; the
	// survivor's own Kind must not override it.
	chatSurvivor := &InboxItem{ID: "chat:survivor", Source: "chat", Kind: testKindDM}
	copiedMail := rapidEntry("mail", nil, at)
	if !chatSurvivor.ReceivedMail(copiedMail) {
		t.Fatal("survivor chat kind must not override the merged mail member's Via")
	}

	// Explicit mail medium keeps the same result after a source rename.
	renamedMail := rapidItem(mediumProfiles[1], "mail:renamed")
	renamedMail.UpdatedAt = at
	renamedMail.Chain = []InboxChainEntry{*rapidEntry("mail-renamed", nil, at)}
	if !renamedMail.SourcePreviewFromMail() {
		t.Fatal("explicit mail medium must survive a source rename")
	}
}
