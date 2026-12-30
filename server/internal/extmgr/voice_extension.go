package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// The built-in voice extension, `personad voice` (docs/extensions/extensions.md "Built-in voice extension", docs/assistant/voice.md
// "Configurable GPT-Live upstream"): a built-in extension with a settings form and a secret key, so its realtime
// service can be set from the apps. hub.json's first entry of it is taken over under its own id (its upstreams stay,
// and come first); without one the extension is there, switched off, as "voice".
//
// The extension comes with its module (internal/modules/voice), which provides what the host needs of it through
// internal/builtinext; in a build without the module (persona_without_voice) there is no such extension, and a
// hub.json entry running `personad voice` stays an extension of hub.json's like any other.

// voiceExtensionID is its id when hub.json has no entry of it.
const voiceExtensionID = "voice"

// deepSeekSpeechID is the built-in DeepSeek Speech extension whose settings and key give the voice extension its
// DeepSeek pipeline upstream.
const deepSeekSpeechID = "deepseek-speech"

// voiceSecretKey is the secret holding the settings' upstream's key, sent to it as Authorization: Bearer.
const voiceSecretKey = "key"

// voiceSTTSecretKey is the optional secret holding the pipeline STT endpoint's key, sent only to stt_url as Authorization: Bearer.
const voiceSTTSecretKey = "stt_key"

// voiceTTSSecretKey is the optional secret holding the streaming TTS endpoint's key, sent only to tts_url as Authorization: Bearer.
// Neither key goes with its address: changing or clearing url, stt_url or tts_url keeps it until the owner clears it (#28946);
// with no address the key is unused.
const voiceTTSSecretKey = "tts_key"

// The avatar stage's secrets (#29340, docs/assistant/voice.md "Avatar"): the avatar service's optional key, sent only
// to avatar_url, and the LiveKit server's API key and secret, which only sign tokens on the hub's machine and are never
// sent anywhere.
const (
	voiceAvatarSecretKey       = "avatar_key"
	voiceAvatarRoomKeySecret   = "avatar_room_api_key"
	voiceAvatarRoomSecretValue = "avatar_room_api_secret"
)

// voiceAvatarSecrets are the avatar's secrets, in the order the settings page lists them.
var voiceAvatarSecrets = []string{voiceAvatarSecretKey, voiceAvatarRoomKeySecret, voiceAvatarRoomSecretValue}

// voiceBasePropertiesSchema are the settings form's upstream and archive fields (kept in order before the TTS
// fields) as the canonical English schema; voiceTranslations supplies zh-Hans/ja text. One upstream (models
// custom/<model>) and how the model talks. ssh, key_file, key_command, an explicit tools and more upstreams are
// hub.json's only: key_command runs a command on the hub's machine. The form's upstream declares the function tools
// on its own (the extension's Provider.Tools unset, #1420).
func voiceBasePropertiesSchema() string {
	ct := func(key string) string { return i18n.T(i18n.En, "hub-voice_extension.cfg_"+key) }
	q := jsonString
	voice, _ := builtinext.VoiceExtension(moduleswitch.Set{})
	return `"url": {"type": "string", "title": ` + q(ct("url_title")) + `, "description": ` + q(ct("url_description")) + `, "pattern": "^(?:wss?|https?)://[^/?#\\s]+"},` +
		`"name": {"type": "string", "title": ` + q(ct("name_title")) + `, "description": ` + q(ct("name_description")) + `, "default": "GPT-Live"},` +
		voice.DialectProperty +
		`"models": {"type": "array", "title": ` + q(ct("models_title")) + `, "description": ` + q(ct("models_description")) + `, "items": {"type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$"}, "uniqueItems": true},` +
		`"default_model": {"type": "string", "title": ` + q(ct("default_model_title")) + `, "pattern": "^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$"},` +
		`"input_rate": {"type": "integer", "title": ` + q(ct("input_rate_title")) + `, "description": ` + q(ct("input_rate_description")) + `, "enum": [16000, 24000]},` +
		`"owner": {"type": "string", "title": ` + q(ct("owner_title")) + `},` +
		`"notes": {"type": "string", "title": ` + q(ct("notes_title")) + `},` +
		`"archive_machine": {"type": "string", "format": "machine", "title": ` + q(ct("archive_machine_title")) + `, "description": ` + q(ct("archive_machine_description")) + `},` +
		`"archive_dir": {"type": "string", "title": ` + q(ct("archive_dir_title")) + `, "description": ` + q(ct("archive_dir_description")) + `, "pattern": "^(~/|/)"}`
}

// voiceConfigSchema builds the built-in voice extension's settings form schema, appending the localized STT and TTS
// endpoint properties in fixed order (#17843, #32085).
func voiceConfigSchema() json.RawMessage {
	t := func(key string) string { return i18n.T(i18n.En, "hub-voice_extension.manifest_"+key) }
	// The fixed fields that migrate into recognition and synthesis entries have
	// identical constraints. No default format may override a hub.json selection.
	field := func(name, kind string, spec map[string]any) string {
		spec["type"] = kind
		spec["title"] = t(name + "_title")
		spec["description"] = t(name + "_description")
		raw, _ := json.Marshal(spec)
		return `,"` + name + `":` + string(raw)
	}
	speech := func(prefix string) string {
		return field(prefix+"_url", "string", map[string]any{"pattern": `^https?://[^/?#@\s]+(/[^?#\s]*)?$`}) +
			field(prefix+"_model", "string", map[string]any{"maxLength": 128, "pattern": `^\S+$`}) +
			field(prefix+"_format", "string", map[string]any{"enum": []string{"openai", "deepseek"}, "section": "advanced"})
	}
	return json.RawMessage(`{"type":"object","properties":{` + voiceBasePropertiesSchema() +
		field("chat_headers", "string", map[string]any{"format": "http-headers", "section": "advanced", "maxLength": 4096}) +
		field("chat_extra", "string", map[string]any{"section": "advanced", "maxLength": 4096}) +
		speech("stt") + speech("tts") +
		field("tts_default_voice", "string", map[string]any{"pattern": `^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`}) +
		field("tts_sample_rate", "integer", map[string]any{"minimum": 8000, "maximum": 48000}) +
		field("tts_send_language", "boolean", map[string]any{"default": true}) +
		voiceAvatarPropertiesSchema() + `}}`)
}

// voiceAvatarPropertiesSchema are the avatar stage's form fields (#29340), after the TTS fields, as the canonical
// English schema (voiceTranslations has zh-Hans and ja). Each is optional: without avatar_url a call has no avatar.
func voiceAvatarPropertiesSchema() string {
	t := func(key string) string { return i18n.T(i18n.En, "hub-voice_extension.manifest_avatar_"+key) }
	type field = map[string]any
	out := ""
	for _, f := range []struct {
		name string
		spec field
	}{
		{"avatar_url", field{"type": "string", "title": t("url_title"), "description": t("url_description"),
			"pattern": `^https?://[^/?#@\s]+(/[^?#\s]*)?$`}},
		{"avatar_dialect", field{"type": "string", "title": t("dialect_title"), "description": t("dialect_description"),
			"oneOf": []field{{"const": "generic", "title": t("dialect_choice_generic")}}, "default": "generic"}},
		{"avatar_id", field{"type": "string", "title": t("id_title"), "description": t("id_description"),
			"pattern": `^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`}},
		{"avatar_room_url", field{"type": "string", "title": t("room_url_title"), "description": t("room_url_description"),
			"pattern": `^wss?://[^/?#@\s]+(/[^?#\s]*)?$`}},
		{"avatar_video", field{"type": "string", "title": t("video_title"), "description": t("video_description"),
			"pattern": `^[0-9]{3,4}(x[0-9]{3,4})?@[0-9]{1,2}$`}},
		// Hybrid listening (#33626): off by default, as it bills one more session by wall-clock time; only the models
		// listed as verified silent open it.
		{"avatar_listen", field{"type": "boolean", "title": t("listen_title"), "description": t("listen_description"), "default": false}},
		{"avatar_listen_models", field{"type": "array", "title": t("listen_models_title"), "description": t("listen_models_description"),
			"items": field{"type": "string", "pattern": `^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,159}$`}, "uniqueItems": true, "maxItems": 16}},
	} {
		b, _ := json.Marshal(f.spec)
		out += `,"` + f.name + `":` + string(b)
	}
	return out
}

// voiceTranslations translates the manifest's name and description and the localized manifest fields (TTS settings
// and tts_key) into zh-Hans and ja; English lives in voiceManifest itself. When the hub.json entry names the
// extension itself (an owner-chosen name), the caller clears the translated Name so that name wins in every
// language instead of being replaced by the localized default.
func voiceTranslations() extension.Translations {
	voice, _ := builtinext.VoiceExtension(moduleswitch.Set{})
	out := extension.Translations{}
	for _, l := range []i18n.Lang{i18n.ZhHans, i18n.Ja} {
		t := func(key string) string { return i18n.T(l, "hub-voice_extension.manifest_"+key) }
		ct := func(key string) string { return i18n.T(l, "hub-voice_extension.cfg_"+key) }
		out[l] = &extension.Translation{
			Name:        t("name"),
			Description: t("description"),
			Configuration: map[string]*extension.FieldText{
				"url":                  {Title: ct("url_title"), Description: ct("url_description")},
				"name":                 {Title: ct("name_title"), Description: ct("name_description")},
				"dialect":              {Title: ct("dialect_title"), Description: ct("dialect_description"), Choices: maps.Clone(voice.DialectLabels[l])},
				"chat_headers":         {Title: t("chat_headers_title"), Description: t("chat_headers_description")},
				"chat_extra":           {Title: t("chat_extra_title"), Description: t("chat_extra_description")},
				"models":               {Title: ct("models_title"), Description: ct("models_description")},
				"default_model":        {Title: ct("default_model_title")},
				"input_rate":           {Title: ct("input_rate_title"), Description: ct("input_rate_description")},
				"owner":                {Title: ct("owner_title")},
				"notes":                {Title: ct("notes_title")},
				"archive_machine":      {Title: ct("archive_machine_title"), Description: ct("archive_machine_description")},
				"archive_dir":          {Title: ct("archive_dir_title"), Description: ct("archive_dir_description")},
				"stt_url":              {Title: t("stt_url_title"), Description: t("stt_url_description")},
				"stt_model":            {Title: t("stt_model_title"), Description: t("stt_model_description")},
				"stt_format":           {Title: t("stt_format_title"), Description: t("stt_format_description")},
				"tts_url":              {Title: t("tts_url_title"), Description: t("tts_url_description")},
				"tts_model":            {Title: t("tts_model_title"), Description: t("tts_model_description")},
				"tts_format":           {Title: t("tts_format_title"), Description: t("tts_format_description")},
				"tts_default_voice":    {Title: t("tts_default_voice_title"), Description: t("tts_default_voice_description")},
				"tts_sample_rate":      {Title: t("tts_sample_rate_title"), Description: t("tts_sample_rate_description")},
				"tts_send_language":    {Title: t("tts_send_language_title"), Description: t("tts_send_language_description")},
				"avatar_url":           {Title: t("avatar_url_title"), Description: t("avatar_url_description")},
				"avatar_dialect":       {Title: t("avatar_dialect_title"), Description: t("avatar_dialect_description"), Choices: map[string]string{"generic": t("avatar_dialect_choice_generic")}},
				"avatar_id":            {Title: t("avatar_id_title"), Description: t("avatar_id_description")},
				"avatar_room_url":      {Title: t("avatar_room_url_title"), Description: t("avatar_room_url_description")},
				"avatar_video":         {Title: t("avatar_video_title"), Description: t("avatar_video_description")},
				"avatar_listen":        {Title: t("avatar_listen_title"), Description: t("avatar_listen_description")},
				"avatar_listen_models": {Title: t("avatar_listen_models_title"), Description: t("avatar_listen_models_description")},
			},
			Secrets: map[string]*extension.SecretText{
				voiceSecretKey:             {Title: "API Key", Description: ct("key_description")},
				voiceSTTSecretKey:          {Title: t("stt_key_title"), Description: t("stt_key_description")},
				voiceTTSSecretKey:          {Title: t("tts_key_title"), Description: t("tts_key_description")},
				voiceAvatarSecretKey:       {Title: t("avatar_key_title"), Description: t("avatar_key_description")},
				voiceAvatarRoomKeySecret:   {Title: t("avatar_room_api_key_title"), Description: t("avatar_room_api_key_description")},
				voiceAvatarRoomSecretValue: {Title: t("avatar_room_api_secret_title"), Description: t("avatar_room_api_secret_description")},
			},
		}
	}
	return out
}

// voiceManifest is the built-in voice extension under id. name is the hub.json entry's owner-chosen name when the
// entry has one; otherwise the manifest carries the English canonical default and voiceTranslations localizes it
// (zh-Hans keeps the original Chinese default). The voice contribution item keeps the same name the voice surfaces
// have always used (the Chinese default when no owner name is given).
func voiceManifest(h *Manager, voice builtinext.Voice, id, name string) *extension.Manifest {
	itemName := name
	if itemName == "" {
		itemName = "实时语音" // i18n-ignore: the voice contribution's own display name in the voice surfaces; the Integrations list name is localized via L10n
	}
	items, _ := json.Marshal([]extension.VoiceItem{{ID: id, Name: itemName}})
	// Meeting transcription on the hub (docs/assistant/meeting-minutes.md "The built-in adapter"), with the same
	// upstream and key: the manager dials it, never the apps.
	transcription, _ := json.Marshal([]extension.TranscriptionItem{{ID: voice.TranscriptionContribution, Name: "GPT-Live"}})
	t := func(key string) string { return i18n.T(i18n.En, "hub-voice_extension.manifest_"+key) }
	manifestName := name
	if manifestName == "" {
		manifestName = i18n.T(i18n.En, "hub-voice_extension.manifest_name")
	}
	return &extension.Manifest{ManifestVersion: extension.ManifestVersion, ID: id, Name: manifestName, Version: h.version,
		Description:      i18n.T(i18n.En, "hub-voice_extension.manifest_description"),
		Engines:          extension.Engines{ExtensionProtocol: extension.Protocol},
		Runtime:          &extension.Runtime{Command: extension.Command{Path: "personad"}, Args: []string{"voice"}, RPC: "none", HTTP: true},
		ActivationEvents: []string{extension.OnStartup}, Permissions: extension.Permissions{HubAPI: true},
		Contributes:   map[string]json.RawMessage{"voice": items, transcriptionPoint: transcription},
		Configuration: voiceConfigSchema(),
		Secrets: append([]extension.SecretSpec{
			{Name: voiceSecretKey, Title: "API Key", Description: i18n.T(i18n.En, "hub-voice_extension.cfg_key_description")},
			{Name: voiceSTTSecretKey, Title: t("stt_key_title"), Description: t("stt_key_description")},
			{Name: voiceTTSSecretKey, Title: t("tts_key_title"), Description: t("tts_key_description")},
		}, voiceAvatarSecretSpecs(t)...)}
}

// voiceAvatarSecretSpecs are the avatar's secrets as the manifest declares them (t: the English text of a key).
func voiceAvatarSecretSpecs(t func(string) string) []extension.SecretSpec {
	out := make([]extension.SecretSpec, 0, len(voiceAvatarSecrets))
	for _, name := range voiceAvatarSecrets {
		out = append(out, extension.SecretSpec{Name: name, Title: t(name + "_title"), Description: t(name + "_description")})
	}
	return out
}

// takesOverVoice says whether a hub.json entry runs `personad voice`: its first such entry becomes the built-in
// extension. Any other program (a node script) stays a hub.json extension.
func takesOverVoice(s moduleswitch.Set, c ExtensionConfig) bool {
	if _, ok := builtinext.VoiceExtension(s); !ok { // the module is not in this build
		return false
	}
	return (c.Kind == "" || c.Kind == "voice") && extension.IsBuiltinCommand(c.Command) && len(c.Args) > 0 && c.Args[0] == "voice"
}

// addVoiceExtension registers the built-in voice extension in reg (attachExtensions, before Load): under the id of the
// hub.json entry it takes over, on unless that entry says disabled (then always off); without one as "voice", off
// until the user turns it on, unless hub.json has a voice extension of its own (another program) or a package was
// installed under that id before (it keeps the id). The form's built-in hands its id over only to the official package
// the owner upgrades it to (builtinMarketUpgrade, #16264), and comes back on a rollback; any other package of the id
// is refused as any of the same id (Preview), so no other program is handed the key set here. hub.json's takeover
// never hands over: its id and upstreams are hub.json's.
func (h *Manager) addVoiceExtension(ctx context.Context, reg *extension.Registry, store extension.Store) {
	voice, ok := builtinext.VoiceExtension(h.modules())
	if !ok { // the module is not in this build
		return
	}
	ps := h.extensions
	c := ps.voice
	if c == nil {
		for _, p := range reg.List() {
			if p.Manifest.Kind() == "voice" || p.Record.ID == voiceExtensionID {
				return
			}
		}
		if store != nil {
			rows, err := store.Extensions(ctx)
			if err != nil { // fail closed: whether a package has the id is unknown
				h.logf("plugin %s: not registered: %v", voiceExtensionID, err)
				return
			}
			if slices.ContainsFunc(rows, func(r extension.Record) bool {
				return r.ID == voiceExtensionID && r.Source == extension.SourceInstalled && !r.BuiltinPredecessor
			}) {
				return // the package installed under this id before keeps it (Load)
			}
		}
		if err := reg.AddBuiltinTranslated(voiceManifest(h, voice, voiceExtensionID, ""), "", false, voiceTranslations()); err != nil {
			h.logf("plugin %s: %v", voiceExtensionID, err)
			return
		}
		// Its verified official package may take the same row (and give it back on a rollback), as for volc.
		reg.AllowBuiltinHandoff(voiceExtensionID)
		ps.voiceID = voiceExtensionID
		return
	}
	// On without a row (an upgraded hub's entry runs as it did); disabled holds it off without writing that to its row.
	ts := voiceTranslations()
	if strings.TrimSpace(c.Name) != "" {
		// The owner named this hub.json entry themselves: keep that name in every language instead of the localized default.
		for _, l := range []i18n.Lang{i18n.ZhHans, i18n.Ja} {
			if tr := ts[l]; tr != nil {
				tr.Name = ""
			}
		}
	}
	if err := reg.AddBuiltinTranslated(voiceManifest(h, voice, c.ID, c.Name), "", true, ts); err != nil {
		h.logf("plugin %s: %v", c.ID, err)
		ps.mu.Lock()
		delete(ps.byID, c.ID) // its placeholder from newExtensions: nothing will start it
		ps.mu.Unlock()
		return
	}
	if c.Disabled { // manager.json has the last word on its switch
		reg.KeepOff(c.ID, i18n.Err("hub-voice_extension.disabled_in_hub_json"))
	}
	ps.voiceID = c.ID
}

// isVoice says whether p is the built-in voice extension.
func (ps *extensions) isVoice(p *extension.Extension) bool {
	return p != nil && ps.voiceID != "" && p.Record.ID == ps.voiceID && p.Record.Source == extension.SourceBuiltin
}

// voiceOfficialPackage keeps the default for existing successors and transfers of a saved installation.
// A new package with only a rollback target needs an explicit selection.
func (ps *extensions) voiceOfficialPackage(p *extension.Extension) bool {
	return p != nil && p.Record.KeepsBuiltinDefaults() && ps.h.installedModuleProvider(context.Background(), p).Module == voiceExtensionID
}

// voiceDefaultTranscriber is the extension "" (the default meeting transcription) names: the built-in voice
// extension, or the official package that took its place. Without one, nothing.
func (ps *extensions) voiceDefaultTranscriber(p *extension.Extension) bool {
	return ps.isVoice(p) || ps.voiceOfficialPackage(p)
}

const gatewaySecretKey = "gateway_key"

// voiceSpec gives the built-in voice extension what the hub.json entry it took over had (docs/assistant/voice.md "How the
// extension gets its configuration"): its config as PERSONA_VOICE_HUB_CONFIG (upstreams, default, owner, notes), its
// env and its directory, plus PERSONA_VOICE_GATEWAY_CONFIG when a quota gateway extension is configured with an API key.
// The form's settings and key come as any extension's (PERSONA_EXTENSION_CONFIG, PERSONA_EXTENSION_SECRETS). An official
// voice package runs its own program and is not given the hub.json/derived upstream env: its manifest owns its settings.
func (ps *extensions) voiceSpec(p *extension.Extension, s *host.Spec) {
	if !ps.isVoice(p) {
		return
	}
	if c := ps.voice; c != nil {
		if c.Dir != "" {
			s.Dir = expandHome(c.Dir)
		}
		for k, v := range c.Env {
			s.Env = append(s.Env, k+"="+v)
		}
		if len(c.Config) > 0 {
			s.Env = append(s.Env, "PERSONA_VOICE_HUB_CONFIG="+string(c.Config))
		}
	}
	inputs, _ := ps.voiceSources(context.Background(), true)
	raw, volc, deepseek := inputs.Gateway, inputs.Volc, inputs.DeepSeek
	ps.mu.Lock()
	ps.voiceGatewaySent, ps.voiceVolcSent, ps.voiceDeepSeekSent = string(raw), string(volc), string(deepseek)
	ps.mu.Unlock()
	if len(raw) > 0 {
		s.Env = append(s.Env, "PERSONA_VOICE_GATEWAY_CONFIG="+string(raw))
	}
	if len(volc) > 0 {
		s.Env = append(s.Env, "PERSONA_VOICE_VOLC_CONFIG="+string(volc))
	}
	if len(deepseek) > 0 {
		s.Env = append(s.Env, "PERSONA_VOICE_DEEPSEEK_CONFIG="+string(deepseek))
	}
}

// volcSpeechID is the built-in Volcengine speech extension's id.
const volcSpeechID = "volc"

// trustedVolcSpeech says whether provider is the trusted built-in Volcengine speech extension that declares a
// meeting transcription provider: the built-in program or a verified handoff package, never an unrelated package
// that merely carries the same id.
func trustedVolcSpeech(provider *extension.Extension) bool {
	return provider != nil && provider.Record.ID == volcSpeechID && provider.Problem == "" && provider.PendingBuiltin == nil &&
		provider.SpeechProvider() != nil && provider.SpeechProvider().MeetingTranscription != "" &&
		(provider.Record.Source == extension.SourceBuiltin && provider.Record.UsesPublicRuntime() || provider.Record.TrustedBuiltin())
}

// volcOldConsole says the Volcengine Speech extension holds the old console's App ID and Access Token (its advanced.app_id):
// that token is not a key the realtime dialogue takes as X-Api-Key, so calls get no upstream from it.
func volcOldConsole(config json.RawMessage) bool {
	var c struct {
		Advanced struct {
			AppID string `json:"app_id"`
		} `json:"advanced"`
	}
	_ = json.Unmarshal(config, &c)
	return strings.TrimSpace(c.Advanced.AppID) != ""
}

// deepSeekSpeechForm is the DeepSeek Speech extension's settings form (its manifest's configuration).
type deepSeekSpeechForm struct {
	Voice     string `json:"voice"`
	ChatModel string `json:"chat_model"`
	Advanced  struct {
		ChatURL     string          `json:"chat_url"`
		ChatHeaders json.RawMessage `json:"chat_headers"`
		ChatExtra   json.RawMessage `json:"chat_extra"`
	} `json:"advanced"`
}

// trustedDeepSeekSpeech says whether provider is the built-in DeepSeek Speech extension (or its verified official
// predecessor) with its speech and transcription contributions, so its settings and sealed keys may become the voice
// extension's DeepSeek upstream.
func trustedDeepSeekSpeech(provider *extension.Extension) bool {
	return provider != nil && provider.Record.ID == deepSeekSpeechID && provider.Problem == "" && provider.PendingBuiltin == nil &&
		provider.Full != nil && slices.Contains(provider.Full.Items("transcription"), "deepseek") &&
		slices.Contains(provider.Full.Items("speech"), "deepseek") &&
		(provider.Record.Source == extension.SourceBuiltin && provider.Record.UsesPublicRuntime() || provider.Record.TrustedBuiltin())
}

type handoffCheck struct {
	block     error
	services  []string
	revisions map[string]uint64
	notice    string
	fromFile  bool
}

func (ps *extensions) handoffDecision(p *extension.Extension, target *extension.Manifest) (d handoffCheck) {
	if !ps.isVoice(p) {
		return d
	}
	ctx := context.Background()
	in, voice := ps.voiceSources(ctx, false)
	if voice.Handoff == nil {
		return d
	}
	if len(in.Services) > 0 {
		selected, err := buswire.Call(ctx, assistantCaller(ps.h.callAssistant), assistantwire.ModelsUsableMethod,
			assistantwire.ModelsUsableParams{Purpose: "plugin." + p.Record.ID})
		in.Model, in.Unreadable = selected.Model, in.Unreadable || err != nil
	}
	d.services, d.block = voice.Handoff(in, target)
	d.revisions, d.notice, d.fromFile = in.Revisions, voice.HandoffNotice, in.File
	return d
}

// voiceSources takes the installation list and its revisions together. Only a
// running built-in needs values. For settings and handoff use presence alone,
// including every eligible gateway even though calls use the first one.
func (ps *extensions) voiceSources(ctx context.Context, run bool) (in builtinext.VoiceSources, voice builtinext.Voice) {
	voice, ok := builtinext.VoiceExtension(ps.modules())
	if !ok {
		return in, voice
	}
	all, _, epochs := ps.reg.CatalogSnapshots()
	byID := make(map[string]*extension.Extension, len(all))
	for _, p := range all {
		byID[p.Record.ID] = p
	}
	owner := byID[ps.voiceID]
	if !ps.isVoice(owner) {
		return in, voice
	}
	in.Saved = owner.Record.Config
	if ps.voice != nil {
		in.File = true
		in.HubJSON = ps.voice.Config
	}
	in.Revisions = make(map[string]uint64)
	remember := func(p *extension.Extension) {
		id := p.Record.ID
		in.Revisions[id] = epochs[id]
		in.Services = append(in.Services, p.Full.Name)
	}
	keys := func(p *extension.Extension, primary string) map[string]string {
		set := ps.reg.SecretsSet(ctx, p)
		if set == nil {
			in.Unreadable = true
		}
		if primary != "" && !set[primary] {
			return nil
		}
		if run {
			values, err := ps.programSecrets(ctx, p.Record.ID)
			if err != nil || ps.reg.SettingsMoved(p.Record.ID, epochs[p.Record.ID]) {
				return nil
			}
			return values
		}
		keys := make(map[string]string)
		for name, present := range set {
			if present {
				keys[name] = "set"
			}
		}
		return keys
	}
	readable := func(p *extension.Extension) bool {
		// Only a built-in can lose its switch when loading a broken saved manifest.
		if !run && p != nil && p.Problem != "" && (p.Record.Source == extension.SourceBuiltin || p.Record.Enabled) {
			in.Unreadable = true
			return false
		}
		if p == nil || !p.Record.Enabled {
			return false
		}
		if p.Full == nil || !run && (p.ReadOnly() || p.Schema.CheckSaved(p.Record.Config) != nil) {
			in.Unreadable = true
			return false
		}
		return true
	}
	for _, p := range all {
		if kind := p.Manifest.Kind(); kind != "quota" {
			if p.Record.Enabled && p.Problem != "" && kind == "" && p.Record.Granted.LauncherKeys {
				in.Unreadable = true
			}
			continue
		}
		if !slices.ContainsFunc(p.Manifest.Secrets, func(s extension.SecretSpec) bool { return s.Name == gatewaySecretKey }) || !readable(p) {
			continue
		}
		key := keys(p, gatewaySecretKey)[gatewaySecretKey]
		if key == "" {
			continue
		}
		cfg := ps.reg.Config(p)
		raw, valid := voice.GatewayProvider(cfg, p.Full.Name, key)
		if !valid {
			var g struct {
				Kind string `json:"key_kind"`
			}
			if json.Unmarshal(cfg, &g) != nil || g.Kind != "management" {
				in.Unreadable = true
			}
			continue
		}
		remember(p)
		if in.Gateway == nil {
			in.Gateway = raw
		}
		if run {
			break
		}
	}
	if p := byID[volcSpeechID]; readable(p) && trustedVolcSpeech(p) && p.SpeechAllowed() && !volcOldConsole(ps.reg.Config(p)) {
		name := p.SpeechProvider().Credential
		if key := keys(p, name)[name]; key != "" {
			in.Volc, _ = voice.VolcProvider(p.Full.Name, key)
			remember(p)
		}
	}
	if p := byID[deepSeekSpeechID]; readable(p) && trustedDeepSeekSpeech(p) {
		var form deepSeekSpeechForm
		if json.Unmarshal(ps.reg.Config(p), &form) != nil {
			in.Unreadable = true
		} else if values := keys(p, "key"); strings.TrimSpace(values["key"]) != "" {
			in.DeepSeek, _ = json.Marshal(struct {
				Key         string          `json:"key"`
				ChatKey     string          `json:"chat_key"`
				Voice       string          `json:"voice"`
				ChatModel   string          `json:"chat_model"`
				ChatURL     string          `json:"chat_url"`
				ChatHeaders json.RawMessage `json:"chat_headers"`
				ChatExtra   json.RawMessage `json:"chat_extra"`
			}{strings.TrimSpace(values["key"]), strings.TrimSpace(values["chat_key"]), form.Voice, form.ChatModel,
				form.Advanced.ChatURL, form.Advanced.ChatHeaders, form.Advanced.ChatExtra})
			remember(p)
		}
	}
	if run {
		return in, voice
	}
	k := keys(owner, "")
	in.Form, in.Key, in.STTKey, in.TTSKey = ps.reg.Config(owner), k[voiceSecretKey], k[voiceSTTSecretKey], k[voiceTTSSecretKey]
	in.AvatarKey, in.AvatarRoomAPIKey, in.AvatarRoomAPISecret = k[voiceAvatarSecretKey], k[voiceAvatarRoomKeySecret], k[voiceAvatarRoomSecretValue]
	if !owner.Record.MemoryOnlyBuiltin() {
		in.Revisions[owner.Record.ID] = epochs[owner.Record.ID]
	}
	for id := range in.Revisions {
		if ps.reg.SettingsMoved(id, epochs[id]) {
			in.Unreadable = true
		}
	}
	return in, voice
}

func (ps *extensions) voiceState(ctx context.Context, p *extension.Extension) (string, []string) {
	if !ps.isVoice(p) {
		return "", nil
	}
	inputs, voice := ps.voiceSources(ctx, false)
	setup, warnings, _ := voice.State(inputs) // The program reports why it could not start.
	return setup, warnings
}

// voiceView adds to the built-in voice extension's view: needs_setup while it has no upstream (it runs, but no
// conversation starts; the hint the hub's like hubJSONWaitsForTriageModel's), and the settings it does not take.
func (ps *extensions) voiceView(ctx context.Context, p *extension.Extension, v *ExtensionView) {
	if !p.Record.Enabled || !ps.isVoice(p) {
		return
	}
	setup, warnings := ps.voiceState(ctx, p)
	l := ps.h.contextLang(ctx)
	if setup != "" && v.Status != host.StateError && v.Status != extensionIncompatible {
		v.Status, v.NeedsSetup = extensionNeedsSetup, append(v.NeedsSetup, i18n.T(l, "hub-voice_extension.setup_"+setup))
	}
	if len(warnings) > 0 {
		v.Warnings = slices.Clone(v.Warnings)
		for _, w := range warnings {
			v.Warnings = append(v.Warnings, i18n.T(l, "hub-voice_extension.warn_"+w))
		}
	}
}

// ErrNoVoice reports that no enabled voice extension is running for in-process full-duplex meeting voice.
var ErrNoVoice = errors.New("no voice extension is running")

// VoiceDial opens a WebSocket stream to the active voice extension's /ws endpoint over its own HTTP socket
// (for internal manager features such as full-duplex online meeting voice). Calling done releases the
// extension's open HTTP request lease once the stream ends.
func (h *Manager) VoiceDial(ctx context.Context) (conn *websocket.Conn, done func(), err error) {
	hp, end, err := h.voiceRunning(ctx)
	if err != nil {
		return nil, nil, err
	}
	conn, res, err := websocket.Dial(ctx, "ws://plugin/ws", &websocket.DialOptions{
		HTTPClient: hp.client,
		HTTPHeader: h.voiceHeader(),
	})
	if err != nil {
		end()
		if res != nil {
			return nil, nil, fmt.Errorf("voice %s: refused with %s", hp.id, res.Status)
		}
		return nil, nil, fmt.Errorf("voice %s: %w", hp.id, err)
	}
	conn.SetReadLimit(16 << 20)
	var once sync.Once
	return conn, func() { once.Do(end) }, nil
}

// voiceRunning is the active voice extension's running program for a manager feature to reach over its own HTTP
// socket, with its open HTTP request lease (end releases it); ErrNoVoice when none runs.
func (h *Manager) voiceRunning(ctx context.Context) (hp *hubExtension, end func(), err error) {
	ps := h.extensions
	if ps == nil {
		return nil, nil, ErrNoVoice
	}
	var chosen *extension.Extension
	for _, p := range ps.reg.List() {
		if p == nil || p.Manifest == nil || p.Manifest.Kind() != "voice" || !p.Record.Enabled || p.Problem != "" {
			continue
		}
		if chosen == nil || (ps.voiceID != "" && p.Record.ID == ps.voiceID) {
			chosen = p
		}
	}
	if chosen == nil {
		return nil, nil, ErrNoVoice
	}
	hp = ps.get(chosen.Record.ID)
	if hp == nil || hp.client == nil {
		return nil, nil, fmt.Errorf("voice %s: %w", chosen.Record.ID, ErrNoVoice)
	}
	end = func() {}
	if hp.proc != nil {
		end, err = hp.proc.BeginHTTP(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("voice %s: %w (%v)", hp.id, ErrNoVoice, err)
		}
		if !hp.proc.Ready() {
			end()
			return nil, nil, fmt.Errorf("voice %s: %w", hp.id, ErrNoVoice)
		}
	}
	return hp, end, nil
}

// voiceHeader is what a manager feature's request to the voice extension says of its caller: a full device, in the
// owner's language.
func (h *Manager) voiceHeader() http.Header {
	header := http.Header{}
	header.Set(extwire.HeaderRole, "full")
	if lang := string(h.userLang()); lang != "" {
		header.Set(extwire.HeaderLang, lang)
	}
	return header
}

// VoiceFeatures reads the active voice extension's GET /info features without starting a call (no upstream session):
// the meeting bot asks it before dialing whether the extension has continuous meeting calls (#28665).
func (h *Manager) VoiceFeatures(ctx context.Context) ([]string, error) {
	hp, end, err := h.voiceRunning(ctx)
	if err != nil {
		return nil, err
	}
	defer end()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://plugin/info", nil)
	if err != nil {
		return nil, err
	}
	req.Header = h.voiceHeader()
	res, err := hp.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("voice %s: /info: %w", hp.id, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("voice %s: /info: %s", hp.id, res.Status)
	}
	var info struct {
		Features []string `json:"features"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&info); err != nil {
		return nil, fmt.Errorf("voice %s: /info: %w", hp.id, err)
	}
	return info.Features, nil
}
