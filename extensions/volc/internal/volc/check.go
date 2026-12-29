package volc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/volc/internal/i18n"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The connection test (docs/extensions/volcengine-speech.md "Connection test"): one tiny recognition (0.6 s of
// silence) and, while answers are read aloud, one tiny synthesis (two characters), on the settings about to be saved
// (settings.check), on the saved ones (the page's Test Connection), or once at start for settings nothing has tested
// yet (startupTest). The last outcome of each service, by a test or by real use, is on the extension's page; it is
// kept in the extension's data directory for the settings it was for, so the result of the check that saved a key is
// there once the extension restarts with it.

const (
	serviceASR    = "asr"
	serviceTTS    = "tts"
	sourceTest    = "test"
	sourceStartup = "startup"
	sourceUse     = "use"

	// StatusPage is the extension_page contribution's id.
	StatusPage = "status"

	statusFile = "status.json"
)

// Bounds of a test (variables: tests shorten them).
var (
	checkMost    = 9 * time.Second
	probeAudio   = 3 // packets of silence
	testInterval = 10 * time.Second
)

// probeText is what the synthesis test says (two characters are billed).
const probeText = "你好" // i18n-ignore: data sent to the service, not shown

// serviceState is how a service last went.
type serviceState struct {
	At      time.Time `json:"at"`
	OK      bool      `json:"ok"`
	Kind    string    `json:"kind,omitempty"`
	Latency int64     `json:"latency_ms,omitempty"`
	Source  string    `json:"source"`
}

// board keeps each service's last outcome, for one set of settings (print).
type board struct {
	mu    sync.Mutex
	path  string
	print string
	asr   *serviceState
	tts   *serviceState
	last  time.Time // the last test the page ran
}

// fingerprint names the settings a result is for, without the key itself.
func fingerprint(cred credentials, f Form) string {
	h := sha256.Sum256([]byte(strings.Join([]string{cred.key, cred.appID, f.asrModel(), f.voice()}, "\x00")))
	return hex.EncodeToString(h[:8])
}

// load reads the outcomes kept for print. A new fingerprint is a new
// configuration generation: in-memory states from the previous one are dropped
// before the file is consulted, so a mismatch, a missing or unsafe file can
// never show the old service status under the new settings.
func (b *board) load(dir, print string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.print = print
	b.path = ""
	b.asr, b.tts = nil, nil
	b.last = time.Time{}
	if dir == "" || !realDataDir(dir) {
		return
	}
	b.path = filepath.Join(dir, statusFile)
	raw, ok, err := readStatusFile(b.path)
	if err != nil || !ok {
		return
	}
	var kept struct {
		Print string        `json:"print"`
		ASR   *serviceState `json:"asr"`
		TTS   *serviceState `json:"tts"`
	}
	if json.Unmarshal(raw, &kept) == nil && kept.Print == print {
		b.asr, b.tts = kept.ASR, kept.TTS
	}
}

// reset drops the generation token and every cached state after a rejected
// initialization so a previous configuration can never remain visible.
func (b *board) reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.print = ""
	b.path = ""
	b.asr, b.tts = nil, nil
	b.last = time.Time{}
}

// set records how service went (err nil: well), for the settings in effect.
func (b *board) set(service string, err error, latency time.Duration, source string) {
	b.record(b.currentPrint(), service, err, latency, source)
}

func (b *board) currentPrint() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.print
}

// record keeps an outcome for print: the settings in effect, or the ones a settings check tried (kept for when the
// extension restarts with them).
func (b *board) record(print, service string, err error, latency time.Duration, source string) {
	st := &serviceState{At: time.Now().UTC(), OK: err == nil, Latency: latency.Milliseconds(), Source: source}
	if err != nil {
		st.Kind = kindOf(err)
	}
	b.put(print, service, st)
}

// recordIfCurrent stores an outcome only when print is the board's current
// generation. A result from an older generation that finishes after a
// re-initialization is dropped without touching the file, so it cannot
// overwrite status.json that the new generation wrote.
func (b *board) recordIfCurrent(print, service string, err error, latency time.Duration, source string) {
	st := &serviceState{At: time.Now().UTC(), OK: err == nil, Latency: latency.Milliseconds(), Source: source}
	if err != nil {
		st.Kind = kindOf(err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.print != print {
		return
	}
	if service == serviceASR {
		b.asr = st
	} else {
		b.tts = st
	}
	b.save(print, map[string]*serviceState{serviceASR: b.asr, serviceTTS: b.tts})
}

// put keeps st as service's outcome for print.
func (b *board) put(print, service string, st *serviceState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if print != b.print { // another set of settings: a check's, kept for the run that will have them
		b.save(print, map[string]*serviceState{service: st})
		return
	}
	if service == serviceASR {
		b.asr = st
	} else {
		b.tts = st
	}
	b.save(print, map[string]*serviceState{serviceASR: b.asr, serviceTTS: b.tts})
}

func (b *board) save(print string, states map[string]*serviceState) {
	if b.path == "" {
		return
	}
	var kept struct {
		Print string        `json:"print"`
		ASR   *serviceState `json:"asr,omitempty"`
		TTS   *serviceState `json:"tts,omitempty"`
	}
	if raw, ok, err := readStatusFile(b.path); err == nil && ok {
		_ = json.Unmarshal(raw, &kept)
	}
	if kept.Print != print {
		kept.ASR, kept.TTS = nil, nil
	}
	kept.Print = print
	if st, ok := states[serviceASR]; ok {
		kept.ASR = st
	}
	if st, ok := states[serviceTTS]; ok {
		kept.TTS = st
	}
	raw, _ := json.Marshal(kept)
	_ = writeStatusFile(b.path, raw)
}

func (b *board) get() (asr, tts *serviceState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.asr, b.tts
}

// getFor returns the outcomes of print's generation only: a board that currently
// holds another generation's settings reports nothing instead of exposing its
// status to the newer configuration.
func (b *board) getFor(print string) (asr, tts *serviceState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.print != print {
		return nil, nil
	}
	return b.asr, b.tts
}

// probeASR opens a session, sends 0.6 s of silence and waits for the final result: the key, the model and the quota
// are all tried. A service that calls the silence empty audio counts as having answered.
func probeASR(ctx context.Context, cred credentials, model string) (time.Duration, error) {
	began := time.Now()
	s, err := dialASR(ctx, cred, model, endpointLive, nil)
	if err != nil {
		return 0, err
	}
	defer s.close()
	lat := time.Since(began)
	silence := make([]byte, packetBytes)
	for range probeAudio {
		if err := s.send(ctx, silence); err != nil {
			return lat, err
		}
	}
	if err := s.finish(ctx); err != nil {
		return lat, err
	}
	for {
		select {
		case ev, ok := <-s.events:
			if !ok {
				return lat, nil
			}
			var f *failure
			if ev.err != nil && errors.As(ev.err, &f) && f.code == 45000002 { // empty audio: it heard the silence as nothing
				return lat, nil
			}
			if ev.err != nil {
				return lat, ev.err
			}
			if ev.last {
				return lat, nil
			}
		case <-ctx.Done():
			return lat, &failure{service: "asr", kind: failNetwork, err: ctx.Err()}
		}
	}
}

// probeTTS has the voice say two characters; the time is to the first audio.
func probeTTS(ctx context.Context, client *http.Client, cred credentials, voice string) (time.Duration, error) {
	began := time.Now()
	var first time.Duration
	err := synthesize(ctx, client, cred, voice, probeText, func(pcm []byte) error {
		if first == 0 {
			first = time.Since(began)
		}
		return nil
	})
	if err == nil && first == 0 {
		err = &failure{service: "tts", kind: failFailed, msg: "no audio"}
	}
	return first, err
}

type probeResult struct {
	asrErr, ttsErr error
	asrLat, ttsLat time.Duration
	tts            bool // synthesis was tried
}

// probe tries recognition and, with tts, synthesis, side by side.
func probe(ctx context.Context, client *http.Client, cred credentials, f Form, tts bool) probeResult {
	r := probeResult{tts: tts}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		r.asrLat, r.asrErr = probeASR(ctx, cred, f.asrModel())
	}()
	if tts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.ttsLat, r.ttsErr = probeTTS(ctx, client, cred, f.voice())
		}()
	}
	wg.Wait()
	return r
}

// startupTest tests the settings of this run once when status.json has no outcome for them (their fingerprint):
// the hub does not check the first key it is given (an extension that needs setup is not running to be asked), so a
// wrong one shows here. It runs at most once per fingerprint, since its outcome is kept for it, and not within
// testInterval of another test of this run. A service that refuses the key makes its own point's info say setup
// "key_rejected" (recognition: transcription, synthesis: speech) and the page say why; the program keeps running, so
// the next save goes through settings.check.
//
// cfg and print are the snapshot captured at initialization; they are passed in rather than re-read so a
// re-initialization during the probe cannot attribute this run's result to a newer generation.
func (pl *Plugin) startupTest(ctx context.Context, cfg pluginConfig, print string) {
	if !cfg.cred.set() {
		return
	}
	asr, tts := pl.board.getFor(print)
	if asr != nil && (tts != nil || !cfg.form.readAnswers()) {
		return // tested already: by the check that saved these settings, an earlier start, the page or real use
	}
	pl.board.mu.Lock()
	recent := time.Since(pl.board.last) < testInterval
	if !recent {
		pl.board.last = time.Now()
	}
	pl.board.mu.Unlock()
	if recent {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, checkMost)
	defer cancel()
	res := probe(ctx, cfg.client, cfg.cred, cfg.form, cfg.form.readAnswers())
	if ctx.Err() != nil && errors.Is(context.Cause(ctx), context.Canceled) {
		return // the program is stopping: an outcome cut short is not kept
	}
	n := pl.tests.Add(1)
	// Record under the generation captured at start: a re-initialization during
	// the probe must neither attribute this result to the new settings nor
	// overwrite a status file the new generation wrote.
	pl.board.recordIfCurrent(print, serviceASR, res.asrErr, res.asrLat, sourceStartup)
	if res.tts {
		pl.board.recordIfCurrent(print, serviceTTS, res.ttsErr, res.ttsLat, sourceStartup)
	}
	pl.logf("startup test %d: recognition %s, synthesis %s", n, outcomeOf(res.asrErr, res.asrLat),
		map[bool]string{true: outcomeOf(res.ttsErr, res.ttsLat), false: "not tried"}[res.tts])
	if pl.keyRejected(print, serviceASR) || pl.keyRejected(print, serviceTTS) {
		pl.logf("Volcengine refused the saved key (recognition %v, synthesis %v): each refusing point says setup %q until another key is saved",
			pl.keyRejected(print, serviceASR), pl.keyRejected(print, serviceTTS), setupKeyRejected)
	}
}

// keyRejected: the last outcome of service (serviceASR or serviceTTS) for
// print's settings generation is the key refused (by a test or real use). Each
// point answers for its own service only: a synthesis refusal does not hold
// back transcription, nor the other way round. An outcome of another
// generation is never reported.
func (pl *Plugin) keyRejected(print, service string) bool {
	asr, tts := pl.board.getFor(print)
	st := asr
	if service == serviceTTS {
		st = tts
	}
	return st != nil && !st.OK && st.Kind == failForbidden
}

// checkSettings is settings.check: the settings about to be saved, tried. No key yet: nothing to try. Recognition
// must work; synthesis too while answers are read aloud. A refusal says what to do next, in the owner's words.
func (pl *Plugin) checkSettings(ctx context.Context, f Form, key string, client *http.Client) wire.SettingsCheckResult {
	cred := f.cred(key)
	if !cred.set() {
		return wire.SettingsCheckResult{Ok: true}
	}
	cfg := pl.snapshot()
	curPrint := fingerprint(cfg.cred, cfg.form)
	asr, tts := pl.board.getFor(curPrint)
	same := cred == cfg.cred
	needASR := !(same && f.asrModel() == cfg.form.asrModel() && asr != nil && asr.OK)
	needTTS := f.readAnswers() && !(same && f.voice() == cfg.form.voice() && tts != nil && tts.OK)
	print := fingerprint(cred, f)
	if !needASR && !needTTS {
		pl.board.put(print, serviceASR, asr)
		if f.voice() == cfg.form.voice() {
			pl.board.put(print, serviceTTS, tts)
		}
		return wire.SettingsCheckResult{Ok: true}
	}
	pctx, cancel := context.WithTimeout(ctx, checkMost)
	defer cancel()
	var r probeResult
	if needASR {
		r = probe(pctx, client, cred, f, needTTS)
	} else {
		r.tts = true
		r.ttsLat, r.ttsErr = probeTTS(pctx, client, cred, f.voice())
	}
	why := pl.failureText(cfg.lang, f, r)
	if !errors.Is(ctx.Err(), context.Canceled) && (why == "" || print == pl.board.currentPrint()) {
		if needASR {
			pl.board.record(print, serviceASR, r.asrErr, r.asrLat, sourceTest)
		} else {
			pl.board.put(print, serviceASR, asr)
		}
		if r.tts {
			pl.board.record(print, serviceTTS, r.ttsErr, r.ttsLat, sourceTest)
		} else if f.readAnswers() {
			pl.board.put(print, serviceTTS, tts)
		}
	}
	pl.logf("settings check: recognition %s, synthesis %s", map[bool]string{true: outcomeOf(r.asrErr, r.asrLat), false: "not tried"}[needASR],
		map[bool]string{true: outcomeOf(r.ttsErr, r.ttsLat), false: "not tried"}[r.tts])
	if why != "" {
		return wire.SettingsCheckResult{Ok: false, Error: why}
	}
	return wire.SettingsCheckResult{Ok: true}
}

func outcomeOf(err error, lat time.Duration) string {
	if err != nil {
		return "failed (" + err.Error() + ")"
	}
	return "ok in " + lat.Round(time.Millisecond).String()
}

// failureText is what a probe's failures mean to the owner, with the next step: one sentence when the key itself was
// refused, else one per service that failed.
func (pl *Plugin) failureText(l i18n.Lang, f Form, r probeResult) string {
	if r.asrErr != nil && kindOf(r.asrErr) == failForbidden && (!r.tts || r.ttsErr != nil && kindOf(r.ttsErr) == failForbidden) {
		return i18n.T(l, "volc-check.why_forbidden")
	}
	var parts []string
	if r.asrErr != nil {
		parts = append(parts, i18n.T(l, "volc-check.failed_with", i18n.Args{"service": i18n.T(l, "volc-check.asr"), "why": whyText(l, serviceASR, f, r.asrErr)}))
	}
	if r.tts && r.ttsErr != nil {
		parts = append(parts, i18n.T(l, "volc-check.failed_with", i18n.Args{"service": i18n.T(l, "volc-check.tts"), "why": whyText(l, serviceTTS, f, r.ttsErr)}))
	}
	return strings.Join(parts, " ")
}

// whyText is one service's failure with the next step.
func whyText(l i18n.Lang, service string, f Form, err error) string {
	switch kindOf(err) {
	case failForbidden:
		return i18n.T(l, "volc-check.why_forbidden")
	case failNotEnabled:
		if service == serviceTTS {
			return i18n.T(l, "volc-check.why_tts_not_enabled", i18n.Args{"model": modelName(l, service, f)})
		}
		return i18n.T(l, "volc-check.why_not_enabled", i18n.Args{"model": modelName(l, service, f)})
	case failVoice:
		return i18n.T(l, "volc-check.why_voice")
	case failBusy:
		return i18n.T(l, "volc-check.why_busy")
	case failNetwork:
		return i18n.T(l, "volc-check.why_network")
	}
	return i18n.T(l, "volc-check.why_failed")
}

// modelName is the model as the service's console names it, to turn it on there.
func modelName(l i18n.Lang, service string, f Form) string {
	if service == serviceTTS {
		if ttsResource(f.voice()) == "seed-tts-2.0" {
			return i18n.T(l, "volc-check.model_tts2")
		}
		return i18n.T(l, "volc-check.model_tts1")
	}
	if strings.HasPrefix(f.asrModel(), "volc.seedasr.") {
		return i18n.T(l, "volc-check.model_asr2")
	}
	return i18n.T(l, "volc-check.model_asr1")
}

// consoleURL is the service's console (its new one), where models are turned on and keys copied.
const consoleURL = "https://console.volcengine.com/speech/new"

// renderStatus draws the extension's page: each service's last outcome, Test Connection, and the way to a key.
func (pl *Plugin) renderStatus(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	return pl.statusView(pl.uiLang(r)), nil
}

func (pl *Plugin) uiLang(r *ext.UIRequest) i18n.Lang {
	if l := i18n.Resolve(r.Locale); l != "" {
		return l
	}
	return pl.snapshot().lang
}

func (pl *Plugin) statusView(l i18n.Lang) *wire.View {
	cfg := pl.snapshot()
	t := func(key string, args ...i18n.Args) string { return i18n.T(l, "volc-check."+key, args...) }
	v := &wire.View{}
	if !cfg.cred.set() {
		v.Sections = []wire.Section{{Items: []wire.Component{
			{Type: "text", Key: "need_key", Text: t("need_key")},
			{Type: "text", Key: "steps", Text: t("steps"), Style: "secondary"},
			{Type: "link", Key: "console", Title: t("console"), URL: consoleURL},
		}}}
		return v
	}
	asr, tts := pl.board.getFor(fingerprint(cfg.cred, cfg.form))
	rows := []wire.Component{pl.stateRow(l, "asr", serviceASR, asr, true, cfg.form)}
	rows = append(rows, pl.stateRow(l, "tts", serviceTTS, tts, cfg.form.readAnswers(), cfg.form))
	rows = append(rows, wire.Component{Type: "button", Key: "test", Title: t("test"), Action: &wire.Action{ID: "test"}})
	v.Sections = []wire.Section{
		{Key: "connection", Title: t("section_connection"), Footer: t("footer"), Items: rows},
		{Key: "help", Items: []wire.Component{{Type: "link", Key: "console", Title: t("console"), URL: consoleURL}}},
	}
	return v
}

func (pl *Plugin) stateRow(l i18n.Lang, key, service string, st *serviceState, on bool, f Form) wire.Component {
	t := func(k string, args ...i18n.Args) string { return i18n.T(l, "volc-check."+k, args...) }
	row := wire.Component{Type: "row", Key: key, Title: t(service)}
	switch {
	case !on:
		row.Value = t("off")
	case st == nil:
		row.Value = t("untested")
	case st.OK:
		// The badge says it worked; the value only adds how long the check took.
		if st.Latency > 0 {
			row.Value = t("latency", i18n.Args{"ms": st.Latency})
		}
		row.Badge = &wire.Badge{Text: t("ok"), Tone: "positive"}
	default:
		row.Subtitle = whyText(l, service, f, &failure{kind: st.Kind})
		row.Badge = &wire.Badge{Text: t("failed"), Tone: "danger"}
	}
	return row
}

// statusAction is the page's Test Connection: the saved settings, tried (at most once in testInterval).
func (pl *Plugin) statusAction(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	l := pl.uiLang(r)
	cfg := pl.snapshot()
	print := fingerprint(cfg.cred, cfg.form)
	if r.Action != "test" || !cfg.cred.set() {
		return &wire.ActionResult{View: pl.statusView(l)}, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	now := time.Now()
	pl.board.mu.Lock()
	recent := now.Sub(pl.board.last) < testInterval
	prevLast := pl.board.last
	if !recent {
		pl.board.last = now
	}
	pl.board.mu.Unlock()
	if recent {
		return &wire.ActionResult{View: pl.statusView(l)}, nil
	}
	pctx, cancel := context.WithTimeout(ctx, checkMost)
	defer cancel()
	res := probe(pctx, cfg.client, cfg.cred, cfg.form, cfg.form.readAnswers())
	if errors.Is(ctx.Err(), context.Canceled) {
		pl.board.mu.Lock()
		if pl.board.last.Equal(now) {
			pl.board.last = prevLast
		}
		pl.board.mu.Unlock()
		return nil, ctx.Err()
	}
	n := pl.tests.Add(1)
	// Store only while this generation is still current; if settings changed
	// during the request the late result is dropped without rewriting the file.
	pl.board.recordIfCurrent(print, serviceASR, res.asrErr, res.asrLat, sourceTest)
	if res.tts {
		pl.board.recordIfCurrent(print, serviceTTS, res.ttsErr, res.ttsLat, sourceTest)
	}
	pl.logf("test %d: recognition %s, synthesis %s", n, outcomeOf(res.asrErr, res.asrLat), map[bool]string{true: outcomeOf(res.ttsErr, res.ttsLat), false: "not tried"}[res.tts])
	toast := i18n.T(l, "volc-check.toast_ok")
	switch why := pl.failureText(l, cfg.form, res); {
	case why != "":
		toast = i18n.T(l, "volc-check.toast_failed", i18n.Args{"why": why})
	case !res.tts:
		toast = i18n.T(l, "volc-check.toast_asr_ok")
	}
	return &wire.ActionResult{View: pl.statusView(l), Toast: toast}, nil
}
