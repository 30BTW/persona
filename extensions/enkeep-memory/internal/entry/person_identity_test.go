package entry

import "testing"

func TestLegacyAutomatedPersonIdentity(t *testing.T) {
	for _, tc := range []struct {
		label, id, name string
		automated       bool
	}{
		{"mailer label", "opaque", " MAILER ", true},
		{"daemon label", "opaque", "Daemon", true},
		{"bounce sender label", "opaque", "Mailer Daemon", true},
		{"bare assistant label", "opaque", "助手", true},
		{"AI assistant label", "opaque", "AI 助手", true},
		{"bounce sender header", "opaque", "Mailer Daemon <mailer-daemon@example.com>", true},
		{"bounce account with a human display name", "person:mail-mailer-daemon@example.com", "Sample Person", true},
		{"daemon graph reference", "people/mail-daemon@example.com", "Sample Person", true},
		{"mailer plus address", "mail-mailer+reports@example.com", "Sample Person", true},
		{"mailer surname", "mail-sample.mailer@example.com", "Sample Mailer", false},
		{"daemon surname", "mail-sample-daemon@example.com", "Sample Daemon", false},
		{"mailer in domain", "mail-sample@mailer.example.com", "Sample Person", false},
		{"named assistant", "opaque", "样例甲助手", false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if got := IsAutomatedPerson(tc.id, tc.name); got != tc.automated {
				t.Errorf("IsAutomatedPerson(%q, %q) = %t, want %t", tc.id, tc.name, got, tc.automated)
			}
			c := &Contact{Person: tc.id, Name: tc.name, PortraitTier: PortraitTierFocus, Manual: "added"}
			if got := IsFocusContact(c); got != !tc.automated {
				t.Errorf("IsFocusContact(%q, %q) = %t, want %t", tc.id, tc.name, got, !tc.automated)
			}
		})
	}
}
