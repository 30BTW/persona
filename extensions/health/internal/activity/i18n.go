package activity

import (
	"embed"
	"encoding/json"
	"strings"
)

//go:embed locales/*.json
var localeFiles embed.FS

var messages = loadMessages()

func loadMessages() map[string]map[string]string {
	result := make(map[string]map[string]string)
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		raw, err := localeFiles.ReadFile("locales/" + lang + ".json")
		if err != nil {
			panic(err)
		}
		var locale map[string]string
		if err := json.Unmarshal(raw, &locale); err != nil {
			panic(err)
		}
		result[lang] = locale
	}
	return result
}

func tr(lang, key string, args ...string) string {
	message := messages[lang][key]
	if message == "" {
		message = messages["en"][key]
	}
	for i := 0; i < len(args); i += 2 {
		message = strings.ReplaceAll(message, "{"+args[i]+"}", args[i+1])
	}
	return message
}
