package deepseekspeech

import (
	"net/http"
	"strings"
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

// validSecret accepts an empty key (the extension is simply unconfigured) and
// otherwise rejects values that cannot be safely placed in an Authorization
// header or logged: overlong keys, whitespace, control bytes and Unicode format
// characters such as BiDi overrides.
func validSecret(key string) bool {
	if key == "" {
		return true
	}
	if len(key) > maxSecretBytes {
		return false
	}
	for _, r := range key {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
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
	if err == nil {
		return ""
	}
	snap := pl.snapshot()
	return redactSecrets(err.Error(), snap.key)
}

// clientMessage is the bounded, scrubbed text sent to the manager over the
// transcription socket.
func (pl *Plugin) clientMessage(err error) string {
	return cut(pl.redactError(err), 200)
}
