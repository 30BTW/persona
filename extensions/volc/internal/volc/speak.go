package volc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Reading a text aloud (the `speech` point, docs/extensions/extensions.md "Speech"): POST /speech/{cid}/speak takes the
// voice extension's read-aloud request ({text, voice?, lang?}, docs/assistant/voice.md "Reading a text aloud") and
// answers the same way: nothing before the first audio, then 200 audio/pcm with X-Persona-Audio-Rate, the audio as it
// comes. The iPhone says a meeting answer this way, and falls back to its own voice on any error status.

const (
	speakMostRunes  = 1000
	headerAudioRate = "X-Persona-Audio-Rate"
	setupOff        = "off" // /speech/{cid}/info: reading answers is turned off in the settings
)

// speakMost bounds one read-aloud (a variable: tests shorten it).
var speakMost = 150 * time.Second

// SpeechInfo is GET /speech/{cid}/info.
type SpeechInfo struct {
	Protocol int    `json:"protocol"`
	Rate     int    `json:"rate"`
	Setup    string `json:"setup,omitempty"`
}

// SpeechProtocol is the speech point's version.
const SpeechProtocol = 1

func (pl *Plugin) speechCaller(w http.ResponseWriter, r *http.Request) bool {
	if cid := r.PathValue("cid"); cid != SpeechContribution || !pl.on("speech", cid) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no such speech contribution", "code": "not_found"})
		return false
	}
	return fullCaller(w, r)
}

// serveSpeechInfo is GET /speech/{cid}/info: {protocol, rate, setup?}: setup "key" before a key is saved,
// "key_rejected" while synthesis refuses it, "off" while reading answers is turned off.
func (pl *Plugin) serveSpeechInfo(w http.ResponseWriter, r *http.Request) {
	if !pl.speechCaller(w, r) {
		return
	}
	info := SpeechInfo{Protocol: SpeechProtocol, Rate: ttsRate}
	cfg := pl.snapshot()
	print := fingerprint(cfg.cred, cfg.form)
	switch {
	case !cfg.cred.set():
		info.Setup = setupKey
	case pl.keyRejected(print, serviceTTS):
		info.Setup = setupKeyRejected
	case !cfg.form.readAnswers():
		info.Setup = setupOff
	}
	writeJSON(w, http.StatusOK, info)
}

func speakError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": msg, "code": code})
}

// serveSpeak is POST /speech/{cid}/speak.
func (pl *Plugin) serveSpeak(w http.ResponseWriter, r *http.Request) {
	if !pl.speechCaller(w, r) {
		return
	}
	var req struct {
		Text  string `json:"text"`
		Voice string `json:"voice"`
		Lang  string `json:"lang"`
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSpeakBodyBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			speakError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "the request body exceeds 64 KB")
			return
		}
		speakError(w, http.StatusBadRequest, "bad_request", "the body is JSON: {text, voice?, lang?}")
		return
	}
	if err := decodeSpeakRequest(json.RawMessage(body), &req); err != nil {
		speakError(w, http.StatusBadRequest, "bad_request", "the body is JSON: {text, voice?, lang?}")
		return
	}
	if lang := strings.TrimSpace(req.Lang); lang != "" && (!languagePattern.MatchString(lang) || !validToken(lang, maxLanguageRunes)) {
		speakError(w, http.StatusBadRequest, "bad_request", "invalid language")
		return
	}
	text := strings.TrimSpace(req.Text)
	n := utf8.RuneCountInString(text)
	if n > 0 && !validFreeText(text, speakMostRunes) {
		speakError(w, http.StatusBadRequest, "bad_request", "the text contains invalid control characters")
		return
	}
	cfg := pl.snapshot()
	print := fingerprint(cfg.cred, cfg.form)
	switch {
	case n == 0:
		speakError(w, http.StatusBadRequest, "bad_request", "no text to read")
		return
	case n > speakMostRunes:
		speakError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("the text is longer than %d characters", speakMostRunes))
		return
	case !cfg.cred.set():
		speakError(w, http.StatusServiceUnavailable, "no_upstream", "no Volcengine key is saved")
		return
	case !cfg.form.readAnswers():
		speakError(w, http.StatusServiceUnavailable, "off", "reading answers aloud is turned off in the settings")
		return
	}
	voice := cfg.form.voice()
	if v := strings.TrimSpace(req.Voice); v != "" && slices.Contains(Voices, v) {
		voice = v // only one of the voices offered: a device's pick of another extension's voice is not ours
	}
	id := pl.speaks.Add(1)
	began := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), speakMost)
	defer cancel()
	// Stop reading aloud when the program stops, instead of holding the HTTP
	// drain until its deadline.
	stopLife := context.AfterFunc(pl.lifeCtx(), cancel)
	defer stopLife()
	bytes, first := 0, time.Duration(0)
	err = synthesize(ctx, cfg.client, cfg.cred, voice, text, func(pcm []byte) error {
		if bytes == 0 {
			first = time.Since(began)
			h := w.Header()
			h.Set("Content-Type", "audio/pcm")
			h.Set(headerAudioRate, strconv.Itoa(ttsRate))
			h.Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusOK)
		}
		if _, err := w.Write(pcm); err != nil {
			return errHungUp
		}
		_ = http.NewResponseController(w).Flush()
		bytes += len(pcm)
		return nil
	})
	outcome := "done"
	switch {
	case errors.Is(err, errHungUp), err != nil && r.Context().Err() != nil:
		outcome = "the app hung up"
	case err != nil && errors.Is(ctx.Err(), context.Canceled):
		// The program stopped while reading aloud: no failure of the saved
		// settings is recorded, and a reply not yet started says so.
		outcome = "stopped"
		if bytes == 0 {
			speakError(w, http.StatusServiceUnavailable, "upstream_unavailable", "the extension is stopping")
		}
	case err != nil && bytes > 0:
		outcome = "cut off: " + kindOf(err)
		pl.board.recordIfCurrent(print, serviceTTS, err, 0, sourceUse)
	case err != nil && errors.Is(err, errNoAudio):
		// The stream was valid but silent: keep the established 504 no_audio
		// contract instead of reporting a generic upstream failure.
		outcome = "done (quiet)"
		speakError(w, http.StatusGatewayTimeout, "no_audio", "Volcengine sent no audio")
	case err != nil:
		status, code := speakStatus(err)
		outcome = fmt.Sprintf("failed, %d %s", status, code)
		pl.board.recordIfCurrent(print, serviceTTS, err, 0, sourceUse)
		speakError(w, status, code, "Volcengine did not read it: "+kindOf(err))
	case bytes == 0:
		outcome = "done (quiet)"
		speakError(w, http.StatusGatewayTimeout, "no_audio", "Volcengine sent no audio")
	default:
		pl.board.recordIfCurrent(print, serviceTTS, nil, first, sourceUse)
	}
	pl.logf("speak %d: voice %s, %d characters: %s; %d bytes at %d Hz in %v (first audio %v)%s", id, voice, n, outcome, bytes,
		ttsRate, since(began), first.Round(time.Millisecond), errNote(err))
}

var errHungUp = errors.New("the app hung up")

// speakStatus is the read-aloud's error status for a failure: the voice extension's codes (docs/assistant/voice.md
// "Reading a text aloud").
func speakStatus(err error) (int, string) {
	switch kindOf(err) {
	case failForbidden, failNotEnabled, failVoice:
		return http.StatusBadGateway, "upstream_forbidden"
	case failBusy, failNetwork:
		return http.StatusServiceUnavailable, "upstream_unavailable"
	}
	return http.StatusBadGateway, "upstream_failed"
}

func errNote(err error) string {
	if err == nil || errors.Is(err, errHungUp) {
		return ""
	}
	return ": " + err.Error()
}
