package inboxread

import (
	"embed"
	"encoding/json"
	"regexp"
	"strings"
	"sync"
)

//go:embed messages
var messages embed.FS

type args map[string]string

var texts = sync.OnceValue(func() map[string]map[string]string {
	out := map[string]map[string]string{}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		raw, err := messages.ReadFile("messages/" + lang + ".json")
		var said map[string]string
		if err == nil {
			err = json.Unmarshal(raw, &said)
		}
		if err != nil {
			panic(err) // embedded at build time
		}
		out[lang] = said
	}
	return out
})

// text is what key says in lang, or in English.
func text(lang, key string, with ...args) string {
	said, ok := texts()[lang][key]
	if !ok {
		said = texts()["en"][key]
	}
	for _, a := range with {
		for name, value := range a {
			said = strings.ReplaceAll(said, "{"+name+"}", value)
		}
	}
	return said
}

// lazyRE compiles its pattern when it is first used, not when the program starts.
type lazyRE func() *regexp.Regexp

func lazy(pattern string) lazyRE {
	return sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(pattern) })
}

func (r lazyRE) MatchString(s string) bool                 { return r().MatchString(s) }
func (r lazyRE) FindStringSubmatch(s string) []string      { return r().FindStringSubmatch(s) }
func (r lazyRE) FindAllString(s string, most int) []string { return r().FindAllString(s, most) }
