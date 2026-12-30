//go:build !persona_without_voice && !persona_core_only

package all

import (
	"context"
	"encoding/json"
	"log"
	"net/http"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modules/voice"
)

// The voice module: its program (`personad voice`) and what the extension host needs of its extension.
func init() {
	modules = append(modules, voice.Module{})
	builtinext.AddProgram(voice.Module{}.Info().ID, "voice", `the built-in voice extension: the hub runs it (hub.json extensions, docs/extensions/extensions.md "Built-in voice extension")`,
		func(ctx context.Context, _ string) error { return voice.Run(ctx) })
	dialect, labels := voiceDialectField()
	builtinext.ProvideVoice(voice.Module{}.Info().ID, builtinext.Voice{
		TranscriptionContribution: voice.TranscriptionContribution,
		GatewayProvider: func(config json.RawMessage, name, key string) (json.RawMessage, bool) {
			prov, ok := voice.GatewayProviderFromConfig(config, name, key)
			if !ok {
				return nil, false
			}
			b, _ := json.Marshal(prov)
			return b, true
		},
		VolcProvider: func(name, key string) (json.RawMessage, bool) {
			prov, ok := voice.VolcProvider(name, key)
			if !ok {
				return nil, false
			}
			b, _ := json.Marshal(prov)
			return b, true
		},
		DialectProperty: dialect,
		DialectLabels:   labels,
		State: func(s builtinext.VoiceSources) (string, []string, error) {
			return voice.State(voice.Sources(s))
		},
		Handoff: func(s builtinext.VoiceSources, target *extension.Manifest) ([]string, error) {
			return voice.Handoff(voice.Sources(s), func(options json.RawMessage) bool {
				if target == nil {
					return true
				}
				schema, err := extension.ParseSchema(target.Configuration)
				return err == nil && schema.CheckPartial(options) == nil
			})
		},
		HandoffNotice: "hub-voice_extension.switch_notice",
		Handler: func(config json.RawMessage, hubURL, hubToken string, logger *log.Logger) (http.Handler, error) {
			cfg, err := voice.Merge(voice.Sources{HubJSON: config})
			if err != nil {
				return nil, err
			}
			return voice.New(cfg, hubURL, hubToken, logger).Handler(), nil
		},
		ShortenTranscriptionWaits: voice.ShortenTranscriptionWaits,
	})
}

// voiceDialectField declares the fixed form's protocols in display order.
func voiceDialectField() (string, map[i18n.Lang]map[string]string) {
	labels := map[i18n.Lang]map[string]string{i18n.ZhHans: {}, i18n.Ja: {}}
	var options []map[string]string
	for _, id := range []string{voice.DialectLive, voice.DialectCodex, voice.DialectRealtime, voice.DialectPipeline, voice.DialectVolc} {
		key := "hub-voice_extension.cfg_dialect_choice_" + id
		options = append(options, map[string]string{"const": id, "title": i18n.T(i18n.En, key)})
		for lang, titles := range labels {
			titles[id] = i18n.T(lang, key)
		}
	}
	raw, _ := json.Marshal(map[string]any{
		"type": "string", "title": i18n.T(i18n.En, "hub-voice_extension.cfg_dialect_title"),
		"description": i18n.T(i18n.En, "hub-voice_extension.cfg_dialect_description"),
		"oneOf":       options, "default": voice.DialectLive,
	})
	return `"dialect":` + string(raw) + ",", labels
}
