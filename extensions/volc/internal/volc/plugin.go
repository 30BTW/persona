package volc

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona-extensions/extensions/volc/internal/i18n"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The Volcengine speech extension, the official package of what was the hub's built-in `personad volc`: the owner's
// Volcengine (Doubao Speech) key, used for meeting transcription on the hub (a `transcription` contribution, which
// also serves extensions' own transcription) and for reading meeting answers aloud (a `speech` contribution). It
// stores nothing but the last connection test's outcome (status.json): the key comes from the hub, sealed there; the
// audio and text pass through.

// ExtensionID is the extension's id, and the id of both its contributions.
const (
	ExtensionID               = "volc"
	TranscriptionContribution = "volc"
	SpeechContribution        = "volc"
)

// SecretKey is the secret holding the key: the new console's API Key, or the old console's Access Token when the
// advanced settings have an App ID.
const SecretKey = "key"

// The models and voices the form offers (extmgr's volcConfig), the defaults first.
var (
	// ASRModels are the recognition models by the service's resource id: 2.0 billed by the hour, 2.0 by concurrent
	// sessions, then 1.0 the same two ways.
	ASRModels = []string{"volc.seedasr.sauc.duration", "volc.seedasr.sauc.concurrent", "volc.bigasr.sauc.duration", "volc.bigasr.sauc.concurrent"}
	// Voices are synthesis 2.0 voices the service lists for everyone.
	Voices = []string{"zh_female_vv_uranus_bigtts", "zh_female_xiaohe_uranus_bigtts", "zh_male_m191_uranus_bigtts",
		"zh_male_taocheng_uranus_bigtts", "zh_female_qingxinnvsheng_uranus_bigtts", "zh_female_shuangkuaisisi_uranus_bigtts"}
)

// EnvService names a stand-in of the service (http://host:port) the program reaches in place of Volcengine's:
// volctest in tests, or a mock for a local run. The hub never sets it.
const EnvService = "PERSONA_VOLC_SERVICE"

// Form is the extension's settings as the hub saves them. The built-in's "meetings" switch is not one of them: a
// meeting picks this extension in the recording settings.
type Form struct {
	// ReadAnswers: meeting answers are read aloud with this extension (on unless turned off).
	ReadAnswers *bool    `json:"read_answers"`
	Voice       string   `json:"voice"`
	Advanced    Advanced `json:"advanced"`
}

// Advanced are the settings most owners never change.
type Advanced struct {
	ASRModel string `json:"asr_model"`
	VoiceID  string `json:"voice_id"` // any voice id, in place of Voice
	AppID    string `json:"app_id"`   // the old console's App ID: the key is then its Access Token
}

func (f Form) readAnswers() bool { return f.ReadAnswers == nil || *f.ReadAnswers }

func (f Form) voice() string {
	if v := strings.TrimSpace(f.Advanced.VoiceID); v != "" {
		return v
	}
	if slices.Contains(Voices, f.Voice) {
		return f.Voice
	}
	return Voices[0]
}

func (f Form) asrModel() string {
	if slices.Contains(ASRModels, f.Advanced.ASRModel) {
		return f.Advanced.ASRModel
	}
	return ASRModels[0]
}

func (f Form) cred(key string) credentials {
	return credentials{key: strings.TrimSpace(key), appID: strings.TrimSpace(f.Advanced.AppID)}
}

// pluginConfig is one consistent generation of runtime settings. Every
// request reads it once under the configuration lock so a re-initialization
// cannot mix old and new form, key, language, active contributions or client
// within a single call.
type pluginConfig struct {
	form   Form
	cred   credentials
	lang   i18n.Lang
	active map[string][]string
	client *http.Client
}

// Plugin is one run of the extension: its settings and key (fixed for the run:
// the hub restarts it on a change).
type Plugin struct {
	cfgMu  sync.RWMutex
	form   Form
	cred   credentials
	lang   i18n.Lang
	logger *log.Logger
	client *http.Client
	// life is the program's context (initialize's ctx, which ends with the
	// program): jobs and read-alouds stop with it.
	life context.Context
	// active are the contributions on this run (initialize's active); nil: all of them.
	active map[string][]string
	board  board
	jobs   atomic.Int64
	speaks atomic.Int64
	tests  atomic.Int64
	// selfTested is closed once the startup test (startupTest) is over or was not needed; nil before start.
	selfTested chan struct{}
}

func (pl *Plugin) snapshot() pluginConfig {
	pl.cfgMu.RLock()
	defer pl.cfgMu.RUnlock()
	return pluginConfig{
		form:   pl.form,
		cred:   pl.cred,
		lang:   pl.lang,
		active: pl.active,
		client: pl.client,
	}
}

// rejectRedirects stops the client at a 3xx response instead of following it.
// Every service request carries an X-Api-* credential header, and Go copies
// these custom headers onto a redirect target, so a redirect must not be
// followed.
func rejectRedirects(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// newAPIClient builds the default client for authenticated service calls.
func newAPIClient() *http.Client {
	return &http.Client{CheckRedirect: rejectRedirects}
}

// guardRedirects makes a caller-supplied client safe for credential-bearing
// calls without mutating it: a client without its own redirect policy is
// copied and given rejectRedirects, while a client that already defines a
// policy is returned unchanged. A nil client gets the guarded default.
func guardRedirects(client *http.Client) *http.Client {
	if client == nil {
		return newAPIClient()
	}
	if client.CheckRedirect == nil {
		guarded := *client
		guarded.CheckRedirect = rejectRedirects
		return &guarded
	}
	return client
}

// New is a run with form and key, speaking lang to the owner.
func New(form Form, key string, lang i18n.Lang, logger *log.Logger) *Plugin {
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	cred := form.cred(key)
	return &Plugin{form: form, cred: cred, lang: lang.Or(i18n.Default), logger: logger, client: newAPIClient(),
		life: context.Background(), board: board{print: fingerprint(cred, form)}}
}

// lifeCtx is the context the program lives in: it ends when the hub stops the program.
func (pl *Plugin) lifeCtx() context.Context {
	pl.cfgMu.RLock()
	defer pl.cfgMu.RUnlock()
	if pl.life == nil {
		return context.Background()
	}
	return pl.life
}

func (pl *Plugin) logf(format string, args ...any) { pl.logger.Printf(format, args...) }

// on says whether contribution cid of point is on for this run.
func (pl *Plugin) on(point, cid string) bool {
	cfg := pl.snapshot()
	if cfg.active == nil {
		return true
	}
	return slices.Contains(cfg.active[point], cid)
}

// Handler serves the contributions' routes on the program's socket (GET /health is the SDK's).
func (pl *Plugin) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /transcription/{cid}/info", pl.serveTranscriptionInfo)
	mux.HandleFunc("GET /transcription/{cid}/ws", pl.serveTranscriptionWS)
	mux.HandleFunc("GET /speech/{cid}/info", pl.serveSpeechInfo)
	mux.HandleFunc("POST /speech/{cid}/speak", pl.serveSpeak)
	return mux
}

// roleHeaderValues returns all values sent for X-Persona-Role, including any non-canonical map keys.
func roleHeaderValues(h http.Header) []string {
	roles := h.Values(wire.HeaderRole)
	var merged []string
	for k, vals := range h {
		if k == wire.HeaderRole || !strings.EqualFold(k, wire.HeaderRole) {
			continue
		}
		if merged == nil {
			merged = append([]string(nil), roles...)
		}
		merged = append(merged, vals...)
	}
	if merged != nil {
		return merged
	}
	return roles
}

// fullCaller refuses a request from anyone but a full device or the manager itself (which names no role).
func fullCaller(w http.ResponseWriter, r *http.Request) bool {
	roles := roleHeaderValues(r.Header)
	if len(roles) == 0 {
		return true
	}
	if len(roles) != 1 || strings.TrimSpace(roles[0]) != "full" {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "only a full device or the manager", "code": "forbidden"})
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// requestLang is the language a request's caller reads, else the hub's.
func (pl *Plugin) requestLang(r *http.Request) i18n.Lang {
	if l := i18n.Resolve(r.Header.Get(wire.HeaderLang)); l != "" {
		return l
	}
	return pl.snapshot().lang
}

// Run is the program the hub starts from the package, speaking the extension protocol on stdin / stdout and serving
// its contributions on the hub's socket. version and manifest are the package's (persona-extension.json), which the
// program says back at initialize and manifest.
func Run(ctx context.Context, version string, manifest json.RawMessage) error {
	if ext.Env().Socket == "" && !(len(os.Args) > 1 && os.Args[1] == "manifest") { // `volc manifest` needs none
		return errors.New("PERSONA_EXTENSION_SOCKET is not set: this runs under the Persona hub as its Volcengine speech extension (runtime.http)")
	}
	// Diagnostics are discarded in the packaged program, as in the built-in
	// (docs/extensions/volcengine-speech.md "Diagnostics"), so a service error
	// cannot echo credentials or meeting details into the hub's logs.
	if base := strings.TrimRight(os.Getenv(EnvService), "/"); base != "" { // a stand-in of the service (tests, a mock hub)
		asrBase = "ws" + strings.TrimPrefix(base, "http") + "/api/v3/sauc/"
		ttsURL = base + "/api/v3/tts/unidirectional"
	}
	ext.Main(Program(version, manifest, New(Form{}, "", i18n.Default, log.New(io.Discard, "", 0))))
	return nil
}

// Program is the extension program run by pl: initialize sets pl's settings and key (start), settings.check tries
// settings about to be saved, the status page draws, and the contributions are served on the hub's socket.
func Program(version string, manifest json.RawMessage, pl *Plugin) ext.Program {
	return ext.Program{
		ID: ExtensionID, Version: version, Manifest: manifest,
		Init: func(ctx context.Context, init *ext.Init, _ *ext.Hub) (map[string]any, error) {
			if init == nil {
				pl.clearRuntime()
				return nil, &ext.Error{Code: "invalid_params", Message: "missing initialization parameters"}
			}
			dir := init.Info().DataDir
			if dir == "" {
				dir = ext.Env().Data
			}
			if err := pl.start(ctx, init.InitializeParams, dir); err != nil {
				return nil, err
			}
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{"settings": pl.settings},
		UI:         map[string]ext.Page{StatusPage: {Render: pl.renderStatus, Action: pl.statusAction}},
		HTTP:       pl.Handler(),
	}
}

// start applies one initialization generation: its settings, key, language and
// active contributions. A malformed configuration or credential atomically
// clears the previous generation (including its status and HTTP connections)
// instead of leaving the old run reachable. It returns an error for the hub to
// report.
func (pl *Plugin) start(ctx context.Context, p wire.InitializeParams, dataDir string) error {
	form, err := decodeForm(p.Config)
	if err != nil {
		pl.clearRuntime()
		return &ext.Error{Code: "invalid_params", Message: "invalid volc settings"}
	}
	key := strings.TrimSpace(p.Secrets[SecretKey])
	if err := validSecret(key); err != nil {
		pl.clearRuntime()
		return &ext.Error{Code: "invalid_params", Message: "invalid API key"}
	}
	cred := form.cred(key)
	lang := i18n.Resolve(p.Hub.Locale)
	if lang == "" {
		lang = pl.snapshot().lang
	}
	if ctx == nil {
		ctx = context.Background()
	}

	print := fingerprint(cred, form)
	pl.cfgMu.Lock()
	oldClient := pl.client
	client := newAPIClient()
	pl.form = form
	pl.cred = cred
	pl.lang = lang
	pl.active = p.Active
	pl.client = client
	pl.life = ctx
	tested := make(chan struct{})
	pl.selfTested = tested
	// The board generation is swapped under the same lock as the settings it
	// belongs to, so no request can observe new settings with the old status.
	pl.board.load(dataDir, print)
	// The startup snapshot is captured together with the fields it describes,
	// so the startup probe cannot observe a concurrent initialization.
	cfg := pluginConfig{form: form, cred: cred, lang: lang, active: p.Active, client: client}
	pl.cfgMu.Unlock()
	if oldClient != nil {
		oldClient.CloseIdleConnections()
	}

	switch {
	case !cred.set():
		pl.logf("no key yet: nothing transcribes or reads aloud until one is saved")
	default:
		pl.logf("ready: recognition %s, voice %s, reading answers %v", form.asrModel(), form.voice(), form.readAnswers())
	}
	go func() {
		defer close(tested)
		pl.startupTest(ctx, cfg, print)
	}()
	return nil
}

// clearRuntime removes the credentials, settings, active contributions and
// cached status of a rejected initialization and replaces the HTTP client so
// no connection from the previous generation is kept.
func (pl *Plugin) clearRuntime() {
	pl.cfgMu.Lock()
	oldClient := pl.client
	pl.form = Form{}
	pl.cred = credentials{}
	pl.active = nil
	pl.client = newAPIClient()
	pl.board.reset()
	pl.cfgMu.Unlock()
	if oldClient != nil {
		oldClient.CloseIdleConnections()
	}
}

// settings answers settings.check: the settings about to be saved are tried on the service (checkSettings).
func (pl *Plugin) settings(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method != "check" {
		return nil, ext.UnknownMethod("settings." + method)
	}
	var p wire.SettingsCheckParams
	if err := decodeObjectStrict(raw, maxConfigBytes, &p, "config", "secrets", "proxy"); err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: "invalid settings.check parameters"}
	}
	form, err := decodeForm(p.Config)
	if err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: "invalid volc settings"}
	}
	key := strings.TrimSpace(p.Secrets[SecretKey])
	if err := validSecret(key); err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: "invalid API key"}
	}
	ctx, cancel := context.WithTimeout(ctx, checkMost)
	defer cancel()
	// The check client is temporary: close its idle connections once the check
	// (including its probe goroutines) has finished.
	client := guardRedirects(ext.SettingsCheckClient(p))
	defer client.CloseIdleConnections()
	return pl.checkSettings(ctx, form, key, client), nil
}

// since is how long ago t was, rounded for a log line.
func since(t time.Time) time.Duration { return time.Since(t).Round(10 * time.Millisecond) }
