package voicetest

import "testing"

func TestHasRunningVoice(t *testing.T) {
	tests := []struct {
		name string
		key  string
		body string
		want bool
	}{
		{
			name: "other_extension_running_while_voice_starting",
			key:  "extensions",
			body: `{"extensions":[{"id":"cache-monitor","kind":"ui","status":"running"},{"id":"voice","kind":"voice","status":"starting"}]}`,
			want: false,
		},
		{
			name: "voice_running_in_extensions",
			key:  "extensions",
			body: `{"extensions":[{"id":"cache-monitor","kind":"ui","status":"running"},{"id":"voice","kind":"voice","status":"running"}]}`,
			want: true,
		},
		{
			name: "wrong_kind",
			key:  "extensions",
			body: `{"extensions":[{"id":"voice","kind":"other","status":"running"}]}`,
			want: false,
		},
		{
			name: "legacy_plugins_key",
			key:  "plugins",
			body: `{"plugins":[{"id":"voice","kind":"voice","status":"running"}]}`,
			want: true,
		},
		{
			name: "mismatched_key",
			key:  "extensions",
			body: `{"plugins":[{"id":"voice","kind":"voice","status":"running"}]}`,
			want: false,
		},
		{
			name: "invalid_json",
			key:  "extensions",
			body: `{not-json`,
			want: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := HasRunningExtension([]byte(tc.body), tc.key, "voice", "voice"); got != tc.want {
				t.Fatalf("HasRunningExtension(%s, %q, voice, voice) = %v, want %v", tc.body, tc.key, got, tc.want)
			}
		})
	}
}
