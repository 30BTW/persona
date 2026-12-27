package kb

import "testing"

func TestAutomatedFeed(t *testing.T) {
	for _, tc := range []struct {
		name string
		chat Chat
		want bool
	}{
		{"a bot", Chat{Kind: "bot", Mine: true}, true},
		{"a one-to-one chat its source calls a bot's", Chat{Kind: "dm", Rule: "bot+muted", Mine: true}, true},
		{"a system chat", Chat{Kind: "system"}, true},
		{"an official account", Chat{Kind: "official"}, true},
		{"an official account the owner writes to", Chat{Kind: "official", Mine: true}, false},
		{"one-way notices", Chat{Kind: "dm", Rule: "dm", Tagging: Tagging{Importance: "P3"}}, true},
		{"a person nobody tagged yet", Chat{Kind: "dm", Rule: "dm"}, false},
		{"a person not answered yet", Chat{Kind: "dm", Tagging: Tagging{Importance: "P1"}}, false},
		{"a minor chat the owner takes part in", Chat{Kind: "dm", Mine: true, Tagging: Tagging{Importance: "P3"}}, false},
		{"a quiet group", Chat{Kind: "group", Tagging: Tagging{Importance: "P3"}}, false},
		{"promotional mail", Chat{Kind: "mail", SourceID: "in-jo@example.com", Tagging: Tagging{Importance: "P3"}}, true},
		{"a person's mail", Chat{Kind: "mail", SourceID: "in-jo@example.com"}, false},
		{"automated mail", Chat{Kind: "mail", SourceID: "in-no-reply@example.com"}, true},
		{"a pull request", Chat{Kind: "pr", Tagging: Tagging{Importance: "P3"}}, false},
	} {
		if got := AutomatedFeed(&tc.chat); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
