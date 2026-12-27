package healthtell

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/i18n"
	"pgregory.net/rapid"
)

type claimNoticeTestStore struct {
	*platformtest.MemStore
	authority  string
	hasRecords bool
	readErr    error
}

func (s *claimNoticeTestStore) HealthAuthorityState(context.Context) (string, int64, error) {
	return s.authority, 1, s.readErr
}
func (s *claimNoticeTestStore) HasLegacyHealthRecords(context.Context) (bool, error) {
	return s.hasRecords, nil
}

func newClaimNoticeStore(t *testing.T, authority string, hasRecords bool, sw settings.ModuleSwitch) *claimNoticeTestStore {
	t.Helper()
	st := &claimNoticeTestStore{MemStore: &platformtest.MemStore{}, authority: authority, hasRecords: hasRecords}
	if err := st.PutSetting(t.Context(), db.ModulesSettingKey, sw); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestClaimNoticeDue(t *testing.T) {
	on, off, unset := settings.ModuleSwitch{Enabled: []string{"health"}}, settings.ModuleSwitch{Disabled: []string{"health"}}, settings.ModuleSwitch{Enabled: []string{"recording"}}
	for _, tc := range []struct {
		name      string
		authority string
		sw        settings.ModuleSwitch
		records   bool
		want      bool
	}{
		{"upgraded with Health on", healthhost.AuthorityLegacy, on, false, true},
		{"upgraded with Health on and used", healthhost.AuthorityLegacy, on, true, true},
		{"used, and the upgrade left the switch unset", healthhost.AuthorityLegacy, unset, true, true},
		{"new installation", healthhost.AuthorityLegacy, unset, false, false},
		{"the owner switched Health off", healthhost.AuthorityLegacy, off, false, false},
		{"the owner switched Health off after using it", healthhost.AuthorityLegacy, off, true, false},
		{"claimed", healthhost.AuthorityClaimed, on, true, false},
		{"a claim is under way", healthhost.AuthorityFrozen, on, true, false},
		{"unknown ownership", "", on, true, false},
	} {
		if got := ClaimNoticeDue(tc.authority, tc.sw, tc.records); got != tc.want {
			t.Errorf("%s: due = %t, want %t", tc.name, got, tc.want)
		}
	}
}

// Whatever happens between starts, the owner hears of it at most once, only while it is due, and a failed send or read
// is made up for at a later start.
func TestTellToClaimOnceRapid(t *testing.T) {
	broken := errors.New("synthetic failure")
	rapid.Check(t, func(rt *rapid.T) {
		st := newClaimNoticeStore(t, healthhost.AuthorityLegacy, false, settings.ModuleSwitch{})
		sent := 0
		for range rapid.IntRange(1, 8).Draw(rt, "starts") {
			st.authority = rapid.SampledFrom([]string{healthhost.AuthorityLegacy, healthhost.AuthorityLegacy, healthhost.AuthorityFrozen, healthhost.AuthorityClaimed}).Draw(rt, "authority")
			st.hasRecords = rapid.Bool().Draw(rt, "records")
			choice := rapid.SampledFrom([]string{"on", "off", "unset"}).Draw(rt, "switch")
			sw := settings.ModuleSwitch{}
			switch choice {
			case "on":
				sw.Enabled = []string{"health"}
			case "off":
				sw.Disabled = []string{"health"}
			}
			if err := st.PutSetting(t.Context(), db.ModulesSettingKey, sw); err != nil {
				rt.Fatal(err)
			}
			st.readErr = nil
			if rapid.Bool().Draw(rt, "read fails") {
				st.readErr = broken
			}
			sendFails := rapid.Bool().Draw(rt, "send fails")
			asked := false
			err := tellToClaim(t.Context(), st, i18n.En, func(context.Context, string, string) error {
				asked = true
				if sendFails {
					return broken
				}
				return nil
			})
			want := sent == 0 && st.readErr == nil && st.authority == healthhost.AuthorityLegacy && (choice == "on" || choice == "unset" && st.hasRecords)
			if asked != want {
				rt.Fatalf("asked = %t, want %t (sent %d, %s, switch %s, records %t)", asked, want, sent, st.authority, choice, st.hasRecords)
			}
			if wantErr := sent == 0 && st.readErr != nil || asked && sendFails; (err != nil) != wantErr {
				rt.Fatalf("error = %v, want one: %t", err, wantErr)
			}
			if asked && !sendFails {
				sent++
			}
		}
	})
}

// The words exist in every language, and the link is one a push can carry to the page that installs the extension.
func TestClaimNoticeWordsAndLink(t *testing.T) {
	seen := []string{}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		st := newClaimNoticeStore(t, healthhost.AuthorityLegacy, true, settings.ModuleSwitch{})
		TellToClaim(t.Context(), st, lang, func(_ context.Context, title, body string) error {
			if title == "" || strings.Contains(title+body, "assistant-health.") || !strings.Contains(body, "Health") || slices.Contains(seen, title) {
				t.Errorf("%s: %q %q", lang, title, body)
			}
			seen = append(seen, title)
			return nil
		}, t.Logf)
	}
	if len(seen) != 3 {
		t.Fatalf("told in %d languages", len(seen))
	}
	// The path the clients' shared cases open (spec/fixtures/deep-links/cases.json, "an extension in a market").
	if link := ClaimNoticeLink(); !assistantwire.PushLinkOK(link) || link != "/settings/integrations/-market/4d009a497c/health" {
		t.Fatalf("link = %q", link)
	}
}

// A store without Health's tables (an embedder's, a test's) is left alone.
func TestTellToClaimWithoutHealthStore(t *testing.T) {
	if err := tellToClaim(t.Context(), &platformtest.MemStore{}, i18n.En, func(context.Context, string, string) error {
		t.Error("told")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
