package main

import (
	"embed"
	"encoding/json"
	"os"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
)

//go:embed assets/ui-*.json
var uiFiles embed.FS

var uiLabels = map[string]map[string]string{"en": readLabels("en"), "ja": readLabels("ja")}

func readLabels(lang string) map[string]string {
	data, err := uiFiles.ReadFile("assets/ui-" + lang + ".json")
	if err != nil {
		panic(err)
	}
	var labels map[string]string
	if err := json.Unmarshal(data, &labels); err != nil {
		panic(err)
	}
	return labels
}

// Translate only fixed labels. Never rewrite message text or case evidence.
func uiText(r *ext.UIRequest, label string) string {
	if r == nil {
		return label
	}
	return localizedLabel(r.Locale, label)
}

// A Feishu group has no Persona UI request locale.
func cardText(label string) string {
	return localizedLabel(os.Getenv("FEISHU_ONCALL_CARD_LANGUAGE"), label)
}

func localizedLabel(locale, label string) string {
	lang, _, _ := strings.Cut(strings.ToLower(locale), "-")
	if text := uiLabels[lang][label]; text != "" {
		return text
	}
	return label
}
