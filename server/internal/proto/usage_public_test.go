package proto

import (
	"strings"
	"testing"
)

func TestPublicUsageSourceHidesItsID(t *testing.T) {
	seen := map[string]string{}
	for _, id := range []string{"src-1", "src-2", "extension:example-usage/team_pool", "extension:example-usage/other"} {
		token := PublicUsageSource(id)
		if token != PublicUsageSource(id) || seen[token] != "" {
			t.Errorf("%s: %s is not its own stable token (also %q)", id, token, seen[token])
		}
		seen[token] = id
		for _, part := range strings.FieldsFunc(id, func(r rune) bool { return r == ':' || r == '/' }) {
			if strings.Contains(token, part) {
				t.Errorf("%s: %s gives %q away", id, token, part)
			}
		}
	}
	if PublicUsageSource("") != "" {
		t.Error("no source has a token")
	}
}

func TestPublicModelNameKeepsNamesOnly(t *testing.T) {
	for in, want := range map[string]string{
		" claude-opus-5-6 ":                       "claude-opus-5-6",
		"Claude and GPT models":                   "Claude and GPT models",
		"example-lab/model-v3.1":                  "example-lab/model-v3.1",
		"example.claude-sonnet-v2:0":              "example.claude-sonnet-v2:0",
		"model:8b":                                "model:8b",
		"claude-3-5-sonnet@20240620":              "claude-3-5-sonnet@20240620",
		"@cf/example/model-3.1":                   "@cf/example/model-3.1",
		"gateway.example.com/claude-opus":         "claude-opus",
		"192.0.2.7:8080/team/claude-opus":         "team/claude-opus",
		"https://gateway.example.com/opus":        "",
		"extension:example-usage/team_pool":       "",
		"pool of Extension:example-usage/team":    "",
		"me@example.com":                          "",
		"claude-opus-4-6":                         "claude-opus-4-6",
		"gpt-5.4":                                 "gpt-5.4",
		"opus":                                    "opus",
		"example.claude-v2:1":                     "example.claude-v2:1",
		"192.0.2.7":                               "",
		"192.0.2.7:8080":                          "",
		"192.0.2.7:7":                             "",
		"[2001:db8::7]:7":                         "",
		"claude-v2:1":                             "claude-v2:1",
		"2001:db8::7":                             "",
		"[2001:db8::7]":                           "",
		"[2001:db8::7]:8443":                      "",
		"::ffff:192.0.2.7":                        "",
		"fe80::7%eth0":                            "",
		"localhost:80":                            "",
		"gateway:8080":                            "",
		"gateway.example.com:443":                 "",
		"https://192.0.2.7:8080":                  "",
		"[2001:db8::7]:8443/claude-opus-4-6":      "claude-opus-4-6",
		"/srv/models/opus.bin":                    "",
		`C:\models\opus.bin`:                      "",
		"~/models/opus":                           "",
		"two\nlines":                              "",
		strings.Repeat("a", maxPublicModelName):   strings.Repeat("a", maxPublicModelName),
		strings.Repeat("a", maxPublicModelName+1): "",
		"": "",
	} {
		if got := PublicModelName(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
