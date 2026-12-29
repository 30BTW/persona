package deepseekspeech

import (
	"net/http"
	"strings"
	"time"
	"unicode"
)

const maxSecretBytes = 512

// configSnapshot is an immutable, coherent view of the plugin configuration a
// request may read without taking the write lock.
type configSnapshot struct {
	form   settingsForm
	key    string
	lang   string
	active map[string][]string
	client *http.Client
	gen    uint64
}

// snapshot takes the read lock and returns one coherent configuration view.
// Every handler reads credentials, form and client through the same snapshot so
// a reconfiguration cannot mix two generations.
func (pl *Plugin) snapshot() configSnapshot {
	pl.cfgMu.RLock()
	defer pl.cfgMu.RUnlock()
	return configSnapshot{
		form:   pl.form,
		key:    pl.key,
		lang:   pl.lang,
		active: pl.active,
		client: pl.client,
		gen:    pl.cfgGen,
	}
}

// snapshotBoard reads the active configuration and its status board as one
// generation so a concurrent initialization cannot pair old settings with a
// newer generation's status.
func (pl *Plugin) snapshotBoard() (configSnapshot, *serviceState, *serviceState) {
	pl.initMu.Lock()
	defer pl.initMu.Unlock()
	snap := pl.snapshot()
	asr, tts := pl.board.get()
	return snap, asr, tts
}

// recordIfCurrent serializes an in-flight status outcome with initialization
// generations so a late result from an earlier generation cannot overwrite a
// newer generation's board or status.json.
func (pl *Plugin) recordIfCurrent(print, service string, err error, latency time.Duration, source string) {
	pl.initMu.Lock()
	defer pl.initMu.Unlock()
	pl.board.recordIfCurrent(print, service, err, latency, source)
}

// configure atomically publishes a new configuration while keeping the current
// HTTP client. Idle connections are closed when the credential changes, so a
// cleared or rotated key cannot be reused on a pooled connection.
func (pl *Plugin) configure(form settingsForm, key, lang string, active map[string][]string) uint64 {
	pl.cfgMu.Lock()

	if pl.client == nil {
		pl.client = newAPIClient()
	}
	previousKey := pl.key
	pl.form = form
	pl.key = key
	pl.lang = lang
	pl.active = active
	pl.cfgGen++
	gen := pl.cfgGen
	// Close only after releasing the lock so connection teardown never blocks
	// other snapshot readers or reconfiguration.
	var clientToClose *http.Client
	if previousKey != key {
		clientToClose = pl.client
	}
	pl.cfgMu.Unlock()

	if clientToClose != nil {
		clientToClose.CloseIdleConnections()
	}
	return gen
}

// replaceClient atomically swaps the HTTP client and closes the previous
// client's idle connections.
func (pl *Plugin) replaceClient(client *http.Client) {
	if client == nil {
		client = newAPIClient()
	}
	pl.cfgMu.Lock()
	previous := pl.client
	pl.client = client
	pl.cfgGen++
	pl.cfgMu.Unlock()
	if previous != nil && previous != client {
		previous.CloseIdleConnections()
	}
}

// isBiDiControl reports invisible directional formatting marks that can spoof
// the displayed direction of identifiers, secrets or spoken text.
func isBiDiControl(r rune) bool {
	switch {
	case r == 0x061C || r == 0x200E || r == 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	default:
		return false
	}
}

// hasUnsafeToken rejects whitespace, control and format/BiDi characters in
// single-token fields such as language tags and secrets.
func hasUnsafeToken(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || isBiDiControl(r)
	})
}

// hasUnsafeText rejects control characters and BiDi formatting marks in spoken
// text while preserving ordinary tabs, line breaks and ZWJ/ZWNJ joiners.
func hasUnsafeText(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		if r == '\t' || r == '\n' || r == '\r' {
			return false
		}
		return unicode.IsControl(r) || isBiDiControl(r)
	})
}

// validSecret accepts an empty key (the extension is simply unconfigured) and
// otherwise rejects values that cannot be safely placed in an Authorization
// header or logged: overlong keys, whitespace, C0/C1 control characters and
// Unicode format/BiDi characters.
func validSecret(key string) bool {
	if key == "" {
		return true
	}
	if len(key) > maxSecretBytes {
		return false
	}
	return !hasUnsafeToken(key)
}

// normalizedSecret trims a supplied key and returns "" when it fails validation,
// so an invalid credential is never sent upstream.
func normalizedSecret(key string) string {
	key = strings.TrimSpace(key)
	if !validSecret(key) {
		return ""
	}
	return key
}

// redactError returns a secret-scrubbed rendering of err. The configured key is
// removed verbatim in addition to the generic patterns.
func (pl *Plugin) redactError(err error) string {
	return pl.redactErrorWith(err)
}

// redactErrorWith scrubs err using both any caller-supplied keys (such as the
// key actually used on an in-flight request or settings check) and the active
// plugin key before generic redaction runs on any wrapped failure.
func (pl *Plugin) redactErrorWith(err error, extraTokens ...string) string {
	if err == nil {
		return ""
	}
	tokens := make([]string, 0, len(extraTokens)+1)
	tokens = append(tokens, extraTokens...)
	if activeKey := pl.snapshot().key; activeKey != "" {
		tokens = append(tokens, activeKey)
	}
	return renderErrorWithTokens(err, tokens...)
}

// clientMessage is the bounded, scrubbed text sent to the manager over the
// transcription socket.
func (pl *Plugin) clientMessage(err error) string {
	return pl.clientMessageWith(err)
}

func (pl *Plugin) clientMessageWith(err error, extraTokens ...string) string {
	return cut(pl.redactErrorWith(err, extraTokens...), 200)
}
